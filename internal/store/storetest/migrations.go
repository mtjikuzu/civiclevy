package storetest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	accounting "github.com/mtjikuzu/civiclevy/internal/accounting/migrations"
	filing "github.com/mtjikuzu/civiclevy/internal/filing/migrations"
	payments "github.com/mtjikuzu/civiclevy/internal/payments/migrations"
	audit "github.com/mtjikuzu/civiclevy/internal/simulated/audit/migrations"
	enforcement "github.com/mtjikuzu/civiclevy/internal/simulated/enforcement/migrations"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type module struct {
	schema string
	files  fs.FS
	grants string
}

type templateScope uint8

const (
	allModules templateScope = iota
	registryOnly
	filingOnly
	accountingOnly
)

// The registry establishes the shared roles and core schema first. Keep the
// remaining sets in startup order for both hashing and migration. Import only
// the SQL packages so module tests can use storetest without import cycles.
func (scope templateScope) modules() []module {
	switch scope {
	case registryOnly:
		return nil
	case filingOnly:
		return []module{{schema: filing.Schema, files: filing.Files()}}
	case accountingOnly:
		return []module{{schema: accounting.Schema, files: accounting.Files(), grants: accounting.CoreAccess}}
	default:
		return []module{
			{schema: filing.Schema, files: filing.Files()},
			{schema: accounting.Schema, files: accounting.Files(), grants: accounting.CoreAccess},
			{schema: enforcement.Schema, files: enforcement.Files()},
			{schema: payments.Schema, files: payments.Files(), grants: payments.CoreAccess},
			{schema: audit.Schema, files: audit.Files()},
		}
	}
}

// TemplateName identifies a sealed database by all its embedded migrations.
func TemplateName() (string, error) {
	return allModules.name()
}

func (scope templateScope) name() (string, error) {
	registry, err := store.MigrationsDigest()
	if err != nil {
		return "", err
	}
	return templateName(registry, scope.modules())
}

func templateName(registry string, modules []module) (string, error) {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "registry:%s\n", registry)
	for _, m := range modules {
		digest, err := store.DigestMigrations(m.files)
		if err != nil {
			return "", fmt.Errorf("digest %s: %w", m.schema, err)
		}
		_, _ = fmt.Fprintf(h, "%s:%s\n", m.schema, digest)
	}
	_, _ = fmt.Fprintln(h, "layout:no-non-unique-indexes+accounting-core-access+payments-core-access+compacted+estimates-reset")
	return fmt.Sprintf("%s%x", templatePrefix, h.Sum(nil)[:12]), nil
}

// FreshModuleURL migrates a fresh clone with the sealed registry prerequisites
// and the specified module. The registry schema is already applied by the
// template, so only the module migrations run in the new database.
func FreshModuleURL(t *testing.T, schema string, files fs.FS) string {
	t.Helper()
	u, err := registryOnly.provisionMigrated(t, baseURL(t))
	if err != nil {
		t.Fatalf(fatalFormat, err)
	}
	m := module{schema: schema, files: files}
	switch schema {
	case accounting.Schema:
		m.grants = accounting.CoreAccess
	case payments.Schema:
		m.grants = payments.CoreAccess
	}
	err = applyMigrations(t.Context(), u, moduleOptions(m)...)
	if err != nil {
		t.Fatalf(fatalFormat, fmt.Errorf("migrate %s: %w", schema, err))
	}
	return u
}

func moduleOptions(m module) []store.Option {
	return []store.Option{
		store.WithSchema(m.schema),
		store.WithSchemaBootstrap(m.schema),
		store.WithVersionTable(m.schema + ".goose_db_version"),
		store.WithMigrations(m.files),
		store.WithRuntimeGrants(m.grants),
		store.WithoutRuntimeRole(),
	}
}

func migrateModules(ctx context.Context, u string, modules []module) error {
	if err := applyMigrations(ctx, u); err != nil {
		return fmt.Errorf("migrate registry: %w", err)
	}
	return applyModuleMigrations(ctx, u, modules)
}

func applyModuleMigrations(ctx context.Context, u string, modules []module) error {
	for _, m := range modules {
		if err := applyMigrations(ctx, u, moduleOptions(m)...); err != nil {
			return fmt.Errorf("migrate %s: %w", m.schema, err)
		}
	}
	return nil
}

func applyMigrations(ctx context.Context, u string, opts ...store.Option) error {
	s, err := store.New(ctx, u, opts...)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.Init(ctx)
}

// trimTemplate removes performance-only indexes and compacts the disposable
// template. The tests still get every table, constraint and uniqueness rule;
// skipping non-unique secondary indexes keeps each clone smaller and reduces
// index maintenance on per-test inserts and updates.
func trimTemplate(ctx context.Context, u string) error {
	cfg, err := pgx.ParseConfig(u)
	if err != nil {
		return fmt.Errorf("parse template url for trim: %w", err)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect template for trim: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	_, err = conn.Exec(ctx, `DO $$
DECLARE
    item record;
BEGIN
    FOR item IN
        SELECT n.nspname, c.relname
          FROM pg_index i
          JOIN pg_class c ON c.oid = i.indexrelid
          JOIN pg_namespace n ON n.oid = c.relnamespace
         WHERE NOT i.indisunique
           AND NOT EXISTS (SELECT 1 FROM pg_constraint con WHERE con.conindid = i.indexrelid)
           AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
    LOOP
        EXECUTE format('DROP INDEX %I.%I', item.nspname, item.relname);
    END LOOP;
END $$;`)
	if err != nil {
		return fmt.Errorf("drop non-unique template indexes: %w", err)
	}
	if _, err := conn.Exec(ctx, "VACUUM (FULL)"); err != nil {
		return fmt.Errorf("compact template: %w", err)
	}
	if _, err := conn.Exec(ctx, `UPDATE pg_class c
		SET reltuples = -1, relpages = 0
		FROM pg_namespace n
		WHERE n.oid = c.relnamespace
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')`); err != nil {
		return fmt.Errorf("reset template planner estimates: %w", err)
	}
	return nil
}

// EnableAccountingSimulation restores only the two pre-cutover insert grants
// on a disposable test database. The receiver still runs as the runtime role.
func EnableAccountingSimulation(ctx context.Context, st *store.Store) error {
	_, err := st.Exec(ctx, `SET LOCAL ROLE NONE;
		GRANT INSERT ON accounting.journal, accounting.handoff_acknowledgement
		TO civiclevy_accounting_runtime`)
	return err
}

// MigrationsThrough returns the migrations of files numbered up to version,
// the set an older build shipped. Tests apply it with FreshModuleURL to build
// a database as that build left it, then fill it with legacy data.
func MigrationsThrough(t *testing.T, files fs.FS, version int) fs.FS {
	t.Helper()
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	older := fstest.MapFS{}
	for _, entry := range entries {
		prefix, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(prefix)
		if err != nil {
			t.Fatalf("migration %s has no version: %v", entry.Name(), err)
		}
		if number > version {
			continue
		}
		data, err := fs.ReadFile(files, entry.Name())
		if err != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), err)
		}
		older[entry.Name()] = &fstest.MapFile{Data: data}
	}
	return older
}
