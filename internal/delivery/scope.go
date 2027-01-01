package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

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
	// Probe the source so a missing outbox still fails the request. Without
	// an owner query, payload fields cannot confer staff access.
	_, err := tx.Exec(ctx, fmt.Sprintf("SELECT event_id FROM %s LIMIT 0", s.tables.Outbox))
	return nil, err
}

func registryOfficeScope(ctx context.Context, tx pgx.Tx, _ store.DBTX, filter ScopeFilter) ([]string, error) {
	return assignment.DeliveryEvents(ctx, tx, filter.Office, filter.Subject, filter.EventID)
}
