package store

import (
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"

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

	ctx := t.Context()
	name := "civiclevy_test_" + strings.ToLower(strings.ReplaceAll(t.Name(), "/", "_"))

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
	s, err := New(t.Context(), url)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestInitTwiceLeavesSameSchemaVersion(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()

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
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()

	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	if _, err := s.recordWrite(ctx, "rolled-back", func() error {
		return errors.New("injected failure after insert")
	}); err == nil {
		t.Fatal("recordWrite = nil, want error")
	}

	n, err := s.CountRows(ctx)
	if err != nil {
		t.Fatalf("CountRows: %v", err)
	}
	if n != 0 {
		t.Fatalf("rows after failed write = %d, want 0", n)
	}
}

func TestRecordWriteCommits(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()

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
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()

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

func TestNewInvalidURL(t *testing.T) {
	t.Parallel()
	if _, err := New(t.Context(), "://not-a-url"); err == nil {
		t.Fatal("New with invalid URL = nil, want error")
	}
}

// closedPortURL returns a database URL pointing at a local port that is
// guaranteed to be closed when this helper returns.
func closedPortURL(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	return "postgres://nobody@127.0.0.1:" + port + "/nope?sslmode=disable"
}

func TestUnreachableDatabase(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, closedPortURL(t))
	ctx := t.Context()

	if err := s.Ready(ctx); err == nil {
		t.Fatal("Ready against closed port = nil, want error")
	}
	if err := s.Init(ctx); err == nil {
		t.Fatal("Init against closed port = nil, want error")
	}
}

func TestReadyWhenSchemaBehind(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()

	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, err := s.pool.Exec(ctx, "DELETE FROM goose_db_version"); err != nil {
		t.Fatalf("delete version rows: %v", err)
	}

	if err := s.Ready(ctx); err == nil {
		t.Fatal("Ready with schema behind = nil, want error")
	}
}

func TestReadyWhenSchemaAhead(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()

	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, err := s.pool.Exec(ctx,
		"INSERT INTO goose_db_version (version_id, is_applied) VALUES ($1, true)",
		s.expected+1,
	); err != nil {
		t.Fatalf("insert ahead version: %v", err)
	}

	if err := s.Ready(ctx); err == nil {
		t.Fatal("Ready with schema ahead = nil, want error")
	}
}

func TestInterruptedMigrationLeavesNoPartialChange(t *testing.T) {
	t.Parallel()
	broken := fstest.MapFS{
		"00001_broken.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE partial_probe (id bigint PRIMARY KEY);
THIS IS NOT VALID SQL;
-- +goose Down
DROP TABLE partial_probe;
`)},
	}

	s, err := New(t.Context(), integrationURL(t), WithMigrations(broken))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(s.Close)
	ctx := t.Context()

	if err := s.Init(ctx); err == nil {
		t.Fatal("Init with broken migration = nil, want error")
	}

	var exists bool
	if err := s.pool.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'partial_probe')",
	).Scan(&exists); err != nil {
		t.Fatalf("check partial_probe existence: %v", err)
	}
	if exists {
		t.Fatal("partial_probe exists after failed migration, want absent")
	}

	version, err := s.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if version != 0 {
		t.Fatalf("schema version after failed migration = %d, want 0", version)
	}
}

func TestNewWithNoMigrations(t *testing.T) {
	t.Parallel()
	empty := fstest.MapFS{}
	if _, err := New(t.Context(), integrationURL(t), WithMigrations(empty)); err == nil {
		t.Fatal("New with empty migrations = nil, want error")
	}
}

func TestClosedPoolWriteAndCountErrors(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()

	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	s.pool.Close()

	if _, err := s.recordWrite(ctx, "note", nil); err == nil {
		t.Fatal("recordWrite after pool close = nil, want error")
	}
	if _, err := s.CountRows(ctx); err == nil {
		t.Fatal("CountRows after pool close = nil, want error")
	}
}

func TestWithTxCommits(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()
	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	err := s.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO technical_write_probe (note) VALUES ('withtx-committed')")
		return err
	})
	if err != nil {
		t.Fatalf("WithTx = %v, want nil", err)
	}

	n, err := s.CountRows(ctx)
	if err != nil {
		t.Fatalf("CountRows: %v", err)
	}
	if n != 1 {
		t.Fatalf("rows after commit = %d, want 1", n)
	}
}

func TestWithTxRollsBackOnError(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()
	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	err := s.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO technical_write_probe (note) VALUES ('withtx-rolled-back')"); err != nil {
			return err
		}
		return errors.New("injected failure")
	})
	if err == nil {
		t.Fatal("WithTx = nil, want error")
	}

	n, err := s.CountRows(ctx)
	if err != nil {
		t.Fatalf("CountRows: %v", err)
	}
	if n != 0 {
		t.Fatalf("rows after rollback = %d, want 0", n)
	}
}

func TestWithTxRollsBackOnPanic(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()
	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	func() {
		defer func() {
			if rec := recover(); rec == nil {
				t.Error("WithTx panic was swallowed, want it re-panicked")
			}
		}()
		_ = s.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "INSERT INTO technical_write_probe (note) VALUES ('withtx-panic')"); err != nil {
				return err
			}
			panic("boom")
		})
	}()

	n, err := s.CountRows(ctx)
	if err != nil {
		t.Fatalf("CountRows: %v", err)
	}
	if n != 0 {
		t.Fatalf("rows after panic = %d, want 0", n)
	}
}

func TestStoreSatisfiesDBTX(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, integrationURL(t))
	ctx := t.Context()
	if err := s.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	var db DBTX = s
	if _, err := db.Exec(ctx, "INSERT INTO technical_write_probe (note) VALUES ('dbtx')"); err != nil {
		t.Fatalf("DBTX.Exec: %v", err)
	}

	var note string
	if err := db.QueryRow(ctx, "SELECT note FROM technical_write_probe LIMIT 1").Scan(&note); err != nil {
		t.Fatalf("DBTX.QueryRow: %v", err)
	}
	if note != "dbtx" {
		t.Fatalf("note = %q, want dbtx", note)
	}

	rows, err := db.Query(ctx, "SELECT note FROM technical_write_probe")
	if err != nil {
		t.Fatalf("DBTX.Query: %v", err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("DBTX.Query returned no rows")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("DBTX.Query rows: %v", err)
	}
}
