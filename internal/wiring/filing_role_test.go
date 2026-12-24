package wiring

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	filingRole   = "civiclevy_filing_runtime"
	registryRole = "civiclevy_runtime"
)

func openModuleStores(t *testing.T) (string, *store.Store, *store.Store) {
	t.Helper()
	base := storetest.URL(t)
	ctx := t.Context()
	registry, err := store.New(ctx, base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	t.Cleanup(registry.Close)
	filingStore, err := OpenFilingStore(ctx, base)
	if err != nil {
		t.Fatalf("open Filing store: %v", err)
	}
	t.Cleanup(filingStore.Close)
	if err := registry.Init(ctx); err != nil {
		t.Fatalf("apply registry migrations: %v", err)
	}
	if err := filingStore.Init(ctx); err != nil {
		t.Fatalf("apply Filing migrations: %v", err)
	}
	return base, registry, filingStore
}

func roleURL(t *testing.T, base, role string) string {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse database URL: %v", err)
	}
	u.User = url.User(role)
	return u.String()
}

func connectURL(t *testing.T, raw string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), raw)
	if err != nil {
		t.Fatalf("connect to database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func queryBool(t *testing.T, conn *pgx.Conn, query string, args ...any) bool {
	t.Helper()
	var got bool
	if err := conn.QueryRow(t.Context(), query, args...).Scan(&got); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return got
}

func queryCount(t *testing.T, conn *pgx.Conn, query string, args ...any) int64 {
	t.Helper()
	var got int64
	if err := conn.QueryRow(t.Context(), query, args...).Scan(&got); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return got
}

func permissionDenied(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

func TestFilingRoleCannotReadRegistryTables(t *testing.T) {
	t.Parallel()
	base, registryStore, filingStore := openModuleStores(t)

	// Positive controls first: both stores run as their own least-privileged
	// role, not as the bootstrap superuser, and can read their own schema.
	filingConn := connectURL(t, roleURL(t, base, filingRole))
	assertSession(t, filingConn, filingRole, filingSchema)
	assertRoleBoundary(t, filingConn, filingRole, registrySchema, registryRole)
	if err := filingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO marker (note) VALUES ('filing-positive-control')"); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM marker").Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("marker rows = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatalf("Filing role own schema work: %v", err)
	}

	registryConn := connectURL(t, roleURL(t, base, registryRole))
	assertSession(t, registryConn, registryRole, registrySchema)
	assertRoleBoundary(t, registryConn, registryRole, filingSchema, filingRole)
	var registryRows int64
	if err := registryStore.QueryRow(t.Context(), "SELECT count(*) FROM taxpayer").Scan(&registryRows); err != nil {
		t.Fatalf("registry role reads own table: %v", err)
	}

	// Filing role against every registry relation, then the reverse.
	admin := connectURL(t, base)
	assertNoAccessToSchema(t, admin, filingConn, registrySchema)
	assertNoAccessToSchema(t, admin, registryConn, filingSchema)
	assertNoForeignKeysAcrossSchemas(t, admin)
	assertPublicHasNoPrivileges(t, admin, "registry")
	assertPublicHasNoPrivileges(t, admin, "filing")
	assertPublicHasNoPrivileges(t, admin, "core")
	assertNoSecurityDefinerEscape(t, admin, filingRole)
	assertNoSecurityDefinerEscape(t, admin, registryRole)
}

const (
	filingSchema   = "filing"
	registrySchema = "registry"
)

func assertSession(t *testing.T, conn *pgx.Conn, role, schema string) {
	t.Helper()
	var currentUser, currentSchema, path string
	if err := conn.QueryRow(t.Context(),
		`SELECT current_user, current_schema(), current_setting('search_path')`,
	).Scan(&currentUser, &currentSchema, &path); err != nil {
		t.Fatalf("%s session: %v", role, err)
	}
	if currentUser != role || currentSchema != schema || path != schema+", core" {
		t.Fatalf("%s session = %s/%s/%s, want %s/%s/%s",
			role, currentUser, currentSchema, path, role, schema, schema+", core")
	}
}

func assertRoleBoundary(t *testing.T, conn *pgx.Conn, role, otherSchema, otherRole string) {
	t.Helper()
	if queryBool(t, conn, `SELECT rolsuper FROM pg_roles WHERE rolname = $1`, role) {
		t.Fatalf("%s is superuser", role)
	}
	if queryBool(t, conn, `SELECT has_schema_privilege($1, $2, 'USAGE')`, role, otherSchema) {
		t.Fatalf("%s has USAGE on %s", role, otherSchema)
	}
	if queryBool(t, conn, `SELECT pg_has_role($1, $2, 'MEMBER')`, role, otherRole) {
		t.Fatalf("%s is a member of %s", role, otherRole)
	}
	if queryBool(t, conn, `SELECT pg_has_role($1, 'civiclevy_owner', 'MEMBER')`, role) {
		t.Fatalf("%s is a member of civiclevy_owner", role)
	}
	var owner string
	if err := conn.QueryRow(t.Context(),
		`SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = $1`, otherSchema,
	).Scan(&owner); err != nil {
		t.Fatalf("read %s owner: %v", otherSchema, err)
	}
	if owner == role {
		t.Fatalf("%s owns schema %s", role, otherSchema)
	}
}

type relation struct {
	schema   string
	name     string
	kind     string
	column   string
	sequence bool
}

func schemaRelations(t *testing.T, conn *pgx.Conn, schema string) []relation {
	t.Helper()
	rows, err := conn.Query(t.Context(), `
		SELECT n.nspname, c.relname, c.relkind::text,
		       coalesce((
		           SELECT a.attname FROM pg_attribute a
		           WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		           ORDER BY a.attnum LIMIT 1
		       ), 'last_value')
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind IN ('r','p','f','v','m','S')
		ORDER BY c.relkind, c.relname`, schema)
	if err != nil {
		t.Fatalf("list %s relations: %v", schema, err)
	}
	defer rows.Close()
	var out []relation
	for rows.Next() {
		var rel relation
		if err := rows.Scan(&rel.schema, &rel.name, &rel.kind, &rel.column); err != nil {
			t.Fatalf("scan relation: %v", err)
		}
		rel.sequence = rel.kind == "S"
		out = append(out, rel)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate relations: %v", err)
	}
	if len(out) == 0 {
		t.Fatalf("%s has no relations to inspect", schema)
	}
	return out
}

func assertNoAccessToSchema(t *testing.T, admin, target *pgx.Conn, schema string) {
	t.Helper()
	role := currentUser(t, target)
	relations := schemaRelations(t, admin, schema)
	var offenders []string
	privileges := []string{"SELECT", "INSERT", "UPDATE", "DELETE"}
	for _, rel := range relations {
		qualified := pgx.Identifier{rel.schema, rel.name}.Sanitize()
		for _, privilege := range privileges {
			if queryBool(t, admin,
				`SELECT has_table_privilege($1, $2, $3)`, role, qualified, privilege) {
				offenders = append(offenders, qualified+" has "+privilege)
			}
		}
	}
	offenders = append(offenders, refusedOperations(t, target, relations)...)
	if len(offenders) > 0 {
		t.Fatalf("%s role reached %s relations:\n%s",
			role, schema, strings.Join(offenders, "\n"))
	}
}

func currentUser(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var user string
	if err := conn.QueryRow(t.Context(), "SELECT current_user").Scan(&user); err != nil {
		t.Fatalf("current_user: %v", err)
	}
	return user
}

func refusedOperations(t *testing.T, conn *pgx.Conn, relations []relation) []string {
	t.Helper()
	ctx := t.Context()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin refusal transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var offenders []string
	for _, rel := range relations {
		qualified := pgx.Identifier{rel.schema, rel.name}.Sanitize()
		column := pgx.Identifier{rel.column}.Sanitize()
		statements := []struct {
			op  string
			sql string
		}{
			{"SELECT", "SELECT 1 FROM " + qualified + " LIMIT 1"},
			{"INSERT", "INSERT INTO " + qualified + " DEFAULT VALUES"},
			{"UPDATE", "UPDATE " + qualified + " SET " + column + " = " + column},
			{"DELETE", "DELETE FROM " + qualified},
		}
		for _, tc := range statements {
			if _, err := tx.Exec(ctx, "SAVEPOINT attempt"); err != nil {
				t.Fatalf("savepoint: %v", err)
			}
			_, execErr := tx.Exec(ctx, tc.sql)
			if execErr == nil || !permissionDenied(execErr) {
				offenders = append(offenders, qualified+" "+tc.op+": "+errorText(execErr))
			}
			if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT attempt"); err != nil {
				t.Fatalf("rollback savepoint: %v", err)
			}
		}
	}
	return offenders
}

