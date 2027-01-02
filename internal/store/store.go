// Package store manages the PostgreSQL connection pool and schema migrations.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/mtjikuzu/civiclevy/internal/protected"
)

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

// defaultMigrations is the embedded migration set, rooted at the migrations
// directory so goose's provider can read the SQL files directly.
var defaultMigrations = func() fs.FS {
	sub, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		panic(fmt.Sprintf("sub embedded migrations: %v", err))
	}
	return sub
}()

// MigrationsDigest returns a hex SHA-256 digest over the names and contents of
// the embedded migration files, in lexical order. Two builds with the same
// digest apply byte-identical migrations, so the digest identifies the schema
// that Init produces; test helpers use it to name a reusable migrated
// template database.
func MigrationsDigest() (string, error) {
	return DigestMigrations(defaultMigrations)
}

// DigestMigrations computes the same digest for a module's SQL filesystem.
func DigestMigrations(fsys fs.FS) (string, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return "", fmt.Errorf("list migrations: %w", err)
	}
	h := sha256.New()
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		body, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return "", fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		// Length-prefix both fields so no two file sets share a byte stream.
		_, _ = fmt.Fprintf(h, "%d:%s\n%d:", len(e.Name()), e.Name(), len(body))
		_, _ = h.Write(body)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Database roles created by the registry schema migration. The owner role owns
// the registry schema and its objects and runs DDL; the runtime role is the
// least-privileged session the service pool switches to.
const (
	OwnerRole   = "civiclevy_owner"
	RuntimeRole = "civiclevy_runtime"
	// CoreSchema holds the shared audit, idempotency, job and archive tables.
	CoreSchema = "core"
)

// Store wraps a PostgreSQL connection pool and its migrated schema.
type Store struct {
	key             protected.Key
	pool            *pgxpool.Pool
	db              *sql.DB
	provider        *goose.Provider
	expected        int64
	bootstrapSchema string
	runtimeGrants   string
	versionTable    string
	beforeMigrate   func(context.Context, *sql.DB) error
}

// DBTX is the subset of a database handle or transaction that queries and
// mutations need. It is satisfied by *pgxpool.Pool and pgx.Tx, so callers can
// write through either and the service can run them inside WithTx.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Option configures a Store.
type Option func(*storeConfig)

// ReportingPool limits the scan and its independent job heartbeat to two connections.
func ReportingPool() Option {
	return func(c *storeConfig) { c.reporting = true }
}

type storeConfig struct {
	reporting       bool
	key             protected.Key
	migrations      fs.FS
	schema          string
	versionTable    string
	runtimeRole     string
	bootstrapSchema string
	runtimeGrants   string
	beforeMigrate   func(context.Context, *sql.DB) error
}

// WithBeforeMigrate registers a check that Init runs on the migration
// connection after the schema bootstrap and before any migration is applied.
// A module uses it to refuse an upgrade whose data the pending migrations
// cannot accept, with an error that names what to fix. The check must not
// change data.
func WithBeforeMigrate(check func(context.Context, *sql.DB) error) Option {
	return func(c *storeConfig) { c.beforeMigrate = check }
}

// WithMigrations overrides the embedded migration set with fsys. The
// filesystem must hold versioned goose SQL files at its root.
func WithMigrations(fsys fs.FS) Option {
	return func(c *storeConfig) { c.migrations = fsys }
}

// WithSchema sets the schema that migrated queries resolve against. The
// default is registry.
func WithSchema(schema string) Option {
	return func(c *storeConfig) { c.schema = schema }
}

// WithRuntimeRole sets the least-privileged role each service connection
// switches to. An empty role leaves the pool on the connection URL's role.
func WithRuntimeRole(role string) Option {
	return func(c *storeConfig) { c.runtimeRole = role }
}

// WithVersionTable sets the goose version table name, optionally schema
// qualified. The default resolves goose_db_version through the search_path so
// the registry's first migration can move it from public.
func WithVersionTable(table string) Option {
	return func(c *storeConfig) { c.versionTable = table }
}

