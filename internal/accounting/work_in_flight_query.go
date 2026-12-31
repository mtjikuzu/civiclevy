package accounting

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// WorkInFlightQuery publishes the ledger work still open for one instruction
// source so another sender can check what it must take over.
type WorkInFlightQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// Kinds of work in flight the ledger holds for a source.
const (
	WorkKindRefund  = refundKind
	WorkKindPlan    = planKind
	WorkKindProblem = "problem"
)

// WorkInFlightItem is one open refund reference, active plan marker or
// outstanding problem report.
type WorkInFlightItem struct {
	Source    string `json:"source"`
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
}

const workInFlightSQL = `SELECT $1::text AS source, kind, reference FROM (
	SELECT '` + WorkKindRefund + `'::text AS kind, r.payload->>'refund_reference' AS reference
	FROM request r
	WHERE r.kind='` + refundKind + `' AND r.parent_request_id IS NULL AND r.state='approved'
	  AND r.maker=$1
	  AND (EXISTS (SELECT FROM credit_reservation cr
	        WHERE cr.reference=r.payload->>'refund_reference'
	          AND cr.purpose IN ('` + refundKind + `','` + refundResidualPurpose + `') AND cr.state='active')
	    OR EXISTS (SELECT FROM refund_payable f
	        WHERE f.refund_reference=r.payload->>'refund_reference' AND f.state='raised'))
	UNION ALL
	SELECT '` + WorkKindPlan + `'::text, m.plan_reference
	FROM plan_marker m
	JOIN instruction i ON i.reference=m.plan_reference
	  AND i.message='` + planActivated + `' AND i.source=$1
	WHERE m.state='` + planStateActive + `'
	UNION ALL
	SELECT '` + WorkKindProblem + `'::text, p.problem_reference
	FROM problem_payment p
	JOIN receipt r ON r.id=p.receipt_id
	WHERE r.source=$1 AND p.state<>'` + problemClosed + `'
) work ORDER BY reference COLLATE "C", kind`

// WorkInFlight lists the open refund references that hold a reservation or a
// payable, the active plan markers opened through the source's instructions,
// and the problem reports opened against the source's receipts that are not
// closed.
func (q WorkInFlightQuery) WorkInFlight(ctx context.Context, source string) ([]WorkInFlightItem, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(source) == "" {
		return nil, ErrBalanceUnavailable
	}
	var items []WorkInFlightItem
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, workInFlightSQL, source)
		if err != nil {
			return err
		}
		items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[WorkInFlightItem])
		return err
	})
	if err != nil {
		return nil, balanceFailure(err)
	}
	return items, nil
}
