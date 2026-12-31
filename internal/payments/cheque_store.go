package payments

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	chequeDrawerBankNumberKey = "cheque_drawer_bank_number_key"
	chequePaymentKey          = "cheque_payment_key"

	chequeColumns = `c.reference, c.payment, c.drawer, c.drawer_bank,
		c.cheque_number, c.kind, to_char(c.maturity_day, 'YYYY-MM-DD'),
		c.state, coalesce(c.dishonour_reason, ''), c.revision, c.created_at, c.updated_at`

	chequeViewColumns = chequeColumns + `, coalesce(p.payment_reference, ''),
		p.amount_minor, p.currency, p.fractional_digits`

	chequeSelectFrom = ` FROM payments.cheque c
		JOIN payments.payment p ON p.reference = c.payment`
)

type chequeViewRow struct {
	Reference        string
	Payment          string
	Drawer           string
	DrawerBank       string
	ChequeNumber     string
	Kind             string
	MaturityDay      string
	State            string
	DishonourReason  string
	Revision         int
	CreatedAt        time.Time
	UpdatedAt        time.Time
	PaymentReference string
	AmountMinor      int64
	Currency         string
	FractionalDigits int
}

func scanStoredCheque(scanner rowScanner) (storedCheque, error) {
	var out storedCheque
	err := scanner.Scan(&out.Reference, &out.Payment, &out.Drawer, &out.DrawerBank,
		&out.ChequeNumber, &out.Kind, &out.MaturityDay, &out.State,
		&out.DishonourReason, &out.Revision, &out.CreatedAt, &out.UpdatedAt)
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	return out, err
}

func scanChequeViewRow(scanner rowScanner) (chequeViewRow, error) {
	var out chequeViewRow
	err := scanner.Scan(&out.Reference, &out.Payment, &out.Drawer, &out.DrawerBank,
		&out.ChequeNumber, &out.Kind, &out.MaturityDay, &out.State,
		&out.DishonourReason, &out.Revision, &out.CreatedAt, &out.UpdatedAt,
		&out.PaymentReference, &out.AmountMinor, &out.Currency, &out.FractionalDigits)
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	return out, err
}

func loadChequeView(ctx context.Context, db store.DBTX, reference string) (Cheque, bool, error) {
	row, err := scanChequeViewRow(db.QueryRow(ctx,
		`SELECT `+chequeViewColumns+chequeSelectFrom+` WHERE c.reference = $1`, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return Cheque{}, false, nil
	}
	if err != nil {
		return Cheque{}, false, err
	}
	view, err := chequeView(row)
	if err != nil {
		return Cheque{}, false, err
	}
	return view, true, nil
}

func listChequeViews(ctx context.Context, db store.DBTX) ([]Cheque, error) {
	rows, err := db.Query(ctx, `SELECT `+chequeViewColumns+chequeSelectFrom+
		` ORDER BY c.created_at, c.reference`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Cheque, 0)
	for rows.Next() {
		row, err := scanChequeViewRow(rows)
		if err != nil {
			return nil, err
		}
		view, err := chequeView(row)
		if err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	return out, rows.Err()
}

func insertChequeRow(ctx context.Context, tx pgx.Tx, row storedCheque) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.cheque
		(reference, payment, drawer, drawer_bank, cheque_number, kind,
		 maturity_day, state, revision, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7::date, $8, $9, $10, $11)`,
		row.Reference, row.Payment, row.Drawer, row.DrawerBank, row.ChequeNumber,
		row.Kind, row.MaturityDay, row.State, row.Revision, row.CreatedAt, row.UpdatedAt)
	if isUniqueViolation(err, chequeDrawerBankNumberKey) {
		return domain.NewConflict(domain.ReasonPaymentReferenceConflict,
			chequeNumberPointer, paymentConflictDetail)
	}
	if isUniqueViolation(err, chequePaymentKey) {
		return domain.NewConflict(domain.ReasonPaymentReferenceConflict,
			"/payment", paymentConflictDetail)
	}
	if err != nil {
		return fmt.Errorf("insert cheque %s: %w", row.Reference, err)
	}
	return nil
}

func lockChequeByReference(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedCheque, bool, error) {
	row, err := scanStoredCheque(tx.QueryRow(ctx,
		`SELECT `+chequeColumns+` FROM payments.cheque c
		 WHERE c.reference = $1 FOR UPDATE`, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedCheque{}, false, nil
	}
	if err != nil {
		return storedCheque{}, false, err
	}
	return row, true, nil
}

func updateDishonouredCheque(ctx context.Context, tx pgx.Tx,
	row storedCheque, expectedRevision int,
) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.cheque
		SET state = $2, dishonour_reason = $3, revision = revision + 1, updated_at = $4
		WHERE reference = $1 AND revision = $5`,
		row.Reference, row.State, row.DishonourReason, row.UpdatedAt, expectedRevision)
	if err != nil {
		return fmt.Errorf("dishonour cheque %s: %w", row.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return nil
}

func recordChequeStrike(ctx context.Context, tx pgx.Tx, payment, day string,
	at time.Time,
) error {
	var cashier, session string
	err := tx.QueryRow(ctx, `SELECT cashier, session FROM payments.counter_payment
		WHERE payment = $1`, payment).Scan(&cashier, &session)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load counter payment %s for cheque strike: %w", payment, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payments.cheque_strike
		(payment, cashier, session, struck_on, recorded_at)
		VALUES ($1, $2, $3, $4::date, $5)
		ON CONFLICT (payment) DO NOTHING`, payment, cashier, session, day, at); err != nil {
		return fmt.Errorf("record cheque strike %s: %w", payment, err)
	}
	return nil
}

func updateChequeState(ctx context.Context, tx pgx.Tx, row storedCheque, expectedRevision int) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.cheque
		SET state = $2, revision = revision + 1, updated_at = $3
		WHERE reference = $1 AND revision = $4`,
		row.Reference, row.State, row.UpdatedAt, expectedRevision)
	if err != nil {
		return fmt.Errorf("update cheque %s: %w", row.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return nil
}

func lockDepositedChequesByPaymentReference(ctx context.Context, tx pgx.Tx,
	paymentReference string,
) ([]storedCheque, error) {
	rows, err := tx.Query(ctx, `SELECT `+chequeColumns+chequeSelectFrom+`
		WHERE p.payment_reference = $1 AND c.state = 'deposited'
		ORDER BY c.reference FOR UPDATE OF c`, paymentReference)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storedCheque
	for rows.Next() {
		row, err := scanStoredCheque(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