func errorText(err error) string {
	if err == nil {
		return "succeeded"
	}
	return err.Error()
}

func assertNoForeignKeysAcrossSchemas(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	var rows []string
	rowsList, err := conn.Query(t.Context(), `
		SELECT sn.nspname || '.' || sc.relname || ' -> ' || dn.nspname || '.' || dc.relname
		FROM pg_constraint con
		JOIN pg_class sc ON sc.oid = con.conrelid
		JOIN pg_namespace sn ON sn.oid = sc.relnamespace
		JOIN pg_class dc ON dc.oid = con.confrelid
		JOIN pg_namespace dn ON dn.oid = dc.relnamespace
		WHERE con.contype = 'f' AND sn.nspname <> dn.nspname
		ORDER BY 1`)
	if err != nil {
		t.Fatalf("list cross-schema foreign keys: %v", err)
	}
	defer rowsList.Close()
	for rowsList.Next() {
		var row string
		if err := rowsList.Scan(&row); err != nil {
			t.Fatalf("scan foreign key: %v", err)
		}
		rows = append(rows, row)
	}
	if err := rowsList.Err(); err != nil {
		t.Fatalf("iterate foreign keys: %v", err)
	}
	if len(rows) > 0 {
		t.Fatalf("foreign keys cross module schemas: %v", rows)
	}
}

