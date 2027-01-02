package storetest

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func isHex8(s string) bool {
	if len(s) != 8 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

func splitName(t *testing.T, name string) (suffix, testPart string) {
	t.Helper()
	if !strings.HasPrefix(name, "civiclevy_test_") {
		t.Fatalf("DatabaseName = %q, want civiclevy_test_ prefix", name)
	}
	rest := strings.TrimPrefix(name, "civiclevy_test_")
	parts := strings.SplitN(rest, "_", 2)
	if len(parts) != 2 {
		t.Fatalf("DatabaseName = %q, want unique suffix and test-name part", name)
	}
	if !isHex8(parts[0]) {
		t.Fatalf("DatabaseName suffix %q is not 8 hex chars", parts[0])
	}
	return parts[0], parts[1]
}

func TestDatabaseNameSanitizes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain", in: "TestFoo", want: "testfoo"},
		{name: "slash path", in: "TestFoo/Bar", want: "testfoo_bar"},
		{name: "spaces and case", in: "Test Foo/Baz Q", want: "test_foo_baz_q"},
		{name: "punctuation", in: "A.B-C", want: "a_b_c"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, got := splitName(t, DatabaseName(tt.in))
			if got != tt.want {
				t.Fatalf("DatabaseName(%q) test part = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestDatabaseNameUniquePerCall(t *testing.T) {
	t.Parallel()
	first := DatabaseName("TestFoo")
	second := DatabaseName("TestFoo")
	if first == second {
		t.Fatalf("DatabaseName called twice returned the same name %q", first)
	}
	suffix1, part1 := splitName(t, first)
	suffix2, part2 := splitName(t, second)
	if suffix1 == suffix2 {
		t.Fatalf("DatabaseName suffixes equal: %q", suffix1)
	}
	if part1 != "testfoo" || part2 != "testfoo" {
		t.Fatalf("DatabaseName test parts = %q, %q, want testfoo", part1, part2)
	}
}

func TestDatabaseNameTruncatesLongName(t *testing.T) {
	t.Parallel()
	long := "Test" + strings.Repeat("VeryLongName", 10)
	name := DatabaseName(long)
	if len(name) > 63 {
		t.Fatalf("DatabaseName length = %d, want <= 63: %q", len(name), name)
	}
	if len(name) != 63 {
		t.Fatalf("DatabaseName length = %d, want 63 for a long test name", len(name))
	}
	suffix, part := splitName(t, name)
	if !isHex8(suffix) {
		t.Fatalf("DatabaseName suffix %q was truncated", suffix)
	}
	if part != sanitizeName(long)[:len(part)] {
		t.Fatalf("DatabaseName test part %q is not a prefix of the sanitized test name", part)
	}
	if part == sanitizeName(long) {
		t.Fatal("DatabaseName did not truncate the long test-name part")
	}
}

func TestDatabaseURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		base    string
		db      string
		want    string
		wantErr bool
	}{
		{
			name: "socket base",
			base: "postgres:///postgres?host=/var/run/postgresql",
			db:   "civiclevy_test_x",
			want: "postgres:///civiclevy_test_x?host=/var/run/postgresql",
		},
		{
			name: "host base",
			base: "postgres://postgres@localhost:5432/postgres?sslmode=disable",
			db:   "db_2",
			want: "postgres://postgres@localhost:5432/db_2?sslmode=disable",
		},
		{name: "malformed base", base: "://not-a-url", db: "x", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := DatabaseURL(tt.base, tt.db)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("DatabaseURL(%q) = %q, want error", tt.base, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("DatabaseURL(%q) error = %v", tt.base, err)
			}
			if got != tt.want {
				t.Fatalf("DatabaseURL(%q, %q) = %q, want %q", tt.base, tt.db, got, tt.want)
			}
		})
	}
}

func TestRandomSuffixIsHex(t *testing.T) {
	t.Parallel()
	s := randomSuffix()
	if len(s) != 8 {
		t.Fatalf("randomSuffix length = %d, want 8", len(s))
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			t.Fatalf("randomSuffix %q contains non-hex rune %q", s, r)
		}
	}
}

func TestNewProvisionsMigratedStore(t *testing.T) {
	t.Parallel()
	s := New(t)

	if err := s.Ready(t.Context()); err != nil {
		t.Fatalf("Ready after New = %v, want nil", err)
	}
}

