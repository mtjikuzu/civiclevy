package payments

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type counterPaymentInsert struct {
	Reference        string
	Mode             string
	BankAccount      string
	PaymentReference string
	AmountMinor      int64
	Currency         string
	FractionalDigits int
	PayerReference   string
	ValueOn          string
	PackVersion      string
	CreatedAt        time.Time
}

func insertCounterPayment(ctx context.Context, tx pgx.Tx, row counterPaymentInsert) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.payment
		(reference, state, channel, bank_account, value_on, amount_minor, currency,
		 fractional_digits, payer_reference, payment_reference, pack_version,
		 revision, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5::date, $6, $7, $8, $9, $10, $11, 1, $12, $12)`,
		row.Reference, PaymentStateReceived, row.Mode, row.BankAccount, row.ValueOn,
		row.AmountMinor, row.Currency, row.FractionalDigits, row.PayerReference,
		row.PaymentReference, row.PackVersion, row.CreatedAt)
	if err != nil {
		return fmt.Errorf("insert counter payment %s: %w", row.Reference, err)
	}
	return nil
}

func counterPaymentPart(reference string, at time.Time) storedPaymentPart {
	return storedPaymentPart{
		PaymentReference: reference, PartNumber: 1, Kind: paymentIdentityProvider,
		Provider: counterPaymentProvider, ProviderReference: reference, CreatedAt: at,
	}
}

func insertCounterPaymentLink(ctx context.Context, tx pgx.Tx, payment, session,
	cashier string, at time.Time,
) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.counter_payment
		(payment, session, cashier, recorded_at) VALUES ($1, $2, $3, $4)`,
		payment, session, cashier, at)
	if err != nil {
		return fmt.Errorf("insert counter payment link %s: %w", payment, err)
	}
	return nil
}

func updateTillSessionExpectedCash(ctx context.Context, tx pgx.Tx, expectedRevision int,
	reference, expectedCash string, at time.Time,
) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.till_session
		SET expected_cash = $3, updated_at = $4, revision = revision + 1
		WHERE reference = $1 AND revision = $2`,
		reference, expectedRevision, expectedCash, at)
	if err != nil {
		return tillSessionDBError(err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return nil
}

func countChequeStrikes(ctx context.Context, db store.DBTX, cashier, since string) (int, error) {
	var count int
	err := db.QueryRow(ctx, `SELECT count(*) FROM payments.cheque_strike
		WHERE cashier = $1 AND struck_on >= $2::date`, cashier, since).Scan(&count)
	return count, err
}

func countDrawerDishonours(ctx context.Context, db store.DBTX, drawer, since string) (int, error) {
	var count int
	err := db.QueryRow(ctx, `SELECT count(*) FROM payments.cheque c
		JOIN payments.cheque_strike s ON s.payment = c.payment
		WHERE c.drawer = $1 AND c.state = 'dishonoured'
		  AND s.struck_on >= $2::date`, drawer, since).Scan(&count)
	return count, err
}
