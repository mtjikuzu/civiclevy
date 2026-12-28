package audit

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func openChainStore(t *testing.T, url string) *store.Store {
	t.Helper()
	db, err := store.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	return db
}

func chainHead(t *testing.T, db store.DBTX, want int64) ChainHead {
	t.Helper()
	head, err := ReadChainHead(t.Context(), db)
	if err != nil || head.Position != want {
		t.Fatalf("head = %v, %v, want position %d", head, err, want)
	}
	if err := VerifyChain(t.Context(), db, head); err != nil {
		t.Fatal(err)
	}
	return head
}

func TestE14qConcurrentMutationsSurviveRestartOnceInCommitOrder(t *testing.T) {
	t.Parallel()
	url := storetest.URL(t)
	db := openChainStore(t, url)
	ctx := t.Context()
	// A nested, independent transaction commits before the outer writer,
	// even though its identity and recorded time are both later.
	err := db.WithTx(ctx, func(ctx context.Context, outer pgx.Tx) error {
		if err := RecordClearanceCreation(ctx, outer, "second", fixedTime()); err != nil {
			return err
		}
		return db.WithTx(ctx, func(ctx context.Context, inner pgx.Tx) error {
			if _, err := inner.Exec(ctx, "SET LOCAL lock_timeout='5s'"); err != nil {
				return err
			}
			return RecordClearanceCreation(ctx, inner, "first", fixedTime().Add(time.Hour))
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	saved := chainHead(t, db, 2)
	db.Close()
	reopened := openChainStore(t, url)
	if err := VerifyChain(ctx, reopened, saved); err != nil {
		t.Fatal(err)
	}
	var targets []string
	err = reopened.QueryRow(ctx, `SELECT array_agg(m.target ORDER BY l.position)
		FROM audit_link l JOIN mutation_audit m ON l.source_id=m.id WHERE l.source='mutation_audit'`).Scan(&targets)
	if err != nil || !slices.Equal(targets, []string{"first", "second"}) {
		t.Fatalf("targets %v, %v", targets, err)
	}
}

func TestE14qRollbackLeavesNoGapAndCopyRevealsFirstBrokenLink(t *testing.T) {
	t.Parallel()
	db := storetest.NewRegistryAdmin(t)
	ctx := t.Context()
	initial := chainHead(t, db, 0)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	if err := w.RecordRead(ctx, db, Event{Actor: "reader", Target: "protected", TargetKind: "profile"}); err != nil {
		t.Fatal(err)
	}
	prefix := chainHead(t, db, 2)
	rollback := errors.New("rollback")
	err := db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := RecordClearanceCreation(ctx, tx, "discard", fixedTime()); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := RecordClearanceCreation(ctx, db, "keep", fixedTime()); err != nil {
		t.Fatal(err)
	}
	saved := chainHead(t, db, 3)
	for _, head := range []ChainHead{initial, prefix} {
		if err := VerifyChain(ctx, db, head); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		sql      string
		position int64
	}{
		{"UPDATE audit_record SET scope='altered'", 1},
		{"DELETE FROM history_record", 2},
		{"UPDATE mutation_audit SET after_ciphertext='changed'", 3},
		{"DELETE FROM audit_link WHERE position=2", 2},
		{"DELETE FROM audit_link WHERE position=3; DELETE FROM mutation_audit; UPDATE audit_head SET position=2,digest=(SELECT digest FROM audit_link WHERE position=2)", 3},
	} {
		assertDamagedCopy(t, db, saved, tc.sql, tc.position)
	}
	if _, err := db.Exec(ctx, "DELETE FROM audit_link"); err == nil {
		t.Fatal("mutable links")
	}
}

func TestChainReportsStorageFailures(t *testing.T) {
	t.Parallel()
	db := storetest.NewRegistryAdmin(t)
	head := chainHead(t, db, 0)
	head.Digest[0]++
	if err := VerifyChain(t.Context(), db, head); err == nil || err.Error() != "broken audit link at position 0" {
		t.Fatalf("wrong retained digest: %v", err)
	}
	db.Close()
	if _, err := ReadChainHead(t.Context(), db); err == nil {
		t.Fatal("read closed database")
	}
	if err := VerifyChain(t.Context(), db, head); err == nil {
		t.Fatal("verified closed database")
	}
}

func assertDamagedCopy(t *testing.T, db *store.Store, saved ChainHead, damage string, want int64) {
	t.Helper()
	rollback := errors.New("discard damaged copy")
	err := db.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `ALTER TABLE audit_record DISABLE TRIGGER USER;
				ALTER TABLE history_record DISABLE TRIGGER USER;
				ALTER TABLE mutation_audit DISABLE TRIGGER USER;
				ALTER TABLE audit_link DISABLE TRIGGER USER`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, damage); err != nil {
			return err
		}
		var broken *BrokenLink
		if err := VerifyChain(ctx, tx, saved); !errors.As(err, &broken) || broken.Position != want {
			t.Errorf("%s: got %v, want break at %d", damage, err, want)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
}
