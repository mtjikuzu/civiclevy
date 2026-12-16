package store

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// integrationURL provisions a uniquely named disposable database and returns
// a URL for it. It registers cleanup that drops the database. It skips when
// CIVICLEVY_TEST_DATABASE_URL is unset.
func integrationURL(t *testing.T) string {
	t.Helper()
	base := os.Getenv("CIVICLEVY_TEST_DATABASE_URL")
	if base == "" {
		if os.Getenv("CIVICLEVY_REQUIRE_DB") == "1" {
			t.Fatal("CIVICLEVY_TEST_DATABASE_URL not set")
		}
		t.Skip("CIVICLEVY_TEST_DATABASE_URL not set")
	}

	ctx := context.Background()
	name := fmt.Sprintf("civiclevy_test_%d", time.Now().UnixNano())

	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect to admin database: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		_ = admin.Close(ctx)
		t.Fatalf("create test database: %v", err)
	}
	_ = admin.Close(ctx)

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse test database url: %v", err)
	}
	u.Path = "/" + name

	t.Cleanup(func() {
		drop, err := pgx.Connect(context.Background(), base)
		if err != nil {
			t.Errorf("connect to admin database for cleanup: %v", err)
			return
		}
		defer func() { _ = drop.Close(context.Background()) }()
		if _, err := drop.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()); err != nil {
			t.Errorf("drop test database: %v", err)
		}
	})

	return u.String()
}

func newTestStore(t *testing.T, url string) *Store {
	t.Helper()
	s, err := New(context.Background(), url)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestInitTwiceLeavesSameSchemaVersion(t *testing.T) {
	s := newTestStore(t, integrationURL(t))
	ctx := context.Background()

	if err := s.Init(ctx); err != nil {
		t.Fatalf("first Init: %v", err)
	}
	first, err := s.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion after first Init: %v", err)
	}

	if err := s.Init(ctx); err != nil {
		t.Fatalf("second Init: %v", err)
	}
	second, err := s.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion after second Init: %v", err)
	}

	if first != second {
		t.Fatalf("schema version changed across init: first=%d second=%d", first, second)
	}
	if first != s.expected {
		t.Fatalf("schema version = %d, want expected %d", first, s.expected)
	}
}

func TestFailedTransactionLeavesNoRows(t *testing.T) {
	s := newTestStore(t, integrationURL(t))
	ctx := context.Background()

	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO technical_write_probe (note) VALUES ($1)", "rolled-back"); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("insert probe row: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback: %v", err)
	}

	n, err := s.CountRows(ctx)
	if err != nil {
		t.Fatalf("CountRows: %v", err)
	}
	if n != 0 {
		t.Fatalf("rows after rollback = %d, want 0", n)
	}
}

func TestRecordWriteCommits(t *testing.T) {
	s := newTestStore(t, integrationURL(t))
	ctx := context.Background()

	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	id, err := s.RecordWrite(ctx, "committed")
	if err != nil {
		t.Fatalf("RecordWrite: %v", err)
	}
	if id == 0 {
		t.Fatal("RecordWrite returned id 0")
	}

	n, err := s.CountRows(ctx)
	if err != nil {
		t.Fatalf("CountRows: %v", err)
	}
	if n != 1 {
		t.Fatalf("rows after commit = %d, want 1", n)
	}
}

func TestReadinessAfterMigrationsOnly(t *testing.T) {
	s := newTestStore(t, integrationURL(t))
	ctx := context.Background()

	if err := s.Ready(ctx); err == nil {
		t.Fatal("Ready before migrations = nil, want error")
	}

	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	if err := s.Ready(ctx); err != nil {
		t.Fatalf("Ready after migrations = %v, want nil", err)
	}
}
