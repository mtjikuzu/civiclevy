package accounting

import (
	"context"
	_ "embed"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Store shares the pool and transaction API used by the simulated receiver.
type Store = store.Store

//go:embed core_access.sql
var coreAccess string

// OpenStore configures the existing Accounting schema and migration history.
// The registry must initialize core before this store is initialized.
func OpenStore(ctx context.Context, url string, opts ...store.Option) (*Store, error) {
	options := []store.Option{
		store.WithSchema(Schema),
		store.WithRuntimeRole(RuntimeRole),
		store.WithVersionTable(VersionTable),
		store.WithMigrations(Migrations()),
		store.WithSchemaBootstrap(Schema),
		store.WithRuntimeGrants(coreAccess),
	}
	options = append(options, opts...)
	return store.New(ctx, url, options...)
}