// WithSchemaBootstrap makes Init ensure schema exists under the owner role
// before goose creates the version table. A module whose first migration
// creates its schema needs the schema to exist first so the version table can
// sit inside it.
func WithSchemaBootstrap(schema string) Option {
	return func(c *storeConfig) { c.bootstrapSchema = schema }
}

// WithRuntimeGrants sets the module's idempotent privilege bootstrap SQL.
// Init runs it on the migration connection after the runtime role exists.
func WithRuntimeGrants(grants string) Option {
	return func(c *storeConfig) { c.runtimeGrants = grants }
}

// WithFilingSchemaBootstrap makes Init ensure the Filing schema exists under
// the owner role before goose creates the version table.
func WithFilingSchemaBootstrap() Option {
	return WithSchemaBootstrap("filing")
}

// WithoutRuntimeRole leaves the pool on its connection URL's session role.
// Tests that deliberately inspect or corrupt schema objects use it; the
// service and ordinary stores switch each connection to RuntimeRole.
func WithoutRuntimeRole() Option {
	return func(c *storeConfig) { c.runtimeRole = "" }
}

// configurePool sets the shared search_path and makes service connections run
// as the least-privileged runtime role.
// pooledTestDatabasePrefix names databases leased by storetest for reuse
// between tests. Closing a test connection flushes its pending table statistics
// so the next reset can see every table the test touched.
const pooledTestDatabasePrefix = "civiclevy_test_pool_"

const (
	pooledTestApplicationName       = "civiclevy_test_pool"
	pooledTestWorkerApplicationName = pooledTestApplicationName + "_worker"
)

func configurePool(poolCfg *pgxpool.Config, schema, runtimeRole string) {
	// Before a module schema exists, fresh migrations resolve unqualified names
	// in public. Once it exists, it is the first schema for every migrated
	// query and core holds the shared mechanisms; the runtime role has no
	// public rights.
	poolCfg.ConnConfig.RuntimeParams["search_path"] = schema + ", " + CoreSchema + ", public"
	if strings.HasPrefix(poolCfg.ConnConfig.Database, pooledTestDatabasePrefix) {
		poolCfg.ConnConfig.RuntimeParams["application_name"] = pooledTestApplicationName
		poolCfg.BeforeClose = func(conn *pgx.Conn) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _ = conn.Exec(ctx, "SELECT pg_stat_force_next_flush()")
		}
	}
	if runtimeRole == "" {
		return
	}
	poolCfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if err := assumeRole(ctx, conn, runtimeRole); err != nil {
			return err
		}
		if _, err := conn.Exec(ctx, "SET search_path = "+schema+", "+CoreSchema); err != nil {
			return fmt.Errorf("set runtime search_path: %w", err)
		}
		return nil
	}
}

func assumeRole(ctx context.Context, conn *pgx.Conn, role string) error {
	if conn.Config().User == role {
		return nil
	}
	if _, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		return fmt.Errorf("switch to runtime role %s: %w", role, err)
	}
	return nil
}

// New parses url and prepares a connection pool. It does not require the
// database to be reachable yet; connectivity is checked by Ready and Init.
func New(ctx context.Context, url string, opts ...Option) (*Store, error) {
	cfg := storeConfig{
		key:         protected.ProfileKey(nil),
		migrations:  defaultMigrations,
		schema:      "registry",
		runtimeRole: RuntimeRole,
	}
	for _, opt := range opts {
		opt(&cfg)
	}

	poolCfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if cfg.reporting {
		poolCfg.MaxConns = 2
		poolCfg.MinConns = 0
		poolCfg.MinIdleConns = 0
	}
	configurePool(poolCfg, cfg.schema, cfg.runtimeRole)
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create connection pool: %w", err)
	}

	db := stdlib.OpenDB(*poolCfg.ConnConfig)
	providerOpts := []goose.ProviderOption{}
	if cfg.versionTable != "" {
		providerOpts = append(providerOpts, goose.WithTableName(cfg.versionTable))
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, cfg.migrations, providerOpts...)
	if err != nil {
		pool.Close()
		_ = db.Close()
		return nil, fmt.Errorf("create migration provider: %w", err)
	}

	s := &Store{
		key:             cfg.key,
		pool:            pool,
		db:              db,
		provider:        provider,
		bootstrapSchema: cfg.bootstrapSchema,
		runtimeGrants:   cfg.runtimeGrants,
		versionTable:    cfg.versionTable,
		beforeMigrate:   cfg.beforeMigrate,
	}
	expected, err := s.expectedVersion()
	if err != nil {
		s.Close()
		return nil, err
	}
	s.expected = expected

	return s, nil
}

