// Package store manages the PostgreSQL connection pool and schema migrations.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store wraps a PostgreSQL connection pool and its migrated schema.
type Store struct {
	pool     *pgxpool.Pool
	db       *sql.DB
	expected int64
}

// New parses url and prepares a connection pool. It does not require the
// database to be reachable yet; connectivity is checked by Ready and Init.
func New(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create connection pool: %w", err)
	}

	goose.SetBaseFS(migrationsFS)
	if err := goose.SetDialect("postgres"); err != nil {
		pool.Close()
		return nil, fmt.Errorf("set goose dialect: %w", err)
	}

	expected, err := expectedVersion()
	if err != nil {
		pool.Close()
		return nil, err
	}

	return &Store{
		pool:     pool,
		db:       stdlib.OpenDB(*cfg.ConnConfig),
		expected: expected,
	}, nil
}

// Init applies the embedded migrations in order. It is safe to run more than
// once: already-applied migrations are skipped.
func (s *Store) Init(ctx context.Context) error {
	if err := goose.UpContext(ctx, s.db, "migrations"); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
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
	err := s.pool.QueryRow(ctx,
		"SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version WHERE is_applied",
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

// Close releases the pool and the goose connection handle.
func (s *Store) Close() {
	s.pool.Close()
	_ = s.db.Close()
}

func expectedVersion() (int64, error) {
	migrations, err := goose.CollectMigrations("migrations", 0, goose.MaxVersion)
	if err != nil {
		return 0, fmt.Errorf("collect embedded migrations: %w", err)
	}
	if len(migrations) == 0 {
		return 0, errors.New("no embedded migrations found")
	}
	return migrations[len(migrations)-1].Version, nil
}
