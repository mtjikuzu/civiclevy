package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Accounting keys an instruction by agency claim. If a partial deduction
// left a balance, scope the next instruction to its new refund.
func lockActiveAgencyClaims(ctx context.Context, tx pgx.Tx, c RefundClaim, order []string) ([]agencyAllocation, error) {
	rows, err := tx.Query(ctx, `SELECT reference,agency,amount_outstanding_minor,
		EXISTS (SELECT FROM payments.agency_offset WHERE agency_claim_reference=a.reference)
		FROM payments.agency_claim a WHERE taxpayer=$1 AND state='active' AND agency=ANY($2::text[])
		ORDER BY array_position($2::text[],agency),created_at,reference FOR UPDATE`, c.TaxpayerReference, order)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (agencyAllocation, error) {
		var line agencyAllocation
		var prior bool
		err := row.Scan(&line.claim, &line.agency, &line.minor, &prior)
		line.key = line.claim
		if prior {
			line.key += ":" + c.Reference
		}
		return line, err
	})
}

func insertAgencyOffset(ctx context.Context, tx pgx.Tx, ref string, id int64, line agencyAllocation) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.agency_offset
		(refund_reference,agency_claim_reference,instruction_id,amount_minor) VALUES ($1,$2,$3,$4)`,
		ref, line.claim, id, line.minor)
	return err
}

func loadAgencyOffsets(ctx context.Context, tx pgx.Tx, ref string) ([]agencyAllocation, error) {
	rows, err := tx.Query(ctx, `SELECT a.reference,a.agency,a.basis,i.reference,o.amount_minor,o.applied_at IS NOT NULL
		FROM payments.agency_offset o JOIN payments.agency_claim a ON a.reference=o.agency_claim_reference
		JOIN payments.instruction i ON i.id=o.instruction_id
		WHERE o.refund_reference=$1 ORDER BY i.id`, ref)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (agencyAllocation, error) {
		var line agencyAllocation
		err := row.Scan(&line.claim, &line.agency, &line.basis, &line.key, &line.minor, &line.applied)
		return line, err
	})
}

func markAgencyOffset(ctx context.Context, tx pgx.Tx, id int64, at time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.agency_offset SET applied_at=$2
		WHERE instruction_id=$1 AND applied_at IS NULL`, id, at)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func agencyOffsetPending(ctx context.Context, tx pgx.Tx, ref string) (bool, error) {
	var pending bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM payments.agency_offset
		WHERE agency_claim_reference=$1 AND applied_at IS NULL)`, ref).Scan(&pending)
	return pending, err
}