// Init applies the configured migrations in order. It is safe to run more than
// once: already-applied migrations are skipped.
func (s *Store) Init(ctx context.Context) error {
	if s.bootstrapSchema != "" {
		if err := s.ensureSchema(ctx); err != nil {
			return fmt.Errorf("ensure %s schema: %w", s.bootstrapSchema, err)
		}
	}
	if s.beforeMigrate != nil {
		if err := s.beforeMigrate(ctx, s.db); err != nil {
			return fmt.Errorf("upgrade check: %w", err)
		}
	}
	if _, err := s.provider.Up(ctx); err != nil {
		if partial, ok := errors.AsType[*goose.PartialError](err); ok {
			return fmt.Errorf("apply migration %s: %w", partial.Failed.Source.Path, err)
		}
		return fmt.Errorf("apply migrations: %w", err)
	}
	return s.ApplyRuntimeGrants(ctx)
}

// ApplyRuntimeGrants installs the module's runtime privileges on an already
// migrated database. A template clone can need these without running goose.
func (s *Store) ApplyRuntimeGrants(ctx context.Context) error {
	if s.runtimeGrants != "" {
		if _, err := s.db.ExecContext(ctx, s.runtimeGrants); err != nil {
			return fmt.Errorf("apply runtime grants: %w", err)
		}
	}
	return nil
}

// ensureSchema creates the module schema before goose creates its version
// table inside it. Parallel startups can race on schema creation, so a
// duplicate-schema error is retried like a concurrent role update.
func (s *Store) ensureSchema(ctx context.Context) error {
	return retryCatalog(ctx, 100, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx,
			"CREATE SCHEMA IF NOT EXISTS "+pgx.Identifier{s.bootstrapSchema}.Sanitize()+" AUTHORIZATION civiclevy_owner")
		return err
	})
}