func assertPublicHasNoPrivileges(t *testing.T, conn *pgx.Conn, schema string) {
	t.Helper()
	checks := []struct {
		name  string
		query string
		args  []any
	}{
		{
			name: "schema",
			query: `SELECT EXISTS (
				SELECT 1 FROM pg_namespace n, aclexplode(coalesce(n.nspacl, acldefault('n', n.nspowner))) acl
				WHERE n.nspname = $1 AND acl.grantee = 0)`,
			args: []any{schema},
		},
		{
			name: "relations",
			query: `SELECT COUNT(*) > 0
				FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = $1 AND c.relkind IN ('r','p','f','v','m','S')
				  AND EXISTS (SELECT 1 FROM aclexplode(coalesce(c.relacl,
				      acldefault(CASE WHEN c.relkind = 'S' THEN 's'::"char" ELSE 'r'::"char" END, c.relowner))) acl
				      WHERE acl.grantee = 0)`,
			args: []any{schema},
		},
		{
			name: "routines",
			query: `SELECT COUNT(*) > 0
				FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
				WHERE n.nspname = $1
				  AND EXISTS (SELECT 1 FROM aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) acl
				      WHERE acl.grantee = 0)`,
			args: []any{schema},
		},
		{
			name: "types",
			query: `SELECT COUNT(*) > 0
				FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
				WHERE n.nspname = $1 AND t.typtype IN ('d','e','r','m') AND t.typrelid = 0
				  AND EXISTS (SELECT 1 FROM aclexplode(coalesce(t.typacl, acldefault('T', t.typowner))) acl
				      WHERE acl.grantee = 0)`,
			args: []any{schema},
		},
	}
	for _, check := range checks {
		if queryBool(t, conn, check.query, check.args...) {
			t.Fatalf("PUBLIC has privileges on %s %s", schema, check.name)
		}
	}
}

func assertNoSecurityDefinerEscape(t *testing.T, conn *pgx.Conn, role string) {
	t.Helper()
	var offenders []string
	rows, err := conn.Query(t.Context(), `
		SELECT n.nspname || '.' || p.proname
		FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname NOT LIKE 'pg_%' AND n.nspname <> 'information_schema'
		  AND p.prosecdef
		  AND pg_get_userbyid(p.proowner) <> $1
		  AND has_function_privilege($1, p.oid, 'EXECUTE')
		ORDER BY 1`, role)
	if err != nil {
		t.Fatalf("list security definer functions: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan security definer function: %v", err)
		}
		offenders = append(offenders, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate security definer functions: %v", err)
	}
	if len(offenders) > 0 {
		t.Fatalf("%s can execute security definer functions owned by another role: %v", role, offenders)
	}
}

func TestFilingRoleAttributesSearchPathAndOwnership(t *testing.T) {
	t.Parallel()
	base, _, _ := openModuleStores(t)
	conn := connectURL(t, base)
	assertFilingRoleAttributes(t, conn)
	assertFilingRoleMembership(t, conn)
	assertSession(t, connectURL(t, roleURL(t, base, filingRole)), filingRole, filingSchema)
	assertFilingOwnership(t, conn)
	assertFilingVersionBoundary(t, conn)
}