func TestNewAdminProvisionsMigratedStore(t *testing.T) {
	t.Parallel()
	s := NewAdmin(t)

	if err := s.Ready(t.Context()); err != nil {
		t.Fatalf("Ready after NewAdmin = %v, want nil", err)
	}
}

func TestNewRegistryAdminProvisionsRegistryStore(t *testing.T) {
	t.Parallel()
	s := NewRegistryAdmin(t)

	if err := s.Ready(t.Context()); err != nil {
		t.Fatalf("Ready after NewRegistryAdmin = %v, want nil", err)
	}
	var present bool
	if err := s.QueryRow(t.Context(),
		"SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'filing')").Scan(&present); err != nil {
		t.Fatalf("look up Filing schema: %v", err)
	}
	if present {
		t.Fatal("registry admin clone includes Filing schema")
	}
}

func TestRegistryClonesExcludeOtherModulesAndKeepWritesIsolated(t *testing.T) {
	t.Parallel()
	// Exercise both templates on the same server in the same process.
	assertModulesReady(t, MigratedURL(t))
	a, b := NewRegistry(t), NewRegistry(t, store.WithoutRuntimeRole())
	for _, s := range []*store.Store{a, b} {
		if err := s.Ready(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, m := range allModules.modules() {
			var present bool
			if err := s.QueryRow(t.Context(), "SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = $1)", m.schema).Scan(&present); err != nil {
				t.Fatal(err)
			}
			if present {
				t.Errorf("registry clone includes unused schema %s", m.schema)
			}
		}
	}
	if _, err := a.RecordWrite(t.Context(), "only in the first clone"); err != nil {
		t.Fatal(err)
	}
	if n, err := b.CountRows(t.Context()); err != nil || n != 0 {
		t.Fatalf("second clone has %d rows, error %v", n, err)
	}
}

func TestURLBuildsFreshDatabase(t *testing.T) {
	t.Parallel()
	u := URL(t)

	if !strings.Contains(u, "civiclevy_test_") {
		t.Fatalf("URL = %q, want civiclevy_test_ database", u)
	}
}

func TestModuleScopedURLsContainOnlyTheirSchema(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		open   func(*testing.T) string
		schema string
	}{
		{name: "filing", open: FilingURL, schema: filing.Schema},
		{name: "accounting", open: AccountingURL, schema: accounting.Schema},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u := tc.open(t)
			assertScopedSchemas(t, u, tc.schema)
		})
	}
}

func assertScopedSchemas(t *testing.T, u, included string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), u)
	if err != nil {
		t.Fatalf("connect scoped clone: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for _, m := range allModules.modules() {
		var present bool
		if err := conn.QueryRow(t.Context(),
			"SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)", m.schema,
		).Scan(&present); err != nil {
			t.Fatalf("look up schema %s: %v", m.schema, err)
		}
		if present != (m.schema == included) {
			t.Errorf("schema %s present = %v, want %v", m.schema, present, m.schema == included)
		}
	}
}

func TestMigratedURLStartsWithAllModulesReady(t *testing.T) {
	t.Parallel()
	assertModulesReady(t, MigratedURL(t))
}

func assertModulesReady(t *testing.T, u string) {
	t.Helper()
	for name, open := range map[string]func(context.Context, string, ...store.Option) (*store.Store, error){
		"registry":    store.New,
		"filing":      wiring.OpenFilingStore,
		"accounting":  wiring.OpenAccountingStore,
		"enforcement": wiring.OpenEnforcementStore,
		"payments":    wiring.OpenPaymentsStore,
	} {
		s, err := open(t.Context(), u)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		t.Cleanup(s.Close)
		if err := s.Ready(t.Context()); err != nil {
			t.Errorf("%s before Init: %v", name, err)
		}
	}
}

func TestProvisionMigratedUnreachableBase(t *testing.T) {
	t.Parallel()
	u, err := allModules.provisionMigrated(t, "postgres://nobody@127.0.0.1:1/nope?sslmode=disable")
	if err == nil || u != "" {
		t.Fatalf("unreachable template server returned URL %q, error %v", u, err)
	}
}

func TestProvisionMalformedBase(t *testing.T) {
	t.Parallel()
	if _, err := provision(t, "://not-a-url", ""); err == nil {
		t.Fatal("provision with malformed base = nil, want error")
	}
}

