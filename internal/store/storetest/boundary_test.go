package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func migratedBoundaryDatabase(t *testing.T) string {
	t.Helper()
	base := URL(t)
	registry, err := store.New(t.Context(), base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	t.Cleanup(registry.Close)
	if err := registry.Init(t.Context()); err != nil {
		t.Fatalf("apply registry migrations: %v", err)
	}
	filingStore, err := store.New(t.Context(), base,
		store.WithSchema(filing.Schema),
		store.WithRuntimeRole(filing.RuntimeRole),
		store.WithVersionTable(filing.VersionTable),
		store.WithMigrations(filing.Migrations()),
		store.WithFilingSchemaBootstrap(),
	)
	if err != nil {
		t.Fatalf("open Filing store: %v", err)
	}
	t.Cleanup(filingStore.Close)
	if err := filingStore.Init(t.Context()); err != nil {
		t.Fatalf("apply Filing migrations: %v", err)
	}
	return base
}

func TestAssertRuntimeRoleBoundaryOnMigratedDatabase(t *testing.T) {
	t.Parallel()
	base := migratedBoundaryDatabase(t)
	AssertRuntimeRoleBoundary(t, base)
}

type boundaryFailure struct{}

type boundaryFatal string

func (f *boundaryFailure) Helper() {}
func (f *boundaryFailure) Fatalf(format string, args ...any) {
	panic(boundaryFatal(fmt.Sprintf(format, args...)))
}
func (f *boundaryFailure) Context() context.Context { return context.Background() }
func (f *boundaryFailure) Cleanup(func())           {}

func expectBoundaryFailure(t *testing.T, label string, fn func()) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, ok := recovered.(boundaryFatal); ok {
				return
			}
			panic(recovered)
		}
		t.Fatalf("%s reported no failure", label)
	}()
	fn()
}

func TestBoundaryHelpersReportViolations(t *testing.T) {
	t.Parallel()
	base := migratedBoundaryDatabase(t)
	admin := connectBoundaryURL(t, base)
	fake := &boundaryFailure{}
	execSQL := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(t.Context(), sql); err != nil {
			t.Fatalf("exec boundary probe: %v", err)
		}
	}

	expectBoundaryFailure(t, "roleURL", func() { roleURL(fake, "://bad", filingRole) })
	expectBoundaryFailure(t, "connectBoundaryURL", func() { connectBoundaryURL(fake, "://bad") })
	expectBoundaryFailure(t, "boundaryQueryBool", func() {
		boundaryQueryBool(fake, admin, `SELECT definitely_unknown_column`)
	})
	expectBoundaryFailure(t, "assertRoleSession mismatch", func() {
		assertRoleSession(fake, admin, filingRole, filingSchema)
	})
	closed := connectBoundaryURL(t, base)
	if err := closed.Close(context.Background()); err != nil {
		t.Fatalf("close boundary connection: %v", err)
	}
	expectBoundaryFailure(t, "assertRoleSession query error", func() {
		assertRoleSession(fake, closed, filingRole, filingSchema)
	})
	for _, tc := range []struct {
		name, role, schema, otherRole string
	}{
		{"superuser", "postgres", filingSchema, filingRole},
		{"own schema and membership", "civiclevy_owner", filingSchema, filingRole},
		{"self membership", filingRole, filingSchema, filingRole},
		{"missing schema", filingRole, "boundary_missing_schema", registryRole},
	} {
		expectBoundaryFailure(t, "assertRoleBoundary "+tc.name, func() {
			assertRoleBoundary(fake, admin, tc.role, tc.schema, tc.otherRole)
		})
	}
	expectBoundaryFailure(t, "assertRoleReadsOwnTable", func() {
		assertRoleReadsOwnTable(fake, admin, "boundary_missing_table")
	})
	expectBoundaryFailure(t, "schemaRelations unknown schema", func() {
		schemaRelations(fake, admin, "boundary_missing_schema")
	})
	expectBoundaryFailure(t, "schemaRelations closed connection", func() {
		schemaRelations(fake, closed, registrySchema)
	})
	expectBoundaryFailure(t, "assertNoAccessToSchema superuser", func() {
		assertNoAccessToSchema(fake, admin, admin, registrySchema)
	})
	expectBoundaryFailure(t, "assertNoForeignKeysAcrossSchemas closed connection", func() {
		assertNoForeignKeysAcrossSchemas(fake, closed)
	})
	execSQL(`
		CREATE TABLE registry.boundary_parent (id bigint PRIMARY KEY);
		CREATE TABLE filing.boundary_child (id bigint REFERENCES registry.boundary_parent(id));`)
	expectBoundaryFailure(t, "assertNoForeignKeysAcrossSchemas cross-schema", func() {
		assertNoForeignKeysAcrossSchemas(fake, admin)
	})
	execSQL(`
		CREATE SCHEMA boundary_public;
		GRANT USAGE ON SCHEMA boundary_public TO PUBLIC;`)
	expectBoundaryFailure(t, "assertPublicHasNoPrivileges", func() {
		assertPublicHasNoPrivileges(fake, admin, "boundary_public")
	})
	expectBoundaryFailure(t, "assertNoSecurityDefinerEscape closed connection", func() {
		assertNoSecurityDefinerEscape(fake, closed, filingRole)
	})
	execSQL(`
		CREATE FUNCTION public.boundary_security_definer() RETURNS int
		LANGUAGE sql SECURITY DEFINER AS 'SELECT 1';
		GRANT EXECUTE ON FUNCTION public.boundary_security_definer() TO civiclevy_filing_runtime;`)
	expectBoundaryFailure(t, "assertNoSecurityDefinerEscape offender", func() {
		assertNoSecurityDefinerEscape(fake, admin, filingRole)
	})
	execSQL(`CREATE TABLE public.boundary_operations_probe (id int)`)
	if offenders := refusedBoundaryOperations(fake, admin, []relation{{
		schema: "public", name: "boundary_operations_probe", kind: "r", column: "id",
	}}); len(offenders) == 0 {
		t.Fatal("refusedBoundaryOperations on superuser reported no offenders")
	}
	if got := errorText(nil); got != "succeeded" {
		t.Fatalf("errorText(nil) = %q, want succeeded", got)
	}
}