func assertFilingRoleAttributes(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	var super, createDB, createRole, inherit, login bool
	if err := conn.QueryRow(t.Context(), `
		SELECT rolsuper, rolcreatedb, rolcreaterole, rolinherit, rolcanlogin
		FROM pg_roles WHERE rolname = $1`, filingRole,
	).Scan(&super, &createDB, &createRole, &inherit, &login); err != nil {
		t.Fatalf("read Filing role: %v", err)
	}
	if super || createDB || createRole || inherit || !login {
		t.Fatalf("Filing role attributes = super=%v createdb=%v createrole=%v inherit=%v login=%v",
			super, createDB, createRole, inherit, login)
	}
}

func assertFilingRoleMembership(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	if !queryBool(t, conn, `SELECT pg_has_role('civiclevy_owner', $1, 'MEMBER')`, filingRole) {
		t.Fatal("owner cannot switch to Filing runtime role")
	}
	if queryBool(t, conn, `SELECT pg_has_role($1, 'civiclevy_owner', 'MEMBER')`, filingRole) {
		t.Fatal("Filing runtime role is a member of owner")
	}
	if queryBool(t, conn, `SELECT pg_has_role($1, $2, 'MEMBER')`, filingRole, registryRole) {
		t.Fatal("Filing runtime role is a member of registry runtime")
	}
	if queryBool(t, conn, `SELECT pg_has_role($1, $2, 'MEMBER')`, registryRole, filingRole) {
		t.Fatal("registry runtime role is a member of Filing runtime")
	}
}

func assertFilingOwnership(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	var owner string
	if err := conn.QueryRow(t.Context(),
		`SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = $1`, filingSchema,
	).Scan(&owner); err != nil {
		t.Fatalf("read filing schema owner: %v", err)
	}
	if owner != store.OwnerRole {
		t.Fatalf("filing schema owner = %s, want %s", owner, store.OwnerRole)
	}
	if got := queryCount(t, conn, `
		SELECT count(*)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind IN ('r','p','f','v','m','S','i','I')
		  AND pg_get_userbyid(c.relowner) <> $2`, filingSchema, store.OwnerRole); got != 0 {
		t.Fatalf("Filing relations not owned by owner: %d", got)
	}
	wantTables := []string{
		"derivation_authority", "derivation_comparison",
		"event_dead_letter", "event_delivery", "event_delivery_attempt",
		"goose_db_version", "inbox_event", "marker", "obligation",
		"obligation_history", "outbox", "registration_view", "registration_view_fact",
		"return_draft", "tax_return",
	}
	var tables []string
	rows, err := conn.Query(t.Context(),
		`SELECT tablename FROM pg_tables WHERE schemaname = $1 ORDER BY tablename`, filingSchema)
	if err != nil {
		t.Fatalf("list Filing tables: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan Filing table: %v", err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate Filing tables: %v", err)
	}
	if !slices.Equal(tables, wantTables) {
		t.Fatalf("Filing tables = %v, want %v", tables, wantTables)
	}
	if got := queryCount(t, conn, `
		SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r','p','f','v','m','S')`); got != 0 {
		t.Fatalf("objects left in public: %d", got)
	}
}

func assertFilingVersionBoundary(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	if !queryBool(t, conn, `SELECT has_table_privilege($1, 'filing.goose_db_version', 'SELECT')`, filingRole) {
		t.Fatal("Filing runtime cannot read its migration version table")
	}
	for _, privilege := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
		if queryBool(t, conn, `SELECT has_table_privilege($1, 'filing.goose_db_version', $2)`, filingRole, privilege) {
			t.Fatalf("Filing runtime has %s on its version table", privilege)
		}
	}
}

func TestParallelFreshMigrationsShareFilingRoleSafely(t *testing.T) {
	t.Parallel()
	urls := make([]string, 3)
	for i := range urls {
		urls[i] = storetest.URL(t)
	}
	errs := make([]error, len(urls))
	done := make(chan struct{}, len(urls))
	for i, raw := range urls {
		go func() {
			defer func() { done <- struct{}{} }()
			errs[i] = openAndMigrate(t.Context(), raw)
		}()
	}
	for range urls {
		<-done
	}
	if !slices.Equal(errs, make([]error, len(urls))) {
		for i, err := range errs {
			if err != nil {
				t.Fatalf("parallel migration %d: %v", i, err)
			}
		}
	}
}

func openAndMigrate(ctx context.Context, raw string) error {
	registry, err := store.New(ctx, raw)
	if err != nil {
		return err
	}
	defer registry.Close()
	filingStore, err := OpenFilingStore(ctx, raw)
	if err != nil {
		return err
	}
	defer filingStore.Close()
	if err := registry.Init(ctx); err != nil {
		return err
	}
	return filingStore.Init(ctx)
}