func TestProvisionUnreachableBase(t *testing.T) {
	t.Parallel()
	if _, err := provision(t, "postgres://nobody@127.0.0.1:1/nope?sslmode=disable", ""); err == nil {
		t.Fatal("provision against a closed port = nil, want error")
	}
}

func TestAdminPoolRejectsMalformedBase(t *testing.T) {
	t.Parallel()
	if _, err := adminPool(t.Context(), "://not-a-url"); err == nil {
		t.Fatal("adminPool with malformed base = nil, want error")
	}
}

func TestAdminPoolReusesPoolPerBase(t *testing.T) {
	t.Parallel()
	base := baseURL(t)
	first, err := adminPool(t.Context(), base)
	if err != nil {
		t.Fatalf("adminPool first: %v", err)
	}
	second, err := adminPool(t.Context(), base)
	if err != nil {
		t.Fatalf("adminPool second: %v", err)
	}
	if got := first.Config().MaxConns; got > adminSlots/2 {
		t.Fatalf("one package reserves up to %d admin sessions for %d shared slots", got, adminSlots)
	}
	if first != second {
		t.Fatal("adminPool returned a different pool for the same base")
	}
}

func TestCreateDatabaseUnreachable(t *testing.T) {
	t.Parallel()
	base := "postgres://nobody@127.0.0.1:1/nope?sslmode=disable"
	if err := createDatabase(t.Context(), base, "civiclevy_test_x", ""); err == nil {
		t.Fatal("createDatabase against a closed port = nil, want error")
	}
}

func TestCreateMigratedDatabaseUnreachable(t *testing.T) {
	t.Parallel()
	base := "postgres://nobody@127.0.0.1:1/nope?sslmode=disable"
	if err := CreateMigratedDatabase(t.Context(), base, "civiclevy_test_x", 0); err == nil {
		t.Fatal("CreateMigratedDatabase against a closed port = nil, want error")
	}
}

func TestCreateMigratedDatabaseClonesTemplate(t *testing.T) {
	t.Parallel()
	base := baseURL(t)
	name := DatabaseName("TestCreateMigratedDatabaseClonesTemplate")
	if err := CreateMigratedDatabase(t.Context(), base, name, 0); err != nil {
		t.Fatalf("CreateMigratedDatabase: %v", err)
	}
	t.Cleanup(func() {
		if err := dropDatabase(context.Background(), base, name); err != nil {
			t.Errorf("drop migrated test database: %v", err)
		}
	})
	u, err := DatabaseURL(base, name)
	if err != nil {
		t.Fatalf("DatabaseURL: %v", err)
	}
	conn, err := pgx.Connect(t.Context(), u)
	if err != nil {
		t.Fatalf("connect to cloned database: %v", err)
	}
	var tables int
	if err := conn.QueryRow(t.Context(),
		`SELECT count(*) FROM pg_tables WHERE schemaname = 'registry'`,
	).Scan(&tables); err != nil {
		_ = conn.Close(context.Background())
		t.Fatalf("count cloned tables: %v", err)
	}
	var version int64
	if err := conn.QueryRow(t.Context(),
		`SELECT max(version_id) FROM registry.goose_db_version WHERE is_applied`,
	).Scan(&version); err != nil {
		_ = conn.Close(context.Background())
		t.Fatalf("read cloned schema version: %v", err)
	}
	if err := conn.Close(context.Background()); err != nil {
		t.Fatalf("close cloned connection: %v", err)
	}
	if tables == 0 || version == 0 {
		t.Fatalf("clone tables=%d version=%d, want migrated schema", tables, version)
	}
}

