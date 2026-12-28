package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

type refundRequest struct {
	id, minor                                   int64
	reference, account, state, taxpayer, office string
	revision                                    int
}

// Serialize reservation, cancellation and approval by the
// Payments reference, including the first delivery before a root exists.
func lockRefund(ctx context.Context, tx pgx.Tx, reference string) (refundRequest, error) {
	var r refundRequest
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "accounting.refund:"+reference); err != nil {
		return r, err
	}
	err := tx.QueryRow(ctx, `SELECT id,request_reference,payload->>'account_reference',amount_minor,state,revision,taxpayer_reference,office
		FROM request WHERE kind='refund' AND parent_request_id IS NULL AND payload->>'refund_reference'=$1
		FOR UPDATE`, reference).Scan(&r.id, &r.reference, &r.account, &r.minor, &r.state, &r.revision, &r.taxpayer, &r.office)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, nil
	}
	return r, err
}

func startRefund(ctx context.Context, tx pgx.Tx, in *paymentcontract.RefundReservationRequested, minor int64, currency string) (refundRequest, int64, error) {
	var r refundRequest
	var id int64
	var taxpayer, office string
	err := tx.QueryRow(ctx, `SELECT a.id,a.taxpayer_reference,coalesce(v.office,$3)
		FROM taxpayer_account a LEFT JOIN registration_view v USING (registration_reference,tax_type,taxpayer_reference)
		WHERE a.account_reference=$1 AND a.currency=$2 FOR NO KEY UPDATE OF a`, in.AccountReference, currency, paymentcontract.Source).
		Scan(&id, &taxpayer, &office)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, 0, refundRefusal("account_unknown")
	}
	if err != nil {
		return r, 0, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO request(kind,taxpayer_reference,office,payload,amount_minor,maker,locks_taxpayer)
		VALUES ('refund',$1,$2,$3,$4,$5,true) RETURNING id,request_reference,state,revision`,
		taxpayer, office, in, minor, paymentcontract.Source).Scan(&r.id, &r.reference, &r.state, &r.revision)
	return r, id, err
}

func (r refundRequest) update(ctx context.Context, tx pgx.Tx, next string) error {
	tag, err := tx.Exec(ctx, `UPDATE request SET state=$1,revision=revision+1
		WHERE id=$2 AND state=$3 AND revision=$4`, next, r.id, r.state, r.revision)
	if err == nil && tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return err
}

type refundCredit struct {
	id, available                            int64
	creditReference, origin, originReference string
	held                                     bool
}

// Use unrestricted credit first. Reserve performs the final hold check
// if the amount would need a credit under verification.
func refundCredits(ctx context.Context, tx pgx.Tx, accountID int64) ([]refundCredit, error) {
	rows, err := tx.Query(ctx, `SELECT c.id,c.credit_reference,b.available_minor,c.origin,c.origin_reference,
		h.credit_id IS NOT NULL
		FROM credit c JOIN credit_balance b ON b.credit_id=c.id
		LEFT JOIN accounting.hold h ON h.credit_id=c.id AND h.state='active'
		WHERE c.account_id=$1 AND c.earmark IS NULL AND b.available_minor>0
		ORDER BY h.credit_id IS NOT NULL,c.effective_on,c.id`, accountID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (refundCredit, error) {
		var c refundCredit
		err := row.Scan(&c.id, &c.creditReference, &c.available, &c.origin, &c.originReference, &c.held)
		return c, err
	})
}

type refundPart struct {
	creditReservation
	accountID, spent int64
	taxType          string
}

func activeRefundParts(ctx context.Context, tx pgx.Tx, reference, account string) ([]refundPart, error) {
	rows, err := tx.Query(ctx, `SELECT r.id,r.revision,r.credit_id,r.amount_minor,r.purpose,a.id,a.tax_type,b.spent_minor,
		EXISTS (SELECT FROM accounting.hold h WHERE h.credit_id=c.id AND h.state='active')
		FROM credit_reservation r JOIN credit c ON c.id=r.credit_id JOIN taxpayer_account a ON a.id=c.account_id
		JOIN credit_balance b ON b.credit_id=c.id
		WHERE r.purpose IN ('refund','refund_residual') AND r.reference=$1 AND r.state='active' AND a.account_reference=$2
		ORDER BY c.effective_on,c.id`, reference, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (refundPart, error) {
		var part refundPart
		part.reference, part.State = reference, reservationActive
		err := row.Scan(&part.ID, &part.Revision, &part.creditID, &part.amount, &part.purpose, &part.accountID, &part.taxType, &part.spent, &part.refundHeld)
		return part, err
	})
}
