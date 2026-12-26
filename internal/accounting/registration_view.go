package accounting

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// RegistrationView supplies account identity and officer scope. Neither status
// determines whether a posting can be recorded.
type RegistrationView struct {
	RegistrationReference string
	TaxType               string
	TaxpayerReference     string
	Office                string
	RegistrationStatus    string
	TaxTypeStatus         string
	RegistryRevision      int
}

// RegistrationEvent carries the changed facts only. A taxpayer-wide change
// has no registration reference and applies to all of that taxpayer's rows.
type RegistrationEvent struct {
	ID                    string
	Revision              int
	Start                 bool // Filing registration start only updates the view.
	Activated             bool // Tax type activation also opens the account.
	RegistrationReference string
	TaxpayerReference     string
	TaxType               string
	Office                string
	RegistrationStatus    string
	TaxTypeStatus         string
}

// RegistrationReceiver looks up a single registration on activation because
// the transition itself may carry only the registration reference.
type RegistrationReceiver struct {
	Store  *Store
	Pack   *countrypack.Pack
	Lookup func(context.Context, string) (RegistrationView, error)
}

// Receive commits the inbox claim with the projection and any account opening.
// During the initial fill it commits a durable event instead, for ordered replay.
func (r RegistrationReceiver) Receive(ctx context.Context, event RegistrationEvent) error {
	if event.ID == "" || event.Revision < 1 || (event.RegistrationReference == "" && event.TaxpayerReference == "") {
		return domain.ErrMalformedPayload
	}
	return r.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO inbox_event (event_id) VALUES ($1) ON CONFLICT DO NOTHING`, event.ID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		// Hold the shared lock through commit. The fill's final empty
		// buffer check waits for every sender that saw an active fill.
		tag, err = tx.Exec(ctx, `INSERT INTO registration_buffer (change)
			SELECT $1::jsonb FROM registration_fill WHERE NOT complete FOR SHARE`, event)
		if err != nil || tag.RowsAffected() > 0 {
			return err
		}
		return r.apply(ctx, tx, event)
	})
}

func (r RegistrationReceiver) apply(ctx context.Context, tx pgx.Tx, event RegistrationEvent) error {
	if event.Start || event.Activated {
		return r.start(ctx, tx, event)
	}
	// Distinct transitions can share a revision. Only the fields named
	// by this event may change, even when revisions are equal.
	_, err := tx.Exec(ctx, `UPDATE registration_view SET
		office = COALESCE(NULLIF($4, ''), office),
		registration_status = COALESCE(NULLIF($5, ''), registration_status),
		tax_type_status = COALESCE(NULLIF($6, ''), tax_type_status),
		registry_revision = $7
		WHERE ($1 = '' OR registration_reference = $1)
		  AND ($2 = '' OR taxpayer_reference = $2)
		  AND ($3 = '' OR tax_type = $3)
		  AND registry_revision <= $7`,
		event.RegistrationReference, event.TaxpayerReference, event.TaxType,
		event.Office, event.RegistrationStatus, event.TaxTypeStatus, event.Revision)
	return err
}

func (r RegistrationReceiver) start(ctx context.Context, tx pgx.Tx, event RegistrationEvent) error {
	// A late activation still opens the account. Use the newer local identity
	// without depending on registry availability or overwriting a transfer.
	var view RegistrationView
	err := tx.QueryRow(ctx, `SELECT registration_reference, tax_type, taxpayer_reference FROM registration_view
		WHERE registration_reference = $1 AND ($2 = '' OR tax_type = $2)
		  AND registry_revision > $3`,
		event.RegistrationReference, event.TaxType, event.Revision).
		Scan(&view.RegistrationReference, &view.TaxType, &view.TaxpayerReference)
	refresh := errors.Is(err, pgx.ErrNoRows)
	if refresh {
		view, err = r.Lookup(ctx, event.RegistrationReference)
		if err != nil {
			return fmt.Errorf("read registration for accounting: %w", err)
		}
	} else if err != nil {
		return err
	}
	if view.RegistrationReference != event.RegistrationReference ||
		(event.TaxType != "" && view.TaxType != event.TaxType) ||
		(event.TaxpayerReference != "" && view.TaxpayerReference != event.TaxpayerReference) {
		return domain.ErrMalformedPayload
	}
	if refresh {
		if err := upsertRegistrationView(ctx, tx, view, event.Revision); err != nil {
			return err
		}
	}
	if !event.Activated {
		return nil
	}
	key := AccountKey{Registration: view.RegistrationReference, TaxType: view.TaxType, Currency: r.Pack.Currency}
	_, err = FindOrOpenAccount(ctx, tx, r.Pack, key, view.TaxpayerReference)
	return err
}

func upsertRegistrationView(ctx context.Context, tx pgx.Tx, view RegistrationView, revision int) error {
	_, err := tx.Exec(ctx, `INSERT INTO registration_view
		(registration_reference, tax_type, taxpayer_reference, office, registration_status, tax_type_status, registry_revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (registration_reference, tax_type) DO UPDATE SET
			taxpayer_reference = EXCLUDED.taxpayer_reference, office = EXCLUDED.office,
			registration_status = EXCLUDED.registration_status, tax_type_status = EXCLUDED.tax_type_status,
			registry_revision = EXCLUDED.registry_revision
		WHERE registration_view.registry_revision < $8`,
		view.RegistrationReference, view.TaxType, view.TaxpayerReference, view.Office,
		view.RegistrationStatus, view.TaxTypeStatus, max(view.RegistryRevision, revision), revision)
	return err
}