func TestClonedTemplateKeepsRegistryRoleGrants(t *testing.T) {
	t.Parallel()
	s := New(t)
	ctx := t.Context()
	var currentUser, currentSchema string
	if err := s.QueryRow(ctx, `SELECT current_user, current_schema()`).Scan(&currentUser, &currentSchema); err != nil {
		t.Fatalf("session identity: %v", err)
	}
	if currentUser != store.RuntimeRole || currentSchema != "registry" {
		t.Fatalf("session = %s/%s, want %s/registry", currentUser, currentSchema, store.RuntimeRole)
	}
	checks := []struct {
		name  string
		query string
		args  []any
		want  bool
	}{
		{name: "registry usage", query: `SELECT has_schema_privilege(current_user, 'registry', 'USAGE')`, want: true},
		{name: "core usage", query: `SELECT has_schema_privilege(current_user, 'core', 'USAGE')`, want: true},
		{name: "public usage denied", query: `SELECT has_schema_privilege(current_user, 'public', 'USAGE')`, want: false},
		{name: "taxpayer select", query: `SELECT has_table_privilege(current_user, 'registry.taxpayer', 'SELECT')`, want: true},
		{name: "taxpayer insert", query: `SELECT has_table_privilege(current_user, 'registry.taxpayer', 'INSERT')`, want: true},
		{name: "audit record update denied", query: `SELECT has_table_privilege(current_user, 'core.audit_record', 'UPDATE')`, want: false},
		{
			name: "default privileges copied",
			query: `SELECT EXISTS (
				SELECT 1 FROM pg_default_acl d JOIN pg_roles r ON r.oid = d.defaclrole
				WHERE r.rolname = $1)`,
			args: []any{store.OwnerRole},
			want: true,
		},
	}
	for _, check := range checks {
		var got bool
		if err := s.QueryRow(ctx, check.query, check.args...).Scan(&got); err != nil {
			t.Fatalf("%s: %v", check.name, err)
		}
		if got != check.want {
			t.Fatalf("%s = %v, want %v", check.name, got, check.want)
		}
	}
}

func TestTemplateOmitsPerformanceOnlyIndexes(t *testing.T) {
	t.Parallel()
	s := New(t)
	var count int
	if err := s.QueryRow(t.Context(), `
		SELECT count(*)
		  FROM pg_index i
		  JOIN pg_class c ON c.oid = i.indexrelid
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE NOT i.indisunique
		   AND NOT EXISTS (SELECT 1 FROM pg_constraint con WHERE con.conindid = i.indexrelid)
		   AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')`).Scan(&count); err != nil {
		t.Fatalf("count non-unique indexes: %v", err)
	}
	if count != 0 {
		t.Fatalf("template non-unique index count = %d, want 0", count)
	}
}

func TestPrivateModuleTemplateBuildsFromRegistry(t *testing.T) {
	t.Parallel()
	base := baseURL(t)
	name := "civiclevy_test_" + randomSuffix() + "_modbuild"
	staging := name + "_staging"
	dropOnCleanup(t, base, name, staging)
	if err := filingOnly.ensureTemplate(t.Context(), base, name); err != nil {
		t.Fatalf("ensure module template: %v", err)
	}
	assertTemplatePublished(t, base, staging, name)
	u, err := provision(t, base, name)
	if err != nil {
		t.Fatalf("clone module template: %v", err)
	}
	conn := connectBoundaryURL(t, u)
	var filing, accounting bool
	if err := conn.QueryRow(t.Context(),
		`SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'filing'),
		        EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'accounting')`,
	).Scan(&filing, &accounting); err != nil {
		t.Fatalf("look up module schemas: %v", err)
	}
	if !filing || accounting {
		t.Fatalf("module clone filing=%v accounting=%v, want filing only", filing, accounting)
	}
}

func TestTrimTemplateRejectsBadConnections(t *testing.T) {
	t.Parallel()
	if err := trimTemplate(t.Context(), "://not-a-url"); err == nil {
		t.Fatal("trimTemplate with malformed URL = nil, want error")
	}
	if err := trimTemplate(t.Context(), "postgres://nobody@127.0.0.1:1/nope?sslmode=disable"); err == nil {
		t.Fatal("trimTemplate against a closed port = nil, want error")
	}
}

func TestDropDatabaseUnreachable(t *testing.T) {
	t.Parallel()
	base := "postgres://nobody@127.0.0.1:1/nope?sslmode=disable"
	if err := dropDatabase(t.Context(), base, "civiclevy_test_x"); err == nil {
		t.Fatal("dropDatabase against a closed port = nil, want error")
	}
}

