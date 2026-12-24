package store_test

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// appendOnlyTables are the registry tables whose update and delete triggers
// reject every mutation today. The runtime role must read and insert them but
// never update, delete or truncate them.
var appendOnlyTables = []string{
	"annual_segmentation",
	"application_receipt",
	"application_risk_score",
	"company_entry_attempt",
	"customs_hold_receipt",
	"customs_party_change",
	"customs_party_receipt",
	"duplicate_application_link",
	"emergency_grant",
	"entity_metadata_snapshot",
	"entry_risk_alert",
	"owner_notice_history",
	"ownership_version",
	"pass_revocation",
	"pass_revocation_request",
	"profile_change_set",
	"profile_effective_change",
	"profile_effective_interval",
	"profile_field_change",
	"registration_balance_snapshot",
	"risk_assessment",
	"segmentation_decision",
	"submission_evidence_catalogue",
	"taxpayer_activity",
	"taxpayer_status_decision",
	"type_registration_decision",
	"type_review_decision",
	"vat_decision",
	"verification_review",
}

// coreAppendOnlyTables are the shared tables whose update, delete and
// truncate rights were removed in the core schema.
var coreAppendOnlyTables = []string{
	"audit_link",
	"audit_record",
	"history_record",
	"mutation_audit",
	"pack_archive",
}

// deleteOnlyRestricted are updateable while a decision is pending but never
// deletable through the runtime role.
var deleteOnlyRestricted = []string{
	"application_evidence",
	"business_succession",
	"legal_referral",
}

func roleURL(t *testing.T, base, role string) string {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse database url: %v", err)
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

func connectRole(t *testing.T, base, role string) *pgx.Conn {
	t.Helper()
	return connectURL(t, roleURL(t, base, role))
}

func requirePermissionDenied(t *testing.T, err error, what string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s = nil, want permission denied", what)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("%s = %v, want SQLSTATE 42501", what, err)
	}
}