func retryCatalog(ctx context.Context, attempts int, exec func(context.Context) error) error {
	var lastErr error
	for range attempts {
		err := exec(ctx)
		if err == nil {
			return nil
		}
		if !isCatalogRace(err) {
			return err
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return fmt.Errorf("create Filing schema after retries: %w", lastErr)
}

func isCatalogRace(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	switch pgErr.Code {
	case "23505", "42P06", "40001", "40P01", "XX000":
		return true
	default:
		return false
	}
}

// Ready reports nil only when the database is reachable and the schema is at
// the expected migration version.
func (s *Store) Ready(ctx context.Context) error {
	if err := s.pool.Ping(ctx); err != nil {
		return fmt.Errorf("database unreachable: %w", err)
	}
	version, err := s.SchemaVersion(ctx)
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version != s.expected {
		return fmt.Errorf("schema version %d, want %d", version, s.expected)
	}
	return nil
}

// SchemaVersion returns the last applied goose migration version, or 0 when
// no migrations have been applied yet.
func (s *Store) SchemaVersion(ctx context.Context) (int64, error) {
	var version int64
	table := "goose_db_version"
	if s.versionTable != "" {
		table = s.versionTable
	}
	err := s.pool.QueryRow(ctx,
		"SELECT COALESCE(MAX(version_id), 0) FROM "+table+" WHERE is_applied",
	).Scan(&version)
	if err != nil {
		if isUndefinedTable(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("query schema version: %w", err)
	}
	return version, nil
}

func isUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// RecordWrite inserts a row into the technical probe table inside a
// transaction, proving the transactional write path.
func (s *Store) RecordWrite(ctx context.Context, note string) (int64, error) {
	return s.recordWrite(ctx, note, nil)
}

// recordWrite runs the transactional write path. When afterInsert returns a
// non-nil error, the pending INSERT is rolled back; tests use this to prove a
// failed write leaves no partial change.
func (s *Store) recordWrite(ctx context.Context, note string, afterInsert func() error) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var id int64
	if err := tx.QueryRow(ctx,
		"INSERT INTO technical_write_probe (note) VALUES ($1) RETURNING id", note,
	).Scan(&id); err != nil {
		return 0, fmt.Errorf("insert probe row: %w", err)
	}
	if afterInsert != nil {
		if err := afterInsert(); err != nil {
			return 0, fmt.Errorf("post-insert check: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit transaction: %w", err)
	}
	return id, nil
}

// CountRows returns the number of rows in the technical probe table.
func (s *Store) CountRows(ctx context.Context) (int64, error) {
	var n int64
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM technical_write_probe").Scan(&n); err != nil {
		return 0, fmt.Errorf("count probe rows: %w", err)
	}
	return n, nil
}

// Exec implements DBTX against the command transaction or pool.
func (s *Store) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	db, err := s.database(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return db.Exec(ctx, sql, args...)
}

// Query implements DBTX against the command transaction or pool.
func (s *Store) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	db, err := s.database(ctx)
	if err != nil {
		return nil, err
	}
	return db.Query(ctx, sql, args...)
}

// QueryRow implements DBTX against the command transaction or pool.
func (s *Store) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	db, err := s.database(ctx)
	if err != nil {
		return failedRow{err}
	}
	return db.QueryRow(ctx, sql, args...)
}

// WithTx runs fn inside a transaction: it commits when fn returns nil, rolls
// back when fn returns an error or panics, and returns the commit error when
// the commit itself fails. The callback receives the transaction's context.
func (s *Store) WithTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) (err error) {
	db, err := s.database(ctx)
	if err != nil {
		return err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return
		}
		err = tx.Commit(ctx)
	}()
	err = fn(ctx, profileTx{tx, s.key})
	return err
}

// FlushTableStatistics forces pending per-table statistics on every idle
// connection to be written, so a caller that reuses a test database can see
// every table the last test changed. It returns the flushed connections'
// backend PIDs, so the caller can ignore those idle sessions and wait for any
// other session in the database to finish first.
func (s *Store) FlushTableStatistics(ctx context.Context) []int32 {
	var pids []int32
	for _, conn := range s.pool.AcquireAllIdle(ctx) {
		if _, err := conn.Exec(ctx, "SELECT pg_stat_force_next_flush()"); err == nil {
			//nolint:gosec // PostgreSQL backend PIDs are positive int4 values
			pids = append(pids, int32(conn.Conn().PgConn().PID()))
		}
		conn.Release()
	}
	return pids
}

// Close releases the pool and the goose provider.
func (s *Store) Close() {
	s.pool.Close()
	if s.provider != nil {
		_ = s.provider.Close()
	}
}

// expectedVersion returns the highest migration version known to the provider.
func (s *Store) expectedVersion() (int64, error) {
	sources := s.provider.ListSources()
	if len(sources) == 0 {
		return 0, errors.New("no embedded migrations found")
	}
	var latest int64
	for _, src := range sources {
		if src.Version > latest {
			latest = src.Version
		}
	}
	return latest, nil
}

// WorkerPool isolates background transactions from request and delivery
// connections. The parent owns migrations. Cancellation closes this pool.
func (s *Store) WorkerPool(ctx context.Context, limit int32) (*Store, error) {
	cfg := s.pool.Config()
	cfg.MinConns, cfg.MinIdleConns, cfg.MaxConns = 0, 0, limit
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "10000"
	if cfg.ConnConfig.RuntimeParams["application_name"] == pooledTestApplicationName {
		cfg.ConnConfig.RuntimeParams["application_name"] = pooledTestWorkerApplicationName
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(ctx, pool.Close)
	return &Store{pool: pool, key: s.key}, nil
}
