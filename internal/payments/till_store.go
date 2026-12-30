package payments

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const tillColumns = `reference, office, created_at`

const tillSessionColumns = `reference, till, supervisor, cashier, float_amount,
	expected_cash, pack_version, state, suspension_cause, revision, prepared_at,
	opened_at, suspended_at, updated_at`

func insertTill(ctx context.Context, db store.DBTX, row storedTill) error {
	_, err := db.Exec(ctx, `INSERT INTO payments.till (reference, office, created_at)
		VALUES ($1, $2, $3)`, row.Reference, row.Office, row.CreatedAt)
	return err
}

func loadTill(ctx context.Context, db store.DBTX, reference string) (storedTill, bool, error) {
	var row storedTill
	err := db.QueryRow(ctx, `SELECT `+tillColumns+` FROM payments.till WHERE reference = $1`,
		reference).Scan(&row.Reference, &row.Office, &row.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedTill{}, false, nil
	}
	if err != nil {
		return storedTill{}, false, err
	}
	return row, true, nil
}

func scanTillSession(row pgx.Row) (storedTillSession, error) {
	var out storedTillSession
	err := row.Scan(
		&out.Reference, &out.Till, &out.Supervisor, &out.Cashier, &out.FloatAmount,
		&out.ExpectedCash, &out.PackVersion, &out.State, &out.SuspensionCause,
		&out.Revision, &out.PreparedAt, &out.OpenedAt, &out.SuspendedAt, &out.UpdatedAt,
	)
	return out, err
}

func insertTillSession(ctx context.Context, db store.DBTX, row storedTillSession) error {
	_, err := db.Exec(ctx, `INSERT INTO payments.till_session
		(reference, till, supervisor, cashier, float_amount, expected_cash,
		 pack_version, state, suspension_cause, revision, prepared_at,
		 opened_at, suspended_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		row.Reference, row.Till, row.Supervisor, row.Cashier, row.FloatAmount,
		row.ExpectedCash, row.PackVersion, row.State, row.SuspensionCause,
		row.Revision, row.PreparedAt, row.OpenedAt, row.SuspendedAt, row.UpdatedAt)
	return tillSessionDBError(err)
}

func loadTillSession(ctx context.Context, db store.DBTX, reference string) (storedTillSession, bool, error) {
	row, err := scanTillSession(db.QueryRow(ctx, `SELECT `+tillSessionColumns+
		` FROM payments.till_session WHERE reference = $1`, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedTillSession{}, false, nil
	}
	if err != nil {
		return storedTillSession{}, false, err
	}
	return row, true, nil
}

func lockTillSession(ctx context.Context, tx pgx.Tx, reference string) (storedTillSession, bool, error) {
	row, err := scanTillSession(tx.QueryRow(ctx, `SELECT `+tillSessionColumns+
		` FROM payments.till_session WHERE reference = $1 FOR UPDATE`, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedTillSession{}, false, nil
	}
	if err != nil {
		return storedTillSession{}, false, err
	}
	return row, true, nil
}

func tillHasOpenSession(ctx context.Context, db store.DBTX, till, except string) (bool, error) {
	var open bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM payments.till_session
		WHERE till = $1 AND state = 'open' AND reference <> $2)`, till, except).Scan(&open)
	return open, err
}

func cashierHasOpenSession(ctx context.Context, db store.DBTX, cashier, except string) (bool, error) {
	var open bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM payments.till_session
		WHERE cashier = $1 AND state = 'open' AND reference <> $2)`, cashier, except).Scan(&open)
	return open, err
}

func updateTillSession(ctx context.Context, tx pgx.Tx, expectedRevision int,
	row storedTillSession,
) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.till_session
		SET state = $3, cashier = $4, suspension_cause = $5, opened_at = $6,
		    suspended_at = $7, updated_at = $8, expected_cash = $9,
		    revision = revision + 1
		WHERE reference = $1 AND revision = $2`,
		row.Reference, expectedRevision, row.State, row.Cashier, row.SuspensionCause,
		row.OpenedAt, row.SuspendedAt, row.UpdatedAt, row.ExpectedCash)
	if err != nil {
		return tillSessionDBError(err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return nil
}

func tillSessionDBError(err error) error {
	if err == nil {
		return nil
	}
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "23505" {
		return err
	}
	switch pgErr.ConstraintName {
	case tillSessionOpenTillIndex:
		return domain.NewConflict(domain.ReasonTillAlreadyOpen, tillPointer, tillAlreadyOpenDetail)
	case tillSessionOpenCashierIndex:
		return domain.NewConflict(domain.ReasonCashierHasOpenTill, tillCashierPointer,
			tillCashierHasOpenTillDetail)
	default:
		return err
	}
}
