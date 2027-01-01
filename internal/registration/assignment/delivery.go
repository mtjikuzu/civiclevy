package assignment

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// DeliveryEvents resolves Registry outbox identities and legacy aliases under
// the caller's Registry snapshot. Only events without identity keys can use
// a directly assigned office. A null or empty identifier is not a draft.
func DeliveryEvents(ctx context.Context, tx pgx.Tx, office, subject, eventID string) ([]string, error) {
	// A draft can belong directly to an office. Once there is an identity,
	// its current assignment takes precedence over the historical office.
	rows, err := tx.Query(ctx, `
		SELECT event_id,COALESCE(data->>'registration_reference',data->>'registration',''),
		       COALESCE(data->>'taxpayer_reference',data->>'taxpayer',''),
		       COALESCE(data->>'tax_type',''),COALESCE(data->>'office','')
		FROM registry.domain_events_outbox
		WHERE ($1='' OR subject=$1) AND ($2='' OR event_id=$2)
		  AND NOT EXISTS (
		    SELECT FROM unnest(ARRAY['registration_reference','registration','taxpayer_reference','taxpayer']) k
		    WHERE data ? k AND (jsonb_typeof(data->k) <> 'string' OR data->>k = ''))
		  AND (data->>'registration_reference'=data->>'registration') IS NOT FALSE
		  AND (data->>'taxpayer_reference'=data->>'taxpayer') IS NOT FALSE`, subject, eventID)
	if err != nil {
		return nil, err
	}
	var direct []string
	var links []domain.OfficeSubject
	var link domain.OfficeSubject
	var directOffice string
	_, err = pgx.ForEachRow(rows, []any{&link.Reference, &link.Registration, &link.Taxpayer, &link.TaxType, &directOffice}, func() error {
		if link.Registration != "" || link.Taxpayer != "" {
			links = append(links, link)
		} else if office != "" && directOffice == office {
			direct = append(direct, link.Reference)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	current, err := Subjects(ctx, tx, office, links)
	return append(direct, current...), err
}