func TestTemplateNameIsDigestAddressed(t *testing.T) {
	t.Parallel()
	name, err := TemplateName()
	if err != nil {
		t.Fatalf("TemplateName: %v", err)
	}
	digest, err := store.MigrationsDigest()
	if err != nil {
		t.Fatalf("MigrationsDigest: %v", err)
	}
	if !strings.HasPrefix(name, templatePrefix) || len(name+"_staging") > 63 {
		t.Fatalf("invalid PostgreSQL template name %q", name)
	}
	checkName := func(registry string, modules []module, wantSame bool) {
		t.Helper()
		got, err := templateName(registry, modules)
		if err != nil || (got == name) != wantSame {
			t.Fatalf("template name = %q, %v, want same as %q: %t", got, err, name, wantSame)
		}
	}
	checkName(digest, allModules.modules(), true)
	checkName(digest, registryOnly.modules(), false)
	checkName("changed", allModules.modules(), false)
	for i := range allModules.modules() {
		modules := allModules.modules()
		modules[i].files = fstest.MapFS{"99999_new.sql": {Data: []byte("-- +goose Up\nSELECT 1;")}}
		checkName(digest, modules, false)
	}
}

func TestBrokenModuleMigrationNamesSchemaAndFile(t *testing.T) {
	t.Parallel()
	const file = "00001_broken.sql"
	files := fstest.MapFS{file: {Data: []byte("-- +goose Up\nSELECT missing_function();")}}
	err := migrateModules(t.Context(), URL(t), []module{{schema: "probe", files: files}})
	if err == nil || !strings.Contains(err.Error(), "probe") || !strings.Contains(err.Error(), file) {
		t.Fatalf("migrateModules = %v, want schema and failing migration file", err)
	}
}

func TestTemplateNameReportsUnreadableModule(t *testing.T) {
	t.Parallel()
	modules := []module{{schema: "unreadable", files: fstest.MapFS{".": {}}}}
	if _, err := templateName("registry", modules); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("templateName = %v, want error naming the module", err)
	}
}

func TestNewClonesMigratedTemplate(t *testing.T) {
	t.Parallel()
	s := New(t)
	tmpl, err := TemplateName()
	if err != nil {
		t.Fatalf("TemplateName: %v", err)
	}

	u, err := DatabaseURL(baseURL(t), tmpl)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), u)
	if err == nil {
		_ = conn.Close(context.Background())
		t.Fatalf("sealed template %s accepted a connection", tmpl)
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55000" {
		t.Fatalf("connect to sealed template: %v, want connections disallowed", err)
	}
	if _, err := s.RecordWrite(t.Context(), "clone is writable"); err != nil {
		t.Fatalf("RecordWrite on cloned database: %v", err)
	}
}

func TestClonesAreIsolated(t *testing.T) {
	t.Parallel()
	a, b := New(t), New(t)
	if _, err := a.RecordWrite(t.Context(), "only in a"); err != nil {
		t.Fatalf("RecordWrite: %v", err)
	}
	n, err := b.CountRows(t.Context())
	if err != nil {
		t.Fatalf("CountRows: %v", err)
	}
	if n != 0 {
		t.Fatalf("CountRows in second clone = %d, want 0", n)
	}
}

func dropOnCleanup(t *testing.T, base string, names ...string) {
	t.Helper()
	t.Cleanup(func() {
		for _, name := range names {
			if err := dropDatabase(context.Background(), base, name); err != nil {
				t.Errorf("drop %s: %v", name, err)
			}
		}
	})
}

// TestEnsureTemplateRebuildsFromStaleStaging covers a build interrupted after
// creating its staging database: the next build drops the leftover, migrates
// afresh, publishes the template sealed, and a repeat call is a no-op.
func TestEnsureTemplateRebuildsFromStaleStaging(t *testing.T) {
	t.Parallel()
	base := baseURL(t)
	// A short private name keeps name+"_staging" inside the 63-byte limit.
	name := "civiclevy_test_" + randomSuffix() + "_tmplbuild"
	staging := name + "_staging"
	dropOnCleanup(t, base, name, staging)
	if err := createDatabase(t.Context(), base, staging, ""); err != nil {
		t.Fatalf("create stale staging database: %v", err)
	}

	if err := registryOnly.ensureTemplate(t.Context(), base, name); err != nil {
		t.Fatalf("ensureTemplate: %v", err)
	}
	if err := registryOnly.ensureTemplate(t.Context(), base, name); err != nil {
		t.Fatalf("ensureTemplate on existing template: %v", err)
	}

	assertTemplatePublished(t, base, staging, name)
	assertCloneReady(t, base, name)
}

