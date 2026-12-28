package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Read the balance in a separate statement, after any competing writer commits.
func lockCreditAccount(ctx context.Context, tx pgx.Tx, creditID int64) error {
	tag, err := tx.Exec(ctx, `SELECT a.id FROM taxpayer_account a JOIN credit c ON c.account_id=a.id
		WHERE c.id=$1 FOR NO KEY UPDATE OF a`, creditID)
	if err == nil && tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return err
}

func (r *creditReservation) lookup(ctx context.Context, tx pgx.Tx) (int64, error) {
	var available, amount int64
	err := tx.QueryRow(ctx, `SELECT b.available_minor,coalesce(r.id,0),coalesce(r.state,''),coalesce(r.revision,0),coalesce(r.amount_minor,0),
		EXISTS (SELECT FROM accounting.hold h WHERE h.credit_id=b.credit_id AND h.state='active')
		FROM credit_balance b LEFT JOIN credit_reservation r ON r.credit_id=b.credit_id AND r.purpose=$2 AND r.reference=$3
		WHERE b.credit_id=$1`, r.creditID, r.purpose, r.reference).Scan(&available, &r.ID, &r.State, &r.Revision, &amount, &r.refundHeld)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err == nil && r.ID != 0 && amount != r.amount {
		return 0, ErrBusinessReferenceConflict
	}
	return available, err
}

func (r *creditReservation) insert(ctx context.Context, tx pgx.Tx, at time.Time) error {
	return tx.QueryRow(ctx, `INSERT INTO credit_reservation (credit_id,purpose,reference,amount_minor,reserved_at)
		VALUES ($1,$2,$3,$4,$5) RETURNING id,state,revision`, r.creditID, r.purpose, r.reference, r.amount, at).
		Scan(&r.ID, &r.State, &r.Revision)
}

func loadReservation(ctx context.Context, tx pgx.Tx, id int64) (creditReservation, int64, error) {
	var r creditReservation
	err := tx.QueryRow(ctx, `SELECT credit_id FROM credit_reservation WHERE id=$1`, id).Scan(&r.creditID)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, 0, domain.ErrNotFound
	}
	if err != nil {
		return r, 0, err
	}
	if err := lockCreditAccount(ctx, tx, r.creditID); err != nil {
		return r, 0, err
	}
	var spent int64
	err = tx.QueryRow(ctx, `SELECT id,purpose,reference,amount_minor,state,revision,spent_minor
		FROM credit_reservation JOIN credit_balance USING (credit_id) WHERE id=$1`, id).
		Scan(&r.ID, &r.purpose, &r.reference, &r.amount, &r.State, &r.Revision, &spent)
	return r, spent, err
}

func (r creditReservation) reduceAmount(ctx context.Context, tx pgx.Tx, minor int64) error {
	tag, err := tx.Exec(ctx, `UPDATE credit_reservation SET amount_minor=$2
		WHERE id=$1 AND state='active' AND revision=$3`, r.ID, minor, r.Revision)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func (r creditReservation) end(ctx context.Context, tx pgx.Tx, at time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE credit_reservation SET state=$2,revision=revision+1,ended_at=$3
		WHERE id=$1 AND state='active' AND revision=$4`, r.ID, r.State, at, r.Revision-1)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func (r creditReservation) checkSpend(ctx context.Context, tx pgx.Tx, before int64) error {
	var after int64
	err := tx.QueryRow(ctx, `SELECT spent_minor FROM credit_balance WHERE credit_id=$1`, r.creditID).Scan(&after)
	if err == nil && after-before != r.amount {
		return errors.New("reservation consumption requires a matching credit debit")
	}
	return err
}
