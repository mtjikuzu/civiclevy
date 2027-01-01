package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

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
	// Profile and transfer certificate requests carry only a taxpayer reference.
	return MatchingEvents(ctx, tx, `
		SELECT o.event_id FROM registry.domain_events_outbox o
		WHERE ($1='' OR o.subject=$1) AND ($2='' OR o.event_id=$2)
		  AND COALESCE(NULLIF(o.data->>'office',''),
		      (SELECT p.office FROM registry.taxpayer t JOIN registry.party p ON p.reference=t.party
		       WHERE t.reference=o.data->>'taxpayer_reference'))=$3`,
		filter.Subject, filter.EventID, filter.Office)
}
