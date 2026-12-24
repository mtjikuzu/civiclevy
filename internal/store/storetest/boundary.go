package storetest

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	filingSchema      = "filing"
	registrySchema    = "registry"
	coreSchema        = "core"
	filingRole        = "civiclevy_filing_runtime"
	registryRole      = "civiclevy_runtime"
	boundaryOwnerRole = "civiclevy_owner"
)

// boundaryReporter is the testing surface the probe helpers use, allowing a
// test to exercise each failure path without failing the parent test.
type boundaryReporter interface {
	Helper()
	Fatalf(format string, args ...any)
	Context() context.Context
	Cleanup(func())
}

// AssertRuntimeRoleBoundary proves the migrated database keeps the registry
// and Filing schemas apart under their runtime roles. It is the one probe
// shared by the package-level role test and the production-build boundary
// test, so both run the same positive controls, catalogue enumeration and
// refusal checks.
func AssertRuntimeRoleBoundary(t *testing.T, baseURL string) {
	t.Helper()
	admin := connectBoundaryURL(t, baseURL)
	filingConn := connectBoundaryURL(t, roleURL(t, baseURL, filingRole))
	registryConn := connectBoundaryURL(t, roleURL(t, baseURL, registryRole))

	assertRoleSession(t, filingConn, filingRole, filingSchema)
	assertRoleBoundary(t, filingConn, filingRole, registrySchema, registryRole)
	assertRoleReadsOwnTable(t, filingConn, "filing.marker")

	assertRoleSession(t, registryConn, registryRole, registrySchema)
	assertRoleBoundary(t, registryConn, registryRole, filingSchema, filingRole)
	assertRoleReadsOwnTable(t, registryConn, "registry.taxpayer")

	assertNoAccessToSchema(t, admin, filingConn, registrySchema)
	assertNoAccessToSchema(t, admin, registryConn, filingSchema)
	assertNoForeignKeysAcrossSchemas(t, admin)
	assertPublicHasNoPrivileges(t, admin, registrySchema)
	assertPublicHasNoPrivileges(t, admin, filingSchema)
	assertPublicHasNoPrivileges(t, admin, coreSchema)
	assertNoSecurityDefinerEscape(t, admin, filingRole)
	assertNoSecurityDefinerEscape(t, admin, registryRole)
}

func roleURL(t boundaryReporter, base, role string) string {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse database URL: %v", err)
	}
	u.User = url.User(role)
	return u.String()
}

func connectBoundaryURL(t boundaryReporter, raw string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), raw)
	if err != nil {
		t.Fatalf("connect to database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func boundaryQueryBool(t boundaryReporter, conn *pgx.Conn, query string, args ...any) bool {
	t.Helper()
	var got bool
	if err := conn.QueryRow(t.Context(), query, args...).Scan(&got); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return got
}

func boundaryPermissionDenied(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

func assertRoleSession(t boundaryReporter, conn *pgx.Conn, role, schema string) {
	t.Helper()
	var currentUser, currentSchema, path string
	if err := conn.QueryRow(t.Context(),
		`SELECT current_user, current_schema(), current_setting('search_path')`,
	).Scan(&currentUser, &currentSchema, &path); err != nil {
		t.Fatalf("%s session: %v", role, err)
	}
	if currentUser != role || currentSchema != schema || (path != schema && path != schema+", core") {
		t.Fatalf("%s session = %s/%s/%s, want %s/%s/%s or %s",
			role, currentUser, currentSchema, path, role, schema, schema, schema+", core")
	}
}

func assertRoleBoundary(t boundaryReporter, conn *pgx.Conn, role, otherSchema, otherRole string) {
	t.Helper()
	if boundaryQueryBool(t, conn, `SELECT rolsuper FROM pg_roles WHERE rolname = $1`, role) {
		t.Fatalf("%s is superuser", role)
	}
	if boundaryQueryBool(t, conn, `SELECT has_schema_privilege($1, $2, 'USAGE')`, role, otherSchema) {
		t.Fatalf("%s has USAGE on %s", role, otherSchema)
	}
	if boundaryQueryBool(t, conn, `SELECT pg_has_role($1, $2, 'MEMBER')`, role, otherRole) {
		t.Fatalf("%s is a member of %s", role, otherRole)
	}
	if boundaryQueryBool(t, conn, `SELECT pg_has_role($1, $2, 'MEMBER')`, role, boundaryOwnerRole) {
		t.Fatalf("%s is a member of %s", role, boundaryOwnerRole)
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

func assertRoleReadsOwnTable(t boundaryReporter, conn *pgx.Conn, qualified string) {
	t.Helper()
	var count int64
	if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM "+qualified).Scan(&count); err != nil {
		t.Fatalf("read own table %s: %v", qualified, err)
	}
}

type relation struct {
	schema string
	name   string
	kind   string
	column string
}

func schemaRelations(t boundaryReporter, conn *pgx.Conn, schema string) []relation {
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

func assertNoAccessToSchema(t boundaryReporter, admin, target *pgx.Conn, schema string) {
	t.Helper()
	role := boundaryCurrentUser(t, target)
	relations := schemaRelations(t, admin, schema)
	var offenders []string
	for _, rel := range relations {
		qualified := pgx.Identifier{rel.schema, rel.name}.Sanitize()
		for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "DELETE"} {
			if boundaryQueryBool(t, admin,
				`SELECT has_table_privilege($1, $2, $3)`, role, qualified, privilege) {
				offenders = append(offenders, qualified+" has "+privilege)
			}
		}
	}
	offenders = append(offenders, refusedBoundaryOperations(t, target, relations)...)
	if len(offenders) > 0 {
		t.Fatalf("%s role reached %s relations:\n%s",
			role, schema, strings.Join(offenders, "\n"))
	}
}

func boundaryCurrentUser(t boundaryReporter, conn *pgx.Conn) string {
	t.Helper()
	var user string
	if err := conn.QueryRow(t.Context(), "SELECT current_user").Scan(&user); err != nil {
		t.Fatalf("current_user: %v", err)
	}
	return user
}

func refusedBoundaryOperations(t boundaryReporter, conn *pgx.Conn, relations []relation) []string {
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
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, "SAVEPOINT attempt"); err != nil {
				t.Fatalf("savepoint: %v", err)
			}
			_, execErr := tx.Exec(ctx, statement.sql)
			if execErr == nil || !boundaryPermissionDenied(execErr) {
				offenders = append(offenders, qualified+" "+statement.op+": "+errorText(execErr))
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

func assertNoForeignKeysAcrossSchemas(t boundaryReporter, conn *pgx.Conn) {
	t.Helper()
	rows, err := conn.Query(t.Context(), `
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
	defer rows.Close()
	var cross []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan foreign key: %v", err)
		}
		cross = append(cross, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate foreign keys: %v", err)
	}
	if len(cross) > 0 {
		t.Fatalf("foreign keys cross module schemas: %v", cross)
	}
}

func assertPublicHasNoPrivileges(t boundaryReporter, conn *pgx.Conn, schema string) {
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
		if boundaryQueryBool(t, conn, check.query, check.args...) {
			t.Fatalf("PUBLIC has privileges on %s %s", schema, check.name)
		}
	}
}

func assertNoSecurityDefinerEscape(t boundaryReporter, conn *pgx.Conn, role string) {
	t.Helper()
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
	var offenders []string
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