func boolQuery(t *testing.T, st *store.Store, query string, args ...any) bool {
	t.Helper()
	var value bool
	if err := st.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func countQuery(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var value int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func TestRuntimeRoleDoesServiceWorkAndCannotEscapeItsBoundary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := integrationURL(t)
	st := newTestStore(t, base)
	if err := st.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	assertRuntimeSessionIdentity(t, st)
	assertRuntimeURLWrite(t, base)
	assertRuntimeServiceWork(t, st)
	assertRuntimeWorkerPool(t, st)
	assertRuntimeDDLDenied(t, st)
	assertRuntimePublicBoundary(t, base, st)
	assertRuntimeMutationBoundaries(t, st)
}

func assertRuntimeSessionIdentity(t *testing.T, st *store.Store) {
	t.Helper()
	var currentUser, currentSchema, searchPath string
	if err := st.QueryRow(t.Context(),
		`SELECT current_user, current_schema(), current_setting('search_path')`,
	).Scan(&currentUser, &currentSchema, &searchPath); err != nil {
		t.Fatalf("session identity: %v", err)
	}
	want := store.RuntimeRole + "/registry/registry, core"
	got := currentUser + "/" + currentSchema + "/" + searchPath
	if got != want {
		t.Fatalf("session = %s, want %s", got, want)
	}
}

func assertRuntimeURLWrite(t *testing.T, base string) {
	t.Helper()
	ctx := t.Context()
	// A URL that already authenticates as the runtime role works too.
	runtimeURL := roleURL(t, base, store.RuntimeRole)
	runtimeStore, err := store.New(ctx, runtimeURL)
	if err != nil {
		t.Fatalf("New with runtime role URL: %v", err)
	}
	t.Cleanup(runtimeStore.Close)
	if err := runtimeStore.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO technical_write_probe (note) VALUES ('runtime-url')`)
		return err
	}); err != nil {
		t.Fatalf("runtime role URL write: %v", err)
	}
}

func assertRuntimeServiceWork(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	// Normal transactional work, including namespace/table/sequence use, works
	// through the runtime role.
	id, err := st.RecordWrite(ctx, "runtime-role")
	if err != nil || id == 0 {
		t.Fatalf("RecordWrite = %d, %v; want committed row", id, err)
	}
	if n, err := st.CountRows(ctx); err != nil || n != 2 {
		t.Fatalf("CountRows = %d, %v; want 2", n, err)
	}
	if err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE tin_sequence SET next_serial = next_serial + 1 WHERE id = 1`)
		return err
	}); err != nil {
		t.Fatalf("runtime update mutable table: %v", err)
	}
	// Inserting an audit row runs the deferred chain trigger, which inserts
	// into audit_link and updates audit_head as the runtime role.
	if err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO audit_record
			(actor, office, request_id, action, target, outcome, reason, recorded_at)
			VALUES ('runtime', 'A', 'req-runtime', 'protected_read', 'profile', 'succeeded', 'test', now())`)
		return err
	}); err != nil {
		t.Fatalf("runtime audit chain write: %v", err)
	}
	if got := countQuery(t, st, `SELECT count(*) FROM audit_link`); got != 1 {
		t.Fatalf("audit_link rows = %d, want 1", got)
	}
	if got := countQuery(t, st, `SELECT position FROM audit_head`); got != 1 {
		t.Fatalf("audit_head position = %d, want 1", got)
	}
}

func assertRuntimeWorkerPool(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	workers, err := st.WorkerPool(ctx, 1)
	if err != nil {
		t.Fatalf("WorkerPool: %v", err)
	}
	defer workers.Close()
	var currentUser string
	if err := workers.QueryRow(ctx, `SELECT current_user`).Scan(&currentUser); err != nil {
		t.Fatalf("worker current_user: %v", err)
	}
	if currentUser != store.RuntimeRole {
		t.Fatalf("worker current_user = %s, want %s", currentUser, store.RuntimeRole)
	}
}

func assertRuntimeDDLDenied(t *testing.T, st *store.Store) {
	t.Helper()
	// No DDL through the runtime role, in either schema.
	for _, stmt := range []string{
		"CREATE TABLE registry.runtime_denied (id integer)",
		"CREATE TABLE public.runtime_denied (id integer)",
		"ALTER TABLE technical_write_probe ADD COLUMN runtime_denied integer",
		"DROP TABLE technical_write_probe",
		"CREATE SCHEMA runtime_denied",
		"ALTER TABLE technical_write_probe OWNER TO civiclevy_runtime",
	} {
		_, err := st.Exec(t.Context(), stmt)
		requirePermissionDenied(t, err, stmt)
	}
}

func assertRuntimePublicBoundary(t *testing.T, base string, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	// The runtime role has neither usage on public nor any grant on its
	// objects; a scratch public table created by the bootstrap role stays
	// invisible to it.
	if boolQuery(t, st, `SELECT has_schema_privilege(current_user, 'public', 'USAGE')`) {
		t.Fatal("runtime role has USAGE on public")
	}
	if _, err := st.Exec(ctx, "CREATE TABLE public.scratch_public (id integer)"); err == nil {
		t.Fatal("runtime role created a public table")
	}
	admin := connectURL(t, base)
	if _, err := admin.Exec(ctx, "CREATE TABLE public.scratch_public (id integer)"); err != nil {
		t.Fatalf("bootstrap role create public table: %v", err)
	}
	var publicCount int
	err := st.QueryRow(ctx, "SELECT count(*) FROM public.scratch_public").Scan(&publicCount)
	if err == nil {
		t.Fatal("runtime role read a public table")
	}
	requirePermissionDenied(t, err, "runtime SELECT public table")
}

func assertRuntimeMutationBoundaries(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	// Appends are still allowed where the service needs them, while every
	// unconditionally append-only table refuses update, delete and truncate.
	_, err := st.Exec(ctx, `UPDATE audit_record SET reason = 'changed'`)
	requirePermissionDenied(t, err, "UPDATE audit_record")
	_, err = st.Exec(ctx, `DELETE FROM audit_record`)
	requirePermissionDenied(t, err, "DELETE FROM audit_record")
	_, err = st.Exec(ctx, `TRUNCATE audit_checkpoint`)
	requirePermissionDenied(t, err, "TRUNCATE audit_checkpoint")
	_, err = st.Exec(ctx, `INSERT INTO audit_head(position, digest) VALUES (99, decode(repeat('00', 32), 'hex'))`)
	requirePermissionDenied(t, err, "INSERT audit_head")
	assertAppendOnlyPrivileges(t, st)
	assertDeleteOnlyPrivileges(t, st)
	assertLockedTablePrivileges(t, st)
	if !boolQuery(t, st, `SELECT has_table_privilege($1, 'core.audit_head', 'UPDATE')`,
		store.RuntimeRole) {
		t.Error("runtime role lost UPDATE on audit_head")
	}
}

func assertTablePrivilege(t *testing.T, st *store.Store, table, privilege string, want bool) {
	t.Helper()
	got := boolQuery(t, st, `SELECT has_table_privilege($1, $2, $3)`,
		store.RuntimeRole, table, privilege)
	if got == want {
		return
	}
	if want {
		t.Errorf("%s lost %s privilege", table, privilege)
	} else {
		t.Errorf("%s still has %s privilege", table, privilege)
	}
}

func assertAppendOnlyPrivileges(t *testing.T, st *store.Store) {
	t.Helper()
	for _, table := range appendOnlyTables {
		assertAppendOnlyTablePrivilege(t, st, "registry."+table)
	}
	for _, table := range coreAppendOnlyTables {
		assertAppendOnlyTablePrivilege(t, st, "core."+table)
	}
}

func assertAppendOnlyTablePrivilege(t *testing.T, st *store.Store, qualified string) {
	t.Helper()
	for _, privilege := range []string{"SELECT", "INSERT"} {
		assertTablePrivilege(t, st, qualified, privilege, true)
	}
	for _, privilege := range []string{"UPDATE", "DELETE", "TRUNCATE"} {
		assertTablePrivilege(t, st, qualified, privilege, false)
	}
}

func assertDeleteOnlyPrivileges(t *testing.T, st *store.Store) {
	t.Helper()
	for _, table := range deleteOnlyRestricted {
		qualified := "registry." + table
		assertTablePrivilege(t, st, qualified, "DELETE", false)
		assertTablePrivilege(t, st, qualified, "UPDATE", true)
	}
}

func assertLockedTablePrivileges(t *testing.T, st *store.Store) {
	t.Helper()
	for _, qualified := range []string{"core.audit_checkpoint", "registry.goose_db_version"} {
		for _, privilege := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
			assertTablePrivilege(t, st, qualified, privilege, false)
		}
		assertTablePrivilege(t, st, qualified, "SELECT", true)
	}
}

func TestRegistryRolesOwnershipSearchPathAndNoPublicRights(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := integrationURL(t)
	st := newTestStore(t, base)
	if err := st.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	assertRoleSessions(t, base)
	assertRoleAttributes(t, st)
	assertRegistryOwnership(t, st)
	assertOwnerDDLAndPublicBoundary(t, base, st)
	assertPublicHasNoPrivileges(t, st)
}

func assertRoleSessions(t *testing.T, base string) {
	t.Helper()
	// Runtime and owner sessions start in the registry schema via their role
	// setting, and the service pool also switches explicitly.
	assertDirectSession(t, connectRole(t, base, store.RuntimeRole), store.RuntimeRole)
	assertDirectSession(t, connectRole(t, base, store.OwnerRole), store.OwnerRole)
}

func assertDirectSession(t *testing.T, conn *pgx.Conn, wantRole string) {
	t.Helper()
	var role, schema, path string
	if err := conn.QueryRow(t.Context(),
		`SELECT current_user, current_schema(), current_setting('search_path')`,
	).Scan(&role, &schema, &path); err != nil {
		t.Fatalf("%s direct session: %v", wantRole, err)
	}
	if role != wantRole || schema != "registry" || path != "registry, core" {
		t.Fatalf("%s direct session = %s/%s/%s, want %s/registry/registry, core",
			wantRole, role, schema, path, wantRole)
	}
}

func assertRoleAttributes(t *testing.T, st *store.Store) {
	t.Helper()
	// Role attributes and membership do not grant either role superuser or
	// ownership escalation, and runtime is never a member of owner.
	for _, role := range []string{store.OwnerRole, store.RuntimeRole} {
		var super, createDB, createRole, inherit, login bool
		if err := st.QueryRow(t.Context(), `SELECT rolsuper, rolcreatedb, rolcreaterole, rolinherit, rolcanlogin
			FROM pg_roles WHERE rolname = $1`, role).Scan(
			&super, &createDB, &createRole, &inherit, &login,
		); err != nil {
			t.Fatalf("read role %s: %v", role, err)
		}
		if super || createDB || createRole || inherit || !login {
			t.Fatalf("role %s attributes = super=%v createdb=%v createrole=%v inherit=%v login=%v",
				role, super, createDB, createRole, inherit, login)
		}
	}
	if boolQuery(t, st, `SELECT pg_has_role($1, $2, 'MEMBER')`, store.RuntimeRole, store.OwnerRole) {
		t.Fatal("runtime role is a member of owner role")
	}
	if !boolQuery(t, st, `SELECT pg_has_role($1, $2, 'MEMBER')`, store.OwnerRole, store.RuntimeRole) {
		t.Fatal("owner role cannot switch to runtime role")
	}
}

func assertRegistryOwnership(t *testing.T, st *store.Store) {
	t.Helper()
	// Every registry object belongs to owner, public holds none, and no object
	// in public belongs to or is reachable by either role.
	checks := []struct {
		query string
		args  []any
		want  int64
		name  string
	}{
		{`SELECT count(*)
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'registry' AND c.relkind IN ('r','p','f','v','m','S','i','I')
			  AND pg_get_userbyid(c.relowner) <> $1`, []any{store.OwnerRole}, 0, "registry relations not owned by owner"},
		{`SELECT count(*)
			FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
			WHERE n.nspname = 'registry' AND pg_get_userbyid(p.proowner) <> $1`, []any{store.OwnerRole}, 0, "registry routines not owned by owner"},
		{`SELECT count(*)
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'core' AND c.relkind IN ('r','p','f','v','m','S','i','I')
			  AND pg_get_userbyid(c.relowner) <> $1`, []any{store.OwnerRole}, 0, "core relations not owned by owner"},
		{`SELECT count(*)
			FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
			WHERE n.nspname = 'core' AND pg_get_userbyid(p.proowner) <> $1`, []any{store.OwnerRole}, 0, "core routines not owned by owner"},
		{`SELECT count(*)
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'public'`, nil, 0, "objects left in public"},
		{`SELECT count(*) FROM pg_tables
			WHERE schemaname = 'registry' AND tablename IN ('domain_events_outbox','outbound_request','goose_db_version','technical_write_probe')`, nil, 4, "registry infrastructure tables present"},
		{`SELECT count(*) FROM pg_tables
			WHERE schemaname = 'core' AND tablename IN (
			  'audit_checkpoint','audit_head','audit_link','audit_record','history_record',
			  'idempotency_record','job_item_failure','job_run','mutation_audit','pack_archive')`,
			nil, 10, "core shared tables present"},
	}
	for _, check := range checks {
		if got := countQuery(t, st, check.query, check.args...); got != check.want {
			t.Fatalf("%s = %d, want %d", check.name, got, check.want)
		}
	}
}

func assertOwnerDDLAndPublicBoundary(t *testing.T, base string, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	owner := connectRole(t, base, store.OwnerRole)
	runtime := connectRole(t, base, store.RuntimeRole)
	// Owner can run DDL in registry but cannot touch public either.
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatalf("owner begin: %v", err)
	}
	if _, err := tx.Exec(ctx, "CREATE TABLE registry.owner_probe (id integer)"); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("owner DDL in registry: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("owner rollback: %v", err)
	}
	if boolQuery(t, st, `SELECT has_schema_privilege('civiclevy_owner', 'public', 'USAGE')`) {
		t.Fatal("owner role has USAGE on public")
	}
	requirePermissionDenied(t, createPublicTable(ctx, owner, "owner_denied"), "owner CREATE TABLE public")
	requirePermissionDenied(t, createPublicTable(ctx, runtime, "runtime_denied"), "runtime CREATE TABLE public")
}

func createPublicTable(ctx context.Context, conn *pgx.Conn, name string) error {
	_, err := conn.Exec(ctx, "CREATE TABLE public."+name+" (id integer)")
	return err
}

func assertPublicHasNoPrivileges(t *testing.T, st *store.Store) {
	t.Helper()
	// PUBLIC has no privilege on either schema or any of their objects.
	for _, schema := range []string{"registry", store.CoreSchema} {
		assertSchemaPublicHasNoPrivileges(t, st, schema)
	}
}

func assertSchemaPublicHasNoPrivileges(t *testing.T, st *store.Store, schema string) {
	t.Helper()
	checks := []struct {
		query string
		name  string
	}{
		{`SELECT EXISTS (
			SELECT 1 FROM pg_namespace n, aclexplode(coalesce(n.nspacl, acldefault('n', n.nspowner))) acl
			WHERE n.nspname = $1 AND acl.grantee = 0)`, "schema"},
		{`SELECT count(*) > 0
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND c.relkind IN ('r','p','f','v','m','S')
			  AND EXISTS (SELECT 1 FROM aclexplode(coalesce(c.relacl,
			      acldefault(CASE WHEN c.relkind = 'S' THEN 's'::"char" ELSE 'r'::"char" END, c.relowner))) acl
			      WHERE acl.grantee = 0)`, "relations"},
		{`SELECT count(*) > 0
			FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
			WHERE n.nspname = $1
			  AND EXISTS (SELECT 1 FROM aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) acl
			      WHERE acl.grantee = 0)`, "routines"},
		{`SELECT count(*) > 0
			FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
			WHERE n.nspname = $1 AND t.typtype IN ('d','e','r','m') AND t.typrelid = 0
			  AND EXISTS (SELECT 1 FROM aclexplode(coalesce(t.typacl, acldefault('T', t.typowner))) acl
			      WHERE acl.grantee = 0)`, "types"},
	}
	for _, check := range checks {
		if boolQuery(t, st, check.query, schema) {
			t.Fatalf("PUBLIC has privileges on %s %s", schema, check.name)
		}
	}
}

func TestRegistrySchemaMigrationUpgradeMatchesFresh(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	freshURL := integrationURL(t)
	fresh := newTestStore(t, freshURL)
	if err := fresh.Init(ctx); err != nil {
		t.Fatalf("fresh Init: %v", err)
	}
	wantVersion := expectedSchemaVersion(t)
	assertSchemaVersion(t, fresh, wantVersion)

	upgradeURL := integrationURL(t)
	previous, err := store.New(ctx, upgradeURL,
		store.WithMigrations(migrationsThrough(t, 198)), store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("New pre-slice schema: %v", err)
	}
	if err := previous.Init(ctx); err != nil {
		previous.Close()
		t.Fatalf("Init pre-slice schema: %v", err)
	}
	assertSchemaVersion(t, previous, 198)
	if !boolQuery(t, previous, `SELECT EXISTS (
		SELECT 1 FROM pg_tables WHERE schemaname = 'public' AND tablename = 'taxpayer')
		AND NOT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'registry')`) {
		previous.Close()
		t.Fatal("pre-slice database is not in the expected public-only state")
	}
	previous.Close()

	upgraded := newTestStore(t, upgradeURL)
	if err := upgraded.Init(ctx); err != nil {
		t.Fatalf("upgrade Init: %v", err)
	}
	assertSchemaVersion(t, upgraded, wantVersion)

	freshState := registrySchemaState(t, fresh)
	upgradedState := registrySchemaState(t, upgraded)
	assertSchemaStatesEqual(t, freshState, upgradedState)
	if !strings.Contains(strings.Join(upgradedState, "\n"), "relation|registry|taxpayer|r|") {
		t.Fatal("upgraded schema is missing registry.taxpayer")
	}
	if !strings.Contains(strings.Join(upgradedState, "\n"), "relation|core|audit_record|r|") {
		t.Fatal("upgraded schema is missing core.audit_record")
	}
}

func TestCoreSchemaMigrationUpgradeMatchesFresh(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	fresh := newTestStore(t, integrationURL(t))
	if err := fresh.Init(ctx); err != nil {
		t.Fatalf("fresh Init: %v", err)
	}
	assertSchemaVersion(t, fresh, expectedSchemaVersion(t))

	upgradeURL := integrationURL(t)
	previous, err := store.New(ctx, upgradeURL,
		store.WithMigrations(migrationsThrough(t, 199)), store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("New pre-core schema: %v", err)
	}
	if err := previous.Init(ctx); err != nil {
		previous.Close()
		t.Fatalf("Init pre-core schema: %v", err)
	}
	assertSchemaVersion(t, previous, 199)
	assertSchemaCondition(t, previous, `SELECT to_regclass('registry.audit_record') IS NOT NULL
		AND to_regclass('core.audit_record') IS NULL`, "pre-core database is not in the expected registry-only state")
	previous.Close()

	upgraded := newTestStore(t, upgradeURL)
	if err := upgraded.Init(ctx); err != nil {
		t.Fatalf("upgrade Init: %v", err)
	}
	assertSchemaVersion(t, upgraded, expectedSchemaVersion(t))

	freshState := registrySchemaState(t, fresh)
	upgradedState := registrySchemaState(t, upgraded)
	assertSchemaStatesEqual(t, freshState, upgradedState)
	if !strings.Contains(strings.Join(upgradedState, "\n"), "relation|core|audit_record|r|") {
		t.Fatal("upgraded schema is missing core.audit_record")
	}
	if strings.Contains(strings.Join(upgradedState, "\n"), "relation|registry|audit_record|r|") {
		t.Fatal("upgraded schema still has registry.audit_record")
	}
}

func assertSchemaStatesEqual(t *testing.T, freshState, upgradedState []string) {
	t.Helper()
	if !slices.Equal(freshState, upgradedState) {
		for i := range min(len(freshState), len(upgradedState)) {
			if freshState[i] != upgradedState[i] {
				t.Fatalf("fresh and upgraded schema differ at line %d:\nfresh:   %s\nupgrade: %s",
					i, freshState[i], upgradedState[i])
			}
		}
		t.Fatalf("fresh and upgraded schema sizes differ: fresh=%d upgrade=%d",
			len(freshState), len(upgradedState))
	}
}

func registrySchemaState(t *testing.T, st *store.Store) []string {
	t.Helper()
	queries := []string{
		`SELECT 'schema|' || n.nspname || '|' || pg_get_userbyid(n.nspowner) || '|' || coalesce(n.nspacl::text, '')
		 FROM pg_namespace n WHERE n.nspname IN ('public', 'registry', 'core') ORDER BY 1`,
		`SELECT 'relation|' || n.nspname || '|' || c.relname || '|' || c.relkind::text || '|' ||
		        pg_get_userbyid(c.relowner) || '|' || coalesce(c.relacl::text, '') || '|' ||
		        coalesce(c.reloptions::text, '')
		 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname IN ('public', 'registry', 'core') AND c.relkind IN ('r','p','f','v','m','S','i','I')
		 ORDER BY 1`,
		`SELECT 'column|' || n.nspname || '|' || c.relname || '|' || a.attnum || '|' || a.attname || '|' ||
		        tn.nspname || '.' || t.typname || '|' || a.attnotnull::text || '|' || a.attidentity::text || '|' ||
		        a.attgenerated::text || '|' || coalesce(pg_get_expr(ad.adbin, ad.adrelid), '')
		 FROM pg_attribute a
		 JOIN pg_class c ON c.oid = a.attrelid
		 JOIN pg_namespace n ON n.oid = c.relnamespace
		 JOIN pg_type t ON t.oid = a.atttypid
		 JOIN pg_namespace tn ON tn.oid = t.typnamespace
		 LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
		 WHERE n.nspname IN ('public', 'registry', 'core') AND c.relkind IN ('r','p','f','v','m')
		   AND a.attnum > 0 AND NOT a.attisdropped
		 ORDER BY n.nspname, c.relname, a.attnum`,
		`SELECT 'constraint|' || n.nspname || '|' || c.relname || '|' || con.conname || '|' ||
		        con.contype::text || '|' || replace(pg_get_constraintdef(con.oid), chr(10), ' ')
		 FROM pg_constraint con
		 JOIN pg_class c ON c.oid = con.conrelid
		 JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname IN ('public', 'registry', 'core')
		 ORDER BY 1`,
		`SELECT 'domain_constraint|' || n.nspname || '|' || t.typname || '|' || con.conname || '|' ||
		        con.contype::text || '|' || replace(pg_get_constraintdef(con.oid), chr(10), ' ')
		 FROM pg_constraint con
		 JOIN pg_type t ON t.oid = con.contypid
		 JOIN pg_namespace n ON n.oid = t.typnamespace
		 WHERE n.nspname IN ('public', 'registry', 'core')
		 ORDER BY 1`,
		`SELECT 'trigger|' || n.nspname || '|' || c.relname || '|' || t.tgname || '|' ||
		        replace(pg_get_triggerdef(t.oid), chr(10), ' ')
		 FROM pg_trigger t
		 JOIN pg_class c ON c.oid = t.tgrelid
		 JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname IN ('public', 'registry', 'core') AND NOT t.tgisinternal
		 ORDER BY 1`,
		`SELECT 'index|' || n.nspname || '|' || idx.relname || '|' ||
		        replace(pg_get_indexdef(i.indexrelid), chr(10), ' ')
		 FROM pg_index i
		 JOIN pg_class idx ON idx.oid = i.indexrelid
		 JOIN pg_namespace n ON n.oid = idx.relnamespace
		 WHERE n.nspname IN ('public', 'registry', 'core')
		 ORDER BY 1`,
		`SELECT 'routine|' || n.nspname || '|' || p.proname || '|' || p.prokind::text || '|' ||
		        pg_get_function_identity_arguments(p.oid) || '|' || pg_get_userbyid(p.proowner) || '|' ||
		        coalesce(p.proacl::text, '') || '|' ||
		        replace(pg_get_functiondef(p.oid), chr(10), ' ')
		 FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		 WHERE n.nspname IN ('public', 'registry', 'core')
		 ORDER BY 1`,
		`SELECT 'type|' || n.nspname || '|' || t.typname || '|' || t.typtype::text || '|' ||
		        pg_get_userbyid(t.typowner) || '|' || coalesce(t.typacl::text, '')
		 FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
		 WHERE n.nspname IN ('public', 'registry', 'core') AND t.typtype IN ('d','e','r','m') AND t.typrelid = 0
		 ORDER BY 1`,
		`SELECT 'defaultacl|' || n.nspname || '|' || r.rolname || '|' || d.defaclobjtype::text || '|' ||
		        coalesce(d.defaclacl::text, '')
		 FROM pg_default_acl d
		 JOIN pg_namespace n ON n.oid = d.defaclnamespace
		 JOIN pg_roles r ON r.oid = d.defaclrole
		 WHERE n.nspname IN ('public', 'registry', 'core')
		 ORDER BY 1`,
	}
	out := make([]string, 0)
	for _, query := range queries {
		rows, err := st.Query(t.Context(), query)
		if err != nil {
			t.Fatalf("read schema state: %v", err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatalf("scan schema state: %v", err)
			}
			out = append(out, line)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate schema state: %v", err)
		}
	}
	return out
}

func TestParallelFreshMigrationsShareRolesSafely(t *testing.T) {
	t.Parallel()
	urls := make([]string, 4)
	for i := range urls {
		urls[i] = integrationURL(t)
	}
	var wg sync.WaitGroup
	errs := make([]error, len(urls))
	for i, u := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := store.New(t.Context(), u)
			if err != nil {
				errs[i] = err
				return
			}
			defer st.Close()
			errs[i] = st.Init(t.Context())
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("parallel migration %d: %v", i, err)
		}
	}
}
