package payments

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/simulated/payments/migrations"
	"github.com/mtjikuzu/civiclevy/internal/simulated/sender"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// OpenStore uses the Payments role for dispatch as well as intake.
func OpenStore(ctx context.Context, url string, opts ...store.Option) (*store.Store, error) {
	options := []store.Option{
		store.WithSchema(migrations.Schema), store.WithSchemaBootstrap(migrations.Schema),
		store.WithMigrations(migrations.Files()), store.WithVersionTable("payments.goose_db_version"),
		store.WithRuntimeRole("civiclevy_payments_runtime"),
	}
	return store.New(ctx, url, append(options, opts...)...)
}

// Event is the stored Payments envelope.
type Event = sender.Event

// Outgoing carries a validated payload before enqueue.
type Outgoing = sender.Outgoing
