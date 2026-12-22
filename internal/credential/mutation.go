package credential

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Issuance can be called directly or as part of an existing registry transaction.
func issueAtomic[T any](ctx context.Context, db store.DBTX, issue func(pgx.Tx) (T, error)) (T, error) {
	if tx, ok := db.(pgx.Tx); ok {
		return issue(tx)
	}
	var result T
	run := func(tx pgx.Tx) error {
		var err error
		result, err = issue(tx)
		return err
	}
	var err error
	switch pool := db.(type) {
	case *store.Store:
		err = pool.WithTx(ctx, func(_ context.Context, tx pgx.Tx) error { return run(tx) })
	case interface {
		Begin(context.Context) (pgx.Tx, error)
	}:
		err = pgx.BeginFunc(ctx, pool, run)
	default:
		err = fmt.Errorf("issue credential: transaction unavailable")
	}
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

func recordIssue(ctx context.Context, tx pgx.Tx, ref string, now time.Time) error {
	return audit.WriteState(ctx, tx, audit.StateChange{Target: ref, Kind: "issued_credential", Action: "credential_issued", After: StatusValid, At: now})
}

func recordInvalidation(ctx context.Context, tx pgx.Tx, ref, reason string, now time.Time) error {
	return audit.WriteState(ctx, tx, audit.StateChange{Target: ref, Kind: "issued_credential", Action: "credential_invalidated", Before: StatusValid, After: StatusInvalid, Reason: reason, At: now})
}
