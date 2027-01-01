package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const scopeIsolation = "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"

// ShareSnapshot gives a newly opened module transaction the same view of
// committed data as the repeatable-read transaction making the decision.
// Both connections keep their own runtime roles. PostgreSQL requires a
// literal for SET TRANSACTION SNAPSHOT, so let pgx quote it client-side.
func ShareSnapshot(ctx context.Context, from store.DBTX, to pgx.Tx) error {
	var snapshot string
	if err := from.QueryRow(ctx, "SELECT pg_export_snapshot()").Scan(&snapshot); err != nil {
		return fmt.Errorf("export delivery snapshot: %w", err)
	}
	_, err := to.Exec(ctx, scopeIsolation+"; SET TRANSACTION SNAPSHOT $1", pgx.QueryExecModeSimpleProtocol, snapshot)
	if err != nil {
		return fmt.Errorf("import delivery snapshot: %w", err)
	}
	return nil
}

// Always acquire Registry before a source and its supporting readers, for
// both status and recovery. Sources without a scope never consult Registry.
func (d *Dispatcher) withSourceSnapshot(ctx context.Context, registry pgx.Tx, source *sourceBinding, run func(pgx.Tx) error) error {
	if source == nil || source.store == d.store {
		return run(registry)
	}
	if source.store == nil {
		return fmt.Errorf("source %q store unavailable", source.name())
	}
	return source.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if source.spec.OfficeScope != nil {
			if err := ShareSnapshot(ctx, registry, tx); err != nil {
				return err
			}
		}
		return run(tx)
	})
}

// The source transaction holds the letter lock and commits the requeue and
// history together. For Registry letters the same transaction does both jobs.
func (d *Dispatcher) withRecoverySnapshot(ctx context.Context, source *sourceBinding, run func(tx, registry pgx.Tx) error) error {
	return d.store.WithTx(ctx, func(ctx context.Context, registry pgx.Tx) error {
		if _, err := registry.Exec(ctx, scopeIsolation); err != nil {
			return err
		}
		return d.withSourceSnapshot(ctx, registry, source, func(tx pgx.Tx) error {
			return run(tx, registry)
		})
	})
}
