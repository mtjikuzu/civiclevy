package accounting

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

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
	Start                 bool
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
	Lookup func(context.Context, string) (RegistrationView, error)
}

// Receive commits the inbox claim with either the projection or, during
// the initial fill, a durable copy of the event for replay.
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
	if event.Start {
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
	// A late start must not depend on registry availability. The upsert
	// checks again in case a transfer commits during the lookup.
	var stale bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM registration_view
		WHERE registration_reference = $1 AND ($2 = '' OR tax_type = $2)
		  AND registry_revision > $3)`,
		event.RegistrationReference, event.TaxType, event.Revision).Scan(&stale)
	if err != nil || stale {
		return err
	}
	view, err := r.Lookup(ctx, event.RegistrationReference)
	if err != nil {
		return fmt.Errorf("read registration for accounting: %w", err)
	}
	if view.RegistrationReference != event.RegistrationReference ||
		(event.TaxType != "" && view.TaxType != event.TaxType) ||
		(event.TaxpayerReference != "" && view.TaxpayerReference != event.TaxpayerReference) {
		return domain.ErrMalformedPayload
	}
	view.RegistryRevision = max(view.RegistryRevision, event.Revision)
	return upsertRegistration(ctx, tx, view, event.Revision)
}

func upsertRegistration(ctx context.Context, tx pgx.Tx, view RegistrationView, revision int) error {
	_, err := tx.Exec(ctx, `INSERT INTO registration_view
		(registration_reference, tax_type, taxpayer_reference, office, registration_status, tax_type_status, registry_revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (registration_reference, tax_type) DO UPDATE SET
			taxpayer_reference = EXCLUDED.taxpayer_reference, office = EXCLUDED.office,
			registration_status = EXCLUDED.registration_status, tax_type_status = EXCLUDED.tax_type_status,
			registry_revision = EXCLUDED.registry_revision
		WHERE registration_view.registry_revision < $8`,
		view.RegistrationReference, view.TaxType, view.TaxpayerReference, view.Office,
		view.RegistrationStatus, view.TaxTypeStatus, view.RegistryRevision, revision)
	return err
}
