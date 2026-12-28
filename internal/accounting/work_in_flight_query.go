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
	WorkKindRefund = refundKind
	WorkKindPlan   = planKind
)

// WorkInFlightItem is one open refund reference or active plan marker.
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
) work ORDER BY reference COLLATE "C", kind`

// WorkInFlight lists the open refund references that hold a reservation or a
// payable, and the active plan markers, opened by the given source.
func (q WorkInFlightQuery) WorkInFlight(ctx context.Context, source string) ([]WorkInFlightItem, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(source) == "" {
		return nil, ErrBalanceUnavailable
	}
	items := make([]WorkInFlightItem, 0)
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, workInFlightSQL, source)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item WorkInFlightItem
			if err := rows.Scan(&item.Source, &item.Kind, &item.Reference); err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, balanceFailure(err)
	}
	return items, nil
}
