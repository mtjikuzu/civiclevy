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
}

type templateScope uint8

const (
	allModules templateScope = iota
	registryOnly
)

// The registry establishes the shared roles and core schema first. Keep the
// remaining sets in startup order for both hashing and migration. Import only
// the SQL packages so module tests can use storetest without import cycles.
func (scope templateScope) modules() []module {
	if scope == registryOnly {
		return nil
	}
	return []module{
		{filing.Schema, filing.Files()},
		{accounting.Schema, accounting.Files()},
		{enforcement.Schema, enforcement.Files()},
		{payments.Schema, payments.Files()},
		{audit.Schema, audit.Files()},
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

// FreshModuleURL migrates a blank database with only the registry prerequisites
// and the specified module. Use it to test migrations independently of clones.
func FreshModuleURL(t *testing.T, schema string, files fs.FS) string {
	t.Helper()
	u := URL(t)
	if err := migrateModules(t.Context(), u, []module{{schema, files}}); err != nil {
		t.Fatalf(fatalFormat, err)
	}
	return u
}

func migrateModules(ctx context.Context, u string, modules []module) error {
	if err := applyMigrations(ctx, u); err != nil {
		return fmt.Errorf("migrate registry: %w", err)
	}
	for _, m := range modules {
		err := applyMigrations(ctx, u, store.WithSchema(m.schema),
			store.WithSchemaBootstrap(m.schema), store.WithVersionTable(m.schema+".goose_db_version"),
			store.WithMigrations(m.files), store.WithoutRuntimeRole())
		if err != nil {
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
