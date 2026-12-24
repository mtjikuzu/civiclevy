package wiring

import (
	"context"
	"errors"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// OpenFilingStore opens a store on url whose connections switch to Filing's
// runtime role and set search_path to filing, exactly as the registry store
// does for its schema. Callers apply registry migrations before Filing's.
func OpenFilingStore(ctx context.Context, url string, opts ...store.Option) (*store.Store, error) {
	options := []store.Option{
		store.WithSchema(filing.Schema),
		store.WithRuntimeRole(filing.RuntimeRole),
		store.WithVersionTable(filing.VersionTable),
		store.WithMigrations(filing.Migrations()),
		store.WithSchemaOwner(store.OwnerRole),
	}
	options = append(options, opts...)
	return store.New(ctx, url, options...)
}

// Stores pairs the module stores the service opens on one database.
type Stores struct {
	Registry *store.Store
	Filing   *store.Store
}

// Ready checks both module stores and reports each schema version mismatch
// with the module it belongs to.
func (s *Stores) Ready(ctx context.Context) error {
	var errs []error
	if s == nil || s.Registry == nil {
		errs = append(errs, errors.New("registry store is not configured"))
	} else if err := s.Registry.Ready(ctx); err != nil {
		errs = append(errs, fmt.Errorf("registry: %w", err))
	}
	if s == nil || s.Filing == nil {
		errs = append(errs, errors.New("filing store is not configured"))
	} else if err := s.Filing.Ready(ctx); err != nil {
		errs = append(errs, fmt.Errorf("filing: %w", err))
	}
	return errors.Join(errs...)
}

// Close releases both module stores.
func (s *Stores) Close() {
	if s == nil {
		return
	}
	if s.Registry != nil {
		s.Registry.Close()
	}
	if s.Filing != nil {
		s.Filing.Close()
	}
}
