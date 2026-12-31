package payments

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const depositSlipColumns = `reference, number, day::text, office, mode,
	amount_minor, currency, fractional_digits, payment_references, state,
	prepared_by, decided_by, decided_at, decision_reason, bank_receipt,
	receipted_by, receipted_at, revision, created_at, updated_at`

func insertDepositSlip(ctx context.Context, tx pgx.Tx, row storedDepositSlip) error {
	raw, err := json.Marshal(row.PaymentReferences)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO payments.deposit_slip
		(reference, number, day, office, mode, amount_minor, currency,
		 fractional_digits, payment_references, state, prepared_by, decided_by,
		 decided_at, decision_reason, bank_receipt, receipted_by, receipted_at,
		 revision, created_at, updated_at)
		VALUES ($1,$2,$3::date,$4,$5,$6,$7,$8,$9::jsonb,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)`,
		row.Reference, row.Number, row.Day, row.Office, row.Mode,
		row.AmountMinor, row.Currency, row.FractionalDigits, raw, row.State,
		row.PreparedBy, row.DecidedBy, row.DecidedAt, row.DecisionReason,
		row.BankReceipt, row.ReceiptedBy, row.ReceiptedAt, row.Revision,
		row.CreatedAt, row.UpdatedAt)
	return depositSlipDBError(err)
}

func nextDepositSlipNumber(ctx context.Context, tx pgx.Tx) (int64, error) {
	var sequence int64
	err := tx.QueryRow(ctx, `SELECT nextval('payments.deposit_slip_number_seq')`).Scan(&sequence)
	return sequence, err
}

func scanDepositSlip(row pgx.Row) (storedDepositSlip, error) {
	var out storedDepositSlip
	var raw []byte
	err := row.Scan(
		&out.Reference, &out.Number, &out.Day, &out.Office, &out.Mode,
		&out.AmountMinor, &out.Currency, &out.FractionalDigits, &raw, &out.State,
		&out.PreparedBy, &out.DecidedBy, &out.DecidedAt, &out.DecisionReason,
		&out.BankReceipt, &out.ReceiptedBy, &out.ReceiptedAt, &out.Revision,
		&out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		return storedDepositSlip{}, err
	}
	if err := json.Unmarshal(raw, &out.PaymentReferences); err != nil {
		return storedDepositSlip{}, err
	}
	return out, nil
}

func lockDepositSlip(ctx context.Context, tx pgx.Tx, reference string) (storedDepositSlip, bool, error) {
	row, err := scanDepositSlip(tx.QueryRow(ctx, `SELECT `+depositSlipColumns+
		` FROM payments.deposit_slip WHERE reference = $1 FOR UPDATE`, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedDepositSlip{}, false, nil
	}
	if err != nil {
		return storedDepositSlip{}, false, err
	}
	return row, true, nil
}

func updateDepositSlip(ctx context.Context, tx pgx.Tx, expectedRevision int,
	row storedDepositSlip,
) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.deposit_slip
		SET state = $3, decided_by = $4, decided_at = $5, decision_reason = $6,
		    bank_receipt = $7, receipted_by = $8, receipted_at = $9,
		    updated_at = $10, revision = revision + 1
		WHERE reference = $1 AND revision = $2`,
		row.Reference, expectedRevision, row.State, row.DecidedBy, row.DecidedAt,
		row.DecisionReason, row.BankReceipt, row.ReceiptedBy, row.ReceiptedAt,
		row.UpdatedAt)
	if err != nil {
		return depositSlipDBError(err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return nil
}

func depositSlipTakings(ctx context.Context, tx pgx.Tx, group depositSlipGroup) ([]string, int64, error) {
	rows, err := tx.Query(ctx, `SELECT p.reference, p.amount_minor
		FROM payments.counter_payment cp
		JOIN payments.payment p ON p.reference = cp.payment
		JOIN payments.till_session ts ON ts.reference = cp.session
		JOIN payments.till t ON t.reference = ts.till
		WHERE ts.state = 'reconciled' AND t.office = $1
		  AND p.value_on = $2::date AND p.channel = $3
		ORDER BY p.reference`, group.Office, group.Day, group.Mode)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var references []string
	var total int64
	for rows.Next() {
		var reference string
		var amount int64
		if err := rows.Scan(&reference, &amount); err != nil {
			return nil, 0, err
		}
		references = append(references, reference)
		total += amount
	}
	return references, total, rows.Err()
}

func cashOfficeDayClosed(ctx context.Context, db store.DBTX, office, day string) (bool, error) {
	var closed bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM payments.cash_office_day WHERE office = $1 AND day = $2::date)`,
		office, day).Scan(&closed)
	return closed, err
}

func countOfficeDaySessions(ctx context.Context, db store.DBTX, office string,
	first, last time.Time, unreconciled bool,
) (int, error) {
	var count int
	query := `SELECT count(*) FROM payments.till_session ts
		JOIN payments.till t ON t.reference = ts.till
		WHERE t.office = $1
		  AND coalesce(ts.opened_at, ts.prepared_at) BETWEEN $2 AND $3`
	if unreconciled {
		query += ` AND ts.state <> 'reconciled'`
	}
	err := db.QueryRow(ctx, query, office, first, last).Scan(&count)
	return count, err
}

func countOfficeDaySlips(ctx context.Context, db store.DBTX, office, day string,
	unreceipted bool,
) (int, error) {
	var count int
	query := `SELECT count(*) FROM payments.deposit_slip
		WHERE office = $1 AND day = $2::date`
	if unreceipted {
		query += ` AND state IN ('prepared', 'approved') AND bank_receipt = ''`
	}
	err := db.QueryRow(ctx, query, office, day).Scan(&count)
	return count, err
}

func insertCashOfficeDay(ctx context.Context, tx pgx.Tx, row storedCashOfficeDay) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.cash_office_day
		(office, day, state, closed_by, closed_at, revision)
		VALUES ($1, $2::date, $3, $4, $5, $6)`,
		row.Office, row.Day, row.State, row.ClosedBy, row.ClosedAt, row.Revision)
	return depositSlipDBError(err)
}

func depositSlipDBError(err error) error {
	if err == nil {
		return nil
	}
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "23505" {
		return err
	}
	switch pgErr.ConstraintName {
	case depositSlipGroupIndex:
		return domain.NewConflict(domain.ReasonInvalidState, depositSlipDayPointer,
			depositSlipDuplicateDetail)
	case depositSlipDayPrimaryKey:
		return domain.NewConflict(domain.ReasonInvalidState, depositSlipDayPointer,
			depositSlipDayClosedDetail)
	default:
		return err
	}
}