func assertTemplatePublished(t *testing.T, base, staging, name string) {
	t.Helper()
	admin, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = admin.Close(context.Background()) }()
	var stagingLeft, allowConn bool
	if err := admin.QueryRow(t.Context(),
		"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", staging,
	).Scan(&stagingLeft); err != nil {
		t.Fatalf("look up staging: %v", err)
	}
	if stagingLeft {
		t.Fatal("staging database still exists after publish")
	}
	if err := admin.QueryRow(t.Context(),
		"SELECT datallowconn FROM pg_database WHERE datname = $1", name,
	).Scan(&allowConn); err != nil {
		t.Fatalf("look up template: %v", err)
	}
	if allowConn {
		t.Fatal("published template accepts connections, want it sealed")
	}
}

func assertCloneReady(t *testing.T, base, template string) {
	t.Helper()
	u, err := provision(t, base, template)
	if err != nil {
		t.Fatalf("clone template: %v", err)
	}
	s, err := store.New(t.Context(), u)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	defer s.Close()
	if err := s.Ready(t.Context()); err != nil {
		t.Fatalf("registry clone readiness: %v", err)
	}
}

// TestEnsureTemplateConcurrentBuildersAgree races several sessions, as
// separate test binaries would, to build one missing template: one builds it
// and the rest wait and reuse it.
func TestEnsureTemplateConcurrentBuildersAgree(t *testing.T) {
	t.Parallel()
	base := baseURL(t)
	name := "civiclevy_test_" + randomSuffix() + "_tmplrace"
	dropOnCleanup(t, base, name, name+"_staging")

	const builders = 4
	var clones [builders]string
	var errs [builders]error
	var wg sync.WaitGroup
	for i := range builders {
		wg.Go(func() {
			if err := registryOnly.ensureTemplate(t.Context(), base, name); err != nil {
				errs[i] = err
				return
			}
			clones[i], errs[i] = provision(t, base, name)
		})
	}
	wg.Wait()
	var first string
	for i, u := range clones {
		if errs[i] != nil {
			t.Fatalf("concurrent build and clone: %v", errs[i])
		}
		s, err := store.New(t.Context(), u)
		if err != nil {
			t.Fatalf("open registry clone: %v", err)
		}
		if err := s.Ready(t.Context()); err != nil {
			s.Close()
			t.Fatalf("registry clone readiness: %v", err)
		}
		s.Close()
		// File copies preserve the transaction ID that recorded the final
		// migration. Replaying the migrations would give a different ID.
		conn := connectBoundaryURL(t, u)
		var xid string
		if err := conn.QueryRow(t.Context(),
			"SELECT xmin::text FROM registry.goose_db_version ORDER BY version_id DESC LIMIT 1",
		).Scan(&xid); err != nil {
			t.Fatal(err)
		}
		if first != "" && first != xid {
			t.Fatalf("clones came from different migration transactions %s and %s", first, xid)
		}
		first = xid
	}
}

func TestEnsureTemplateUnreachable(t *testing.T) {
	t.Parallel()
	base := "postgres://nobody@127.0.0.1:1/nope?sslmode=disable"
	if err := allModules.ensureTemplate(t.Context(), base, "civiclevy_test_template_x"); err == nil {
		t.Fatal("ensureTemplate against a closed port = nil, want error")
	}
}

func TestMigratedTemplateDoesNotCacheFailure(t *testing.T) {
	t.Parallel()
	base := "postgres://nobody@127.0.0.1:1/nope?sslmode=disable"
	for i := range 2 {
		if _, err := allModules.migratedTemplate(t.Context(), base); err == nil {
			t.Fatalf("migratedTemplate attempt %d against a closed port = nil, want error", i+1)
		}
	}
}

func TestMigrateUnreachable(t *testing.T) {
	t.Parallel()
	if err := allModules.migrate(t.Context(), "://not-a-url", "x", false); err == nil {
		t.Fatal("migrate with malformed base = nil, want error")
	}
	if err := allModules.migrate(t.Context(), "postgres://nobody@127.0.0.1:1/nope?sslmode=disable", "x", false); err == nil {
		t.Fatal("migrate against a closed port = nil, want error")
	}
}

