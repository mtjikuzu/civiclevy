package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// lockRefundAccount takes the same account lock a reservation uses before any
// balance is read or changed.
func lockRefundAccount(ctx context.Context, tx pgx.Tx, account, currency string) error {
	tag, err := tx.Exec(ctx, `SELECT a.id FROM taxpayer_account a
		WHERE a.account_reference=$1 AND a.currency=$2 FOR NO KEY UPDATE OF a`, account, currency)
	if err == nil && tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return err
}

func reductionAlreadyApplied(ctx context.Context, tx pgx.Tx, refundID, minor int64) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM refund_reduction WHERE refund_id=$1 AND amount_minor=$2)`, refundID, minor).Scan(&found)
	return found, err
}

func recordReduction(ctx context.Context, tx pgx.Tx, refundID, minor int64, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO refund_reduction (refund_id, amount_minor, reduced_at)
		VALUES ($1,$2,$3)`, refundID, minor, at)
	return err
}

func (r refundRequest) reduceAmount(ctx context.Context, tx pgx.Tx, minor int64) error {
	tag, err := tx.Exec(ctx, `UPDATE request SET amount_minor=$1, revision=revision+1
		WHERE id=$2 AND state=$3 AND revision=$4`, minor, r.id, r.state, r.revision)
	if err == nil && tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return err
}
