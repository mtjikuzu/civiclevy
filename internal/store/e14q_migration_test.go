package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestE14qCheckpointSealsArchiveWithoutRewritingIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url := integrationURL(t)
	before, err := store.New(ctx, url, store.WithMigrations(migrationsThrough(t, 160)), store.WithoutRuntimeRole())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(before.Close)
	if err := before.Init(ctx); err != nil {
		t.Fatal(err)
	}
	writer := audit.NewWriter(clock.NewFixedClock(time.Unix(123456, 789000)))
	if err := writer.RecordRead(ctx, before, audit.Event{Actor: "reader", Target: "profile"}); err != nil {
		t.Fatal(err)
	}
	err = writer.WriteMutation(ctx, before, audit.MutationRecord{
		Target: "profile", Action: "edited", Changes: []audit.ProtectedChange{{FieldPath: "name", AfterCiphertext: []byte{0, 255}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	before.Close()
	db, err := store.New(ctx, url, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.Init(ctx); err != nil {
		t.Fatal(err)
	}
	assertSchemaCondition(t, db, `SELECT c.position=3 AND c.digest=h.digest FROM audit_checkpoint c CROSS JOIN audit_head h`, "missing archive checkpoint")
	head, err := audit.ReadChainHead(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	err = db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL timezone='Africa/Windhoek'; SET LOCAL bytea_output='escape'`); err != nil {
			return err
		}
		if err := audit.VerifyChain(ctx, tx, head); err != nil {
			return err
		}
		return writer.ProtectedRead(ctx, tx, "reader", "", "request", "profile", "lookup")
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := audit.VerifyChain(ctx, db, head); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "TRUNCATE audit_checkpoint"); err == nil {
		t.Fatal("mutable checkpoint")
	}
	if _, err := db.Exec(ctx, `ALTER TABLE mutation_audit DISABLE TRIGGER USER; DELETE FROM mutation_audit`); err != nil {
		t.Fatal(err)
	}
	var broken *audit.BrokenLink
	if err := audit.VerifyChain(ctx, db, head); !errors.As(err, &broken) || broken.Position != 3 {
		t.Fatalf("archive damage: %v", err)
	}
}