func TestExecAllStopsAtFirstFailure(t *testing.T) {
	t.Parallel()
	conn, err := pgx.Connect(t.Context(), baseURL(t))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()

	err = execAll(t.Context(), conn, "SELECT 1", "SELECT storetest_no_such_function()", "SELECT 2")
	if err == nil || !strings.Contains(err.Error(), "storetest_no_such_function") {
		t.Fatalf("execAll = %v, want error naming the failing statement", err)
	}
	if err := execAll(t.Context(), conn, "SELECT 1", "SELECT 2"); err != nil {
		t.Fatalf("execAll on valid statements = %v, want nil", err)
	}
}

// adminSlotWait bounds only the advisory lock wait in the queued-slot tests.
const adminSlotWait = 300 * time.Millisecond

// withOccupiedAdminSlots holds every creation slot from another session and
// runs operation with an isolated administrative pool. The operation must fail
// with an admin slot lock timeout, not a connection or statement timeout.
func withOccupiedAdminSlots(t *testing.T, base string, operation func(string) error) {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	params := u.Query()
	params.Set("application_name", "admin_slots_"+randomSuffix())
	u.RawQuery = params.Encode()
	isolatedBase := u.String()

	holder, err := pgx.Connect(t.Context(), isolatedBase)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = holder.Close(context.Background()) }()
	for slot := range int32(adminSlots) {
		if _, err := holder.Exec(t.Context(), "SELECT pg_advisory_lock($1, $2)", adminSlotLockClass, slot); err != nil {
			t.Fatalf("hold slot %d: %v", slot, err)
		}
	}

	err = operation(isolatedBase)
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "55P03" || !strings.Contains(err.Error(), "admin slot") {
		t.Fatalf("with every slot held got %v, want an admin slot lock timeout", err)
	}
}

// TestCreateDatabaseQueuesForSlotThenBoundsStatement holds every creation slot
// from another session: a creation must wait rather than run, and once a slot
// frees it creates the database within its statement bound.
func TestCreateDatabaseQueuesForSlotThenBoundsStatement(t *testing.T) {
	t.Parallel()
	base := baseURL(t)
	name := DatabaseName(t.Name())
	dropOnCleanup(t, base, name)
	withOccupiedAdminSlots(t, base, func(isolatedBase string) error {
		return CreateDatabase(t.Context(), isolatedBase, name, "", 10*time.Second, WithAdminSlotWait(adminSlotWait))
	})
	if err := CreateDatabase(t.Context(), base, name, "", 10*time.Second); err != nil {
		t.Fatalf("CreateDatabase after slots free = %v, want nil", err)
	}
}

// TestDropDatabaseQueuesForAdminSlot proves a drop queues on the same
// server-wide administrative slot as a creation: while another session holds
// every slot the database remains, and once the slots are released the drop
// completes.
func TestDropDatabaseQueuesForAdminSlot(t *testing.T) {
	t.Parallel()
	base := baseURL(t)
	name := DatabaseName(t.Name())
	if err := CreateDatabase(t.Context(), base, name, "", 10*time.Second); err != nil {
		t.Fatalf("create database to drop: %v", err)
	}
	dropOnCleanup(t, base, name)

	withOccupiedAdminSlots(t, base, func(isolatedBase string) error {
		return DropDatabase(t.Context(), isolatedBase, name, true, 10*time.Second, WithAdminSlotWait(adminSlotWait))
	})
	if exists, err := databaseExists(t.Context(), base, name); err != nil || !exists {
		t.Fatalf("database after queued drop: exists=%v err=%v", exists, err)
	}

	if err := DropDatabase(t.Context(), base, name, true, 10*time.Second); err != nil {
		t.Fatalf("DropDatabase after slots free = %v", err)
	}
	if exists, err := databaseExists(t.Context(), base, name); err != nil || exists {
		t.Fatalf("database after drop: exists=%v err=%v", exists, err)
	}
}

