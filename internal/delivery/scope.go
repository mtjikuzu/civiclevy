package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/registration/assignment"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// ScopeFilter restricts a status lookup by subject or recovery by exact event.
type ScopeFilter struct {
	Office, Subject, EventID string
}

// OfficeScope selects only the outbox IDs assigned to the caller's office.
// The Registry reader lets sources without local assignment views look up
// current registration facts without cross-schema grants.
type OfficeScope func(context.Context, pgx.Tx, store.DBTX, ScopeFilter) ([]string, error)

func (s *sourceBinding) visibleEvents(ctx context.Context, tx pgx.Tx, registry store.DBTX, filter ScopeFilter) ([]string, error) {
	if s.spec.OfficeScope != nil {
		return s.spec.OfficeScope(ctx, tx, registry, filter)
	}
	return MatchingEvents(ctx, tx, fmt.Sprintf(`
		SELECT event_id FROM %s
		WHERE ($1='' OR subject=$1) AND ($2='' OR event_id=$2) AND data->>'office'=$3`,
		s.tables.Outbox), filter.Subject, filter.EventID, filter.Office)
}

// MatchingEvents collects a source's office-scoped event IDs in one query.
func MatchingEvents(ctx context.Context, db store.DBTX, query string, args ...any) ([]string, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("resolve delivery office: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func registryOfficeScope(ctx context.Context, tx pgx.Tx, _ store.DBTX, filter ScopeFilter) ([]string, error) {
	// A draft can belong directly to an office. Once there is an identity,
	// its current assignment takes precedence over the historical office.
	rows, err := tx.Query(ctx, `
		SELECT event_id,COALESCE(data->>'registration_reference',data->>'registration',''),
		       COALESCE(data->>'taxpayer_reference',data->>'taxpayer',''),
		       COALESCE(data->>'tax_type',''),COALESCE(data->>'office','')
		FROM registry.domain_events_outbox
		WHERE ($1='' OR subject=$1) AND ($2='' OR event_id=$2)
		  AND (data->>'registration_reference'=data->>'registration') IS NOT FALSE
		  AND (data->>'taxpayer_reference'=data->>'taxpayer') IS NOT FALSE`, filter.Subject, filter.EventID)
	if err != nil {
		return nil, err
	}
	var direct []string
	var links []domain.OfficeSubject
	var link domain.OfficeSubject
	var office string
	_, err = pgx.ForEachRow(rows, []any{&link.Reference, &link.Registration, &link.Taxpayer, &link.TaxType, &office}, func() error {
		if link.Registration != "" || link.Taxpayer != "" {
			links = append(links, link)
		} else if office != "" && office == filter.Office {
			direct = append(direct, link.Reference)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	current, err := assignment.Subjects(ctx, tx, filter.Office, links)
	return append(direct, current...), err
}
