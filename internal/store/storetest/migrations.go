package storetest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"testing"

	accounting "github.com/mtjikuzu/civiclevy/internal/accounting/migrations"
	filing "github.com/mtjikuzu/civiclevy/internal/filing/migrations"
	audit "github.com/mtjikuzu/civiclevy/internal/simulated/audit/migrations"
	enforcement "github.com/mtjikuzu/civiclevy/internal/simulated/enforcement/migrations"
	payments "github.com/mtjikuzu/civiclevy/internal/simulated/payments/migrations"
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
			{schema: payments.Schema, files: payments.Files()},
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
	if schema == accounting.Schema {
		m.grants = accounting.CoreAccess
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

// EnableAccountingSimulation restores only the two pre-cutover insert grants
// on a disposable test database. The receiver still runs as the runtime role.
func EnableAccountingSimulation(ctx context.Context, st *store.Store) error {
	_, err := st.Exec(ctx, `SET LOCAL ROLE NONE;
		GRANT INSERT ON accounting.journal, accounting.handoff_acknowledgement
		TO civiclevy_accounting_runtime`)
	return err
}
