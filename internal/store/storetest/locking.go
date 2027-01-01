package storetest

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// RaceOnRow holds one row until both operations are waiting, starting first
// before second. Opposite lock orders then form a cycle on release. Observe
// the database's wait queue instead of relying on goroutine scheduling.
func RaceOnRow(t *testing.T, st *store.Store, query, ref string, first, second func()) {
	t.Helper()
	if err := raceOnRow(t.Context(), st, query, ref, first, second); err != nil {
		t.Fatalf("race on %s: %v", ref, err)
	}
}

func raceOnRow(ctx context.Context, st *store.Store, query, ref string, first, second func()) error {
	var wg sync.WaitGroup
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var locked string
		if err := tx.QueryRow(ctx, query, ref).Scan(&locked); err != nil {
			return err
		}
		for i, run := range []func(){first, second} {
			wg.Go(run)
			if err := waitForLocks(ctx, st, i+1); err != nil {
				return err
			}
		}
		return nil
	})
	wg.Wait()
	return err
}

func waitForLocks(ctx context.Context, st *store.Store, want int) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		var waiting int
		err := st.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND cardinality(pg_blocking_pids(pid)) > 0`).Scan(&waiting)
		if err != nil {
			return fmt.Errorf("waiting for %d blocked operations: %w", want, err)
		}
		if waiting >= want {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
}
