package store_test

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

var defaultMigrations = os.DirFS("migrations")

// integrationURL provisions a uniquely named disposable database and returns
// a URL for it. It registers cleanup that drops the database. It skips when
// CIVICLEVY_TEST_DATABASE_URL is unset.
func integrationURL(t *testing.T) string {
	t.Helper()
	return storetest.URL(t)
}

func expectedSchemaVersion(t *testing.T) int64 {
	t.Helper()
	entries, err := fs.ReadDir(defaultMigrations, ".")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	var latest int64
	for _, entry := range entries {
		prefix, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			t.Fatalf("parse migration %s: %v", entry.Name(), err)
		}
		if version > latest {
			latest = version
		}
	}
	return latest
}

func newTestStore(t *testing.T, url string) *store.Store {
	t.Helper()
	s, err := store.New(t.Context(), url)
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
	want := expectedSchemaVersion(t)
	if first != want {
		t.Fatalf("schema version = %d, want expected %d", first, want)
	}
}

func TestFailedTransactionLeavesNoRows(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	ctx := t.Context()

	err := s.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO technical_write_probe (note) VALUES ('rolled-back')"); err != nil {
			return err
		}
		return errors.New("injected failure after insert")
	})
	if err == nil {
		t.Fatal("WithTx = nil, want error")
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
	s := storetest.New(t)
	ctx := t.Context()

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
	if _, err := store.New(t.Context(), "://not-a-url"); err == nil {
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
	s := storetest.NewAdmin(t)
	ctx := t.Context()

	if _, err := s.Exec(ctx, "DELETE FROM goose_db_version"); err != nil {
		t.Fatalf("delete version rows: %v", err)
	}

	if err := s.Ready(ctx); err == nil {
		t.Fatal("Ready with schema behind = nil, want error")
	}
}

func TestReadyWhenSchemaAhead(t *testing.T) {
	t.Parallel()
	s := storetest.NewAdmin(t)
	ctx := t.Context()

	if _, err := s.Exec(ctx,
		"INSERT INTO goose_db_version (version_id, is_applied) VALUES ($1, true)",
		expectedSchemaVersion(t)+1,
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

	s, err := store.New(t.Context(), integrationURL(t), store.WithMigrations(broken), store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(s.Close)
	ctx := t.Context()

	if err := s.Init(ctx); err == nil || !strings.Contains(err.Error(), "00001_broken.sql") {
		t.Fatalf("Init with broken migration = %v, want error naming the file", err)
	}

	var exists bool
	if err := s.QueryRow(ctx,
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
	if _, err := store.New(t.Context(), integrationURL(t), store.WithMigrations(empty)); err == nil {
		t.Fatal("New with empty migrations = nil, want error")
	}
}

func TestClosedPoolWriteAndCountErrors(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	ctx := t.Context()

	s.Close()

	if _, err := s.RecordWrite(ctx, "note"); err == nil {
		t.Fatal("RecordWrite after pool close = nil, want error")
	}
	if _, err := s.CountRows(ctx); err == nil {
		t.Fatal("CountRows after pool close = nil, want error")
	}
}

func TestWithTxCommits(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	ctx := t.Context()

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
	s := storetest.New(t)
	ctx := t.Context()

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
	s := storetest.New(t)
	ctx := t.Context()

	func() {
		defer func() {
			if recover() == nil {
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
	s := storetest.New(t)
	ctx := t.Context()

	var db store.DBTX = s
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

func TestE11iReportingPoolReservesHeartbeatAndCapsConnections(t *testing.T) {
	t.Parallel()
	db, err := store.New(t.Context(), integrationURL(t), store.ReportingPool())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	scan, err := db.Query(t.Context(), "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	defer scan.Close()
	heartbeat, err := db.Query(t.Context(), "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	defer heartbeat.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err = db.Exec(ctx, "SELECT 1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("third connection should queue: %v", err)
	}
	scan.Close()
	if _, err = db.Exec(t.Context(), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeRoleSwitchFailureSurfacesOnConnect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := integrationURL(t)
	role := storetest.DatabaseName(t.Name())
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect bootstrap: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	if _, err := admin.Exec(ctx, "CREATE ROLE "+storetestQuote(role)+" LOGIN"); err != nil {
		t.Fatalf("create probe role: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+storetestQuote(role)); err != nil {
			t.Errorf("drop probe role: %v", err)
		}
	})
	s, err := store.New(ctx, roleURL(t, base, role))
	if err != nil {
		t.Fatalf("New with non-member role URL: %v", err)
	}
	t.Cleanup(s.Close)
	if err := s.Ready(ctx); err == nil || !strings.Contains(err.Error(), "switch to runtime role") {
		t.Fatalf("Ready as non-member = %v, want runtime role switch error", err)
	}
}

func storetestQuote(identifier string) string {
	return pgx.Identifier{identifier}.Sanitize()
}

func TestSaturatedWorkerPoolLeavesRequestConnectionsAvailable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.New(t)
	workers, err := st.WorkerPool(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	err = workers.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var timeout string
		if err := tx.QueryRow(ctx, "SHOW statement_timeout").Scan(&timeout); err != nil {
			return err
		}
		if timeout != "10s" {
			t.Errorf("worker statement timeout = %q", timeout)
		}
		// The only worker connection is checked out by this transaction.
		wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if _, err := workers.Exec(wait, "SELECT 1"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("second worker = %v", err)
		}
		_, err := st.Exec(ctx, "SELECT 1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCommandCommitAndSavepoints(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	var called bool
	guard := func(context.Context, pgx.Tx) error { return nil }
	err := st.WithCommand(t.Context(), guard, func(ctx context.Context) error {
		const insert = "INSERT INTO technical_write_probe (note) VALUES ('one')"
		if _, err := st.Exec(ctx, insert); err != nil {
			return err
		}
		stop := errors.New("rollback inner write")
		err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, insert); err != nil {
				return err
			}
			return stop
		})
		if !errors.Is(err, stop) {
			t.Errorf("savepoint rollback: %v", err)
		}
		st.AfterCommit(ctx, func(ctx context.Context) {
			called = true
			if n, err := st.CountRows(ctx); err != nil || n != 1 {
				t.Errorf("committed rows=%d err=%v", n, err)
			}
		})
		if called {
			t.Error("ran before commit")
		}
		return nil
	})
	if err != nil || !called {
		t.Fatalf("command err=%v, after commit called=%v", err, called)
	}
}

func TestCommandGuardFencesAllStoreAccess(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	lost := errors.New("reservation lost")
	err := st.WithCommand(t.Context(), func(context.Context, pgx.Tx) error { return lost }, func(ctx context.Context) error {
		st.AfterCommit(ctx, func(context.Context) { t.Error("callback after rollback") })
		if _, err := st.Exec(ctx, "SELECT 1"); !errors.Is(err, lost) {
			t.Errorf("exec: %v", err)
		}
		rows, err := st.Query(ctx, "SELECT 1")
		if rows != nil {
			rows.Close()
		}
		if !errors.Is(err, lost) {
			t.Errorf("query: %v", err)
		}
		var n int
		if err := st.QueryRow(ctx, "SELECT 1").Scan(&n); !errors.Is(err, lost) {
			t.Errorf("row: %v", err)
		}
		return st.WithTx(ctx, func(context.Context, pgx.Tx) error { return nil })
	})
	if !errors.Is(err, lost) {
		t.Fatalf("transaction: %v", err)
	}
}

func TestRepeatableReadCommandRestartsWithFreshSnapshot(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	var guards int
	guard := func(ctx context.Context, tx pgx.Tx) error {
		guards++
		var isolation string
		if err := tx.QueryRow(ctx, "SHOW transaction_isolation").Scan(&isolation); err != nil {
			return err
		}
		if isolation != "repeatable read" {
			t.Errorf("reservation isolation = %s", isolation)
		}
		return nil
	}
	parent := t.Context()
	err := st.WithCommand(parent, guard, func(ctx context.Context) error {
		abortSnapshot(ctx, t, st)
		if _, err := st.Exec(parent, snapshotInsert); err != nil {
			return err
		}
		return st.WithRepeatableRead(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var n int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM technical_write_probe").Scan(&n); err != nil {
				return err
			}
			if n != 1 {
				t.Errorf("snapshot sees %d rows, want only the independent write", n)
			}
			_, err := tx.Exec(ctx, snapshotInsert)
			return err
		})
	})
	if err != nil || guards != 2 {
		t.Fatalf("command error = %v, guard calls = %d", err, guards)
	}
	if n, err := st.CountRows(t.Context()); err != nil || n != 2 {
		t.Fatalf("committed writes = %d, %v", n, err)
	}
}

const snapshotInsert = "INSERT INTO technical_write_probe (note) VALUES ('attempt')"

func abortSnapshot(ctx context.Context, t *testing.T, st *store.Store) {
	t.Helper()
	abort := errors.New("snapshot invalidated")
	err := st.WithRepeatableRead(ctx, func(ctx context.Context, tx pgx.Tx) error {
		st.AfterCommit(ctx, func(context.Context) { t.Error("aborted attempt callback ran") })
		if _, err := tx.Exec(ctx, snapshotInsert); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("first attempt: %v", err)
	}
}
