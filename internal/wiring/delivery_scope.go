package wiring

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func accountingOfficeScope(ctx context.Context, tx pgx.Tx, _ store.DBTX, f delivery.ScopeFilter) ([]string, error) {
	// Settlement events name a registration directly. Other account events
	// carry only an account reference. Never mix conflicting assignments.
	return delivery.MatchingEvents(ctx, tx, `
		SELECT o.event_id
		FROM accounting.outbox o
		LEFT JOIN accounting.liability l ON l.liability_reference=o.subject
		LEFT JOIN accounting.taxpayer_account a ON a.account_reference=o.data->>'account_reference'
		JOIN accounting.registration_view r
		  ON r.registration_reference=COALESCE(a.registration_reference,o.data->>'registration_reference')
		 AND r.tax_type=COALESCE(a.tax_type,o.data->>'tax_type')
		WHERE ($1='' OR o.subject=$1) AND ($2='' OR o.event_id=$2) AND r.office=$3
		  AND (l.id IS NULL OR l.account_id=a.id)
		  AND (a.id IS NULL OR a.taxpayer_reference=r.taxpayer_reference)
		  AND r.registration_reference=COALESCE(o.data->>'registration_reference',r.registration_reference)
		  AND r.tax_type=COALESCE(o.data->>'tax_type',r.tax_type)
		  AND r.taxpayer_reference=COALESCE(o.data->>'taxpayer_reference',r.taxpayer_reference)`,
		f.Subject, f.EventID, f.Office)
}

func filingOfficeScope(ctx context.Context, tx pgx.Tx, _ store.DBTX, f delivery.ScopeFilter) ([]string, error) {
	return delivery.MatchingEvents(ctx, tx, `
		SELECT o.event_id FROM filing.outbox o JOIN filing.registration_view r
		  ON r.registration_reference=COALESCE(o.data->>'registration_reference',o.subject)
		WHERE ($1='' OR o.subject=$1) AND ($2='' OR o.event_id=$2)
		  AND r.office=$3 AND r.view_state='ready'`, f.Subject, f.EventID, f.Office)
}

// Payments owns the event-to-registration link. Resolve the current party
// assignment through the Registry role without granting cross-schema access.
func paymentsOfficeScope(ctx context.Context, tx pgx.Tx, registry store.DBTX, f delivery.ScopeFilter) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT o.event_id,
		       COALESCE(o.data#>>'{target,registration_reference}',o.data->>'registration_reference',
		                pl.registration_reference,''),
		       COALESCE(o.data->>'taxpayer_reference',rc.taxpayer,'')
		FROM payments.outbox o
		LEFT JOIN payments.plan pl ON pl.reference=o.subject AND o.data->>'plan_reference'=o.subject
		LEFT JOIN payments.refund_claim rc ON rc.reference=o.data->>'refund_reference'
		WHERE ($1='' OR o.subject=$1) AND ($2='' OR o.event_id=$2)`, f.Subject, f.EventID)
	if err != nil {
		return nil, err
	}
	var events, registrations, taxpayers []string
	var event, registration, taxpayer string
	_, err = pgx.ForEachRow(rows, []any{&event, &registration, &taxpayer}, func() error {
		if registration != "" || taxpayer != "" {
			events = append(events, event)
			registrations = append(registrations, registration)
			taxpayers = append(taxpayers, taxpayer)
		}
		return nil
	})
	if err != nil || len(events) == 0 {
		return nil, err
	}
	return delivery.MatchingEvents(ctx, registry, `
		SELECT e.id FROM unnest($1::text[], $2::text[], $3::text[]) e(id,registration,taxpayer)
		LEFT JOIN registry.type_registration r ON r.reference=e.registration
		JOIN registry.taxpayer t ON t.reference=CASE WHEN e.registration='' THEN e.taxpayer ELSE r.taxpayer END
		JOIN registry.party p ON p.reference=t.party
		WHERE p.office=$4 AND (e.taxpayer='' OR e.taxpayer=t.reference)`,
		events, registrations, taxpayers, f.Office)
}
