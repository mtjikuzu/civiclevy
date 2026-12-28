package accounting

import (
	"context"

	accountingmigrations "github.com/mtjikuzu/civiclevy/internal/accounting/migrations"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Store shares the pool and transaction API used by the simulated receiver.
type Store = store.Store

// OpenStore configures the existing Accounting schema and migration history.
// The registry must initialize core before this store is initialized.
func OpenStore(ctx context.Context, url string, opts ...store.Option) (*Store, error) {
	options := []store.Option{
		store.WithSchema(Schema),
		store.WithRuntimeRole(RuntimeRole),
		store.WithVersionTable(VersionTable),
		store.WithMigrations(Migrations()),
		store.WithSchemaBootstrap(Schema),
		store.WithRuntimeGrants(accountingmigrations.CoreAccess),
	}
	options = append(options, opts...)
	return store.New(ctx, url, options...)
}