// TestLockAdminSlotWithWaitCommitsSessionLock covers the bounded transaction's
// success path without depending on another slot holder's timing: the session
// already owns the slot, so the advisory lock re-enters immediately, and the
// commit keeps the session lock. The closed-connection case covers setup
// failure before the transaction starts.
func TestLockAdminSlotWithWaitCommitsSessionLock(t *testing.T) {
	t.Parallel()
	conn, err := pgx.Connect(t.Context(), baseURL(t))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	slot := randomSlot()
	if _, err := conn.Exec(t.Context(),
		"SELECT pg_advisory_lock($1, $2)", adminSlotLockClass, slot); err != nil {
		t.Fatalf("hold slot %d: %v", slot, err)
	}
	if err := lockAdminSlotWithWait(t.Context(), conn, slot, adminSlotWait); err != nil {
		t.Fatalf("lockAdminSlotWithWait = %v, want nil", err)
	}
	if err := conn.Close(t.Context()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := lockAdminSlotWithWait(t.Context(), conn, slot, adminSlotWait); err == nil {
		t.Fatal("lockAdminSlotWithWait on closed connection = nil, want error")
	}
}

func databaseExists(ctx context.Context, base, name string) (bool, error) {
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var exists bool
	err = conn.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists)
	return exists, err
}

func TestRandomSlotInRange(t *testing.T) {
	t.Parallel()
	for range 64 {
		if s := randomSlot(); s < 0 || s >= adminSlots {
			t.Fatalf("randomSlot = %d, want 0..%d", s, adminSlots-1)
		}
	}
}

func TestEnableAccountingSimulationKeepsRuntimeRole(t *testing.T) {
	t.Parallel()
	st, err := wiring.OpenAccountingStore(t.Context(), MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := EnableAccountingSimulation(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = st.QueryRow(t.Context(), `SELECT current_user='civiclevy_accounting_runtime'
		AND has_table_privilege('accounting.journal','INSERT')
		AND has_table_privilege('accounting.handoff_acknowledgement','INSERT')
		AND NOT has_table_privilege('accounting.journal','UPDATE')`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("simulation role and grants = %t, %v", ok, err)
	}
}

func TestRaceOnRowQueuesBothWriters(t *testing.T) {
	t.Parallel()
	st := NewRegistryAdmin(t)
	if _, err := st.Exec(t.Context(), `CREATE TABLE public.race_probe (id text PRIMARY KEY, result text);
		INSERT INTO public.race_probe VALUES ('probe', '')`); err != nil {
		t.Fatal(err)
	}
	appendResult := func(value string) func() {
		return func() {
			if _, err := st.Exec(t.Context(), `UPDATE public.race_probe SET result=result || $1 WHERE id='probe'`, value); err != nil {
				t.Error(err)
			}
		}
	}
	RaceOnRow(t, st, `SELECT id FROM public.race_probe WHERE id=$1 FOR UPDATE`, "probe",
		appendResult("first"), appendResult("second"))
	var result string
	if err := st.QueryRow(t.Context(), `SELECT result FROM public.race_probe`).Scan(&result); err != nil || result != "firstsecond" {
		t.Fatalf("queued writers = %q, err = %v", result, err)
	}
}

func TestRaceOnRowDoesNotStartCommandsWithoutLock(t *testing.T) {
	t.Parallel()
	st := NewRegistry(t)
	unexpected := func() { t.Error("command started without its predecessor waiting") }
	err := raceOnRow(t.Context(), st, `SELECT reference FROM taxpayer WHERE reference=$1 FOR UPDATE`,
		"missing", unexpected, unexpected)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing row: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = raceOnRow(ctx, st, `SELECT $1::text`, "cancel", cancel, unexpected)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait: %v", err)
	}
}

func TestMigrationsThroughKeepsOnlyTheOlderFiles(t *testing.T) {
	t.Parallel()
	all := fstest.MapFS{
		"00001_a.sql": &fstest.MapFile{Data: []byte("one")},
		"00002_b.sql": &fstest.MapFile{Data: []byte("two")},
		"00010_c.sql": &fstest.MapFile{Data: []byte("ten")},
	}
	older := MigrationsThrough(t, all, 2)
	entries, err := fs.ReadDir(older, ".")
	if err != nil || len(entries) != 2 || entries[0].Name() != "00001_a.sql" || entries[1].Name() != "00002_b.sql" {
		t.Fatalf("entries = %v, %v", entries, err)
	}
	if data, err := fs.ReadFile(older, "00002_b.sql"); err != nil || string(data) != "two" {
		t.Fatalf("contents = %q, %v", data, err)
	}
	if entries, err := fs.ReadDir(MigrationsThrough(t, all, 0), "."); err != nil || len(entries) != 0 {
		t.Fatalf("version 0 kept %v, %v", entries, err)
	}
}
