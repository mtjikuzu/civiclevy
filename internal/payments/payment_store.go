package payments

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

type storedPayment struct {
	Reference         string
	PaymentReference  string
	State             string
	Channel           string
	BankAccount       string
	ValueOn           string
	AmountMinor       int64
	Currency          string
	FractionalDigits  int
	PayerReference    string
	PayerNumberCipher []byte
	PackVersion       string
	Revision          int
	CreatedAt         time.Time
	UpdatedAt         time.Time
	Part              storedPaymentPart
	Outcomes          []storedPaymentPartOutcome
}

type storedPaymentPart struct {
	PaymentReference  string
	PartNumber        int
	Kind              string
	Provider          string
	ProviderReference string
	BankAccount       string
	EntryReference    string
	CreatedAt         time.Time
}

const (
	paymentColumns = `p.reference, coalesce(p.payment_reference, ''), p.state,
		p.channel, p.bank_account, p.value_on::text, p.amount_minor, p.currency,
		p.fractional_digits, p.payer_reference, p.payer_number_cipher, p.pack_version, p.revision,
		p.created_at, p.updated_at`
	paymentPartColumns = `pt.payment_reference, pt.part_number, pt.identity_kind,
		coalesce(pt.provider, ''), coalesce(pt.provider_reference, ''),
		coalesce(pt.bank_account, ''), coalesce(pt.entry_reference, ''),
		pt.created_at`
	paymentSelectFrom = `SELECT ` + paymentColumns + `, ` + paymentPartColumns + `
		FROM payments.payment p
		JOIN payments.payment_part pt ON pt.payment_reference = p.reference`
	paymentByReferenceWhere = ` WHERE p.reference = $1`
	paymentProviderWhere    = ` WHERE pt.identity_kind = $1 AND pt.provider = $2
		AND pt.provider_reference = $3`
	paymentBankWhere = ` WHERE pt.identity_kind = $1 AND pt.bank_account = $2
		AND pt.entry_reference = $3`
	paymentPartOrder = ` ORDER BY pt.part_number LIMIT 1`
)

func scanStoredPayment(scanner rowScanner) (storedPayment, error) {
	var out storedPayment
	err := scanner.Scan(
		&out.Reference, &out.PaymentReference, &out.State, &out.Channel, &out.BankAccount,
		&out.ValueOn, &out.AmountMinor, &out.Currency, &out.FractionalDigits,
		&out.PayerReference, &out.PayerNumberCipher, &out.PackVersion, &out.Revision,
		&out.CreatedAt, &out.UpdatedAt,
		&out.Part.PaymentReference, &out.Part.PartNumber, &out.Part.Kind,
		&out.Part.Provider, &out.Part.ProviderReference, &out.Part.BankAccount,
		&out.Part.EntryReference, &out.Part.CreatedAt,
	)
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	out.Part.CreatedAt = out.Part.CreatedAt.UTC()
	return out, err
}

func loadPaymentByReference(ctx context.Context, db store.DBTX,
	reference string,
) (storedPayment, bool, error) {
	row, err := scanStoredPayment(db.QueryRow(ctx,
		paymentSelectFrom+paymentByReferenceWhere+paymentPartOrder, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayment{}, false, nil
	}
	if err != nil {
		return storedPayment{}, false, err
	}
	if err := attachPaymentOutcomes(ctx, db, &row); err != nil {
		return storedPayment{}, false, err
	}
	return row, true, nil
}

func lockPaymentByReference(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedPayment, bool, error) {
	row, err := scanStoredPayment(tx.QueryRow(ctx,
		paymentSelectFrom+paymentByReferenceWhere+paymentPartOrder+` FOR UPDATE OF p`, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayment{}, false, nil
	}
	if err != nil {
		return storedPayment{}, false, err
	}
	if err := attachPaymentOutcomes(ctx, tx, &row); err != nil {
		return storedPayment{}, false, err
	}
	return row, true, nil
}

func lockPaymentByIdentity(ctx context.Context, tx pgx.Tx,
	identity paymentIdentity,
) (storedPayment, bool, error) {
	if err := lockPaymentIdentity(ctx, tx, identity.lockKey()); err != nil {
		return storedPayment{}, false, err
	}
	clause := paymentBankWhere
	first, second := identity.BankAccount, identity.EntryReference
	if identity.Kind == paymentIdentityProvider {
		clause = paymentProviderWhere
		first, second = identity.Provider, identity.ProviderReference
	}
	row, err := scanStoredPayment(tx.QueryRow(ctx,
		paymentSelectFrom+clause+paymentPartOrder+` FOR UPDATE OF p`, identity.Kind, first, second))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayment{}, false, nil
	}
	if err != nil {
		return storedPayment{}, false, err
	}
	if err := attachPaymentOutcomes(ctx, tx, &row); err != nil {
		return storedPayment{}, false, err
	}
	return row, true, nil
}

func attachPaymentOutcomes(ctx context.Context, db store.DBTX, row *storedPayment) error {
	outcomes, err := loadPaymentPartOutcomes(ctx, db, row.Reference)
	if err != nil {
		return err
	}
	row.Outcomes = outcomes
	return nil
}

func lockPaymentIdentity(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return fmt.Errorf("lock payment identity: %w", err)
	}
	return nil
}

func insertPayment(ctx context.Context, tx pgx.Tx, row storedPayment) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.payment
		(reference, payment_reference, state, channel, bank_account, value_on,
		 amount_minor, currency, fractional_digits, payer_reference, payer_number_cipher,
		 pack_version, revision, created_at, updated_at)
		VALUES ($1, NULLIF($2, ''), $3, $4, $5, $6::date, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		row.Reference, row.PaymentReference, row.State, row.Channel, row.BankAccount,
		row.ValueOn, row.AmountMinor, row.Currency, row.FractionalDigits,
		row.PayerReference, row.PayerNumberCipher, row.PackVersion, row.Revision,
		row.CreatedAt, row.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert payment %s: %w", row.Reference, err)
	}
	return nil
}

func updatePaymentState(ctx context.Context, tx pgx.Tx, row storedPayment) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.payment
		SET state = $2, revision = $3, updated_at = $4
		WHERE reference = $1 AND revision = $5`,
		row.Reference, row.State, row.Revision, row.UpdatedAt, row.Revision-1)
	if err != nil {
		return fmt.Errorf("update payment %s: %w", row.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update payment %s: revision conflict", row.Reference)
	}
	return nil
}

func insertPaymentPart(ctx context.Context, tx pgx.Tx, part storedPaymentPart) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.payment_part
		(payment_reference, part_number, identity_kind, provider,
		 provider_reference, bank_account, entry_reference, created_at)
		VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''),
		 NULLIF($6, ''), NULLIF($7, ''), $8)`,
		part.PaymentReference, part.PartNumber, part.Kind, part.Provider,
		part.ProviderReference, part.BankAccount, part.EntryReference, part.CreatedAt)
	if err != nil {
		return fmt.Errorf("insert payment part %s/%d: %w",
			part.PaymentReference, part.PartNumber, err)
	}
	return nil
}

func paymentPartFor(reference string, value paymentValue, at time.Time) storedPaymentPart {
	part := storedPaymentPart{
		PaymentReference: reference, PartNumber: 1, Kind: value.Identity.Kind,
		CreatedAt: at,
	}
	if value.Identity.Kind == paymentIdentityProvider {
		part.Provider = value.Identity.Provider
		part.ProviderReference = value.Identity.ProviderReference
	} else {
		part.BankAccount = value.Identity.BankAccount
		part.EntryReference = value.Identity.EntryReference
	}
	return part
}
