package wiring

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	filingRole   = "civiclevy_filing_runtime"
	registryRole = "civiclevy_runtime"
)

func openModuleStores(t *testing.T) (string, *store.Store, *store.Store) {
	t.Helper()
	base := storetest.MigratedURL(t)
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
	base, _, _ := openModuleStores(t)
	storetest.AssertRuntimeRoleBoundary(t, base)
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

func TestFilingRoleAttributesSearchPathAndOwnership(t *testing.T) {
	t.Parallel()
	// PostgreSQL does not clone ALTER ROLE ... IN DATABASE settings.
	// Exercise the migration that sets the direct login's search path.
	base := storetest.FreshModuleURL(t, filing.Schema, filing.Migrations())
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
		"assessment", "assessment_issue", "capture_attempt", "capture_discrepancy", "correction_item", "deemed_assessment", "derivation_authority",
		"derivation_comparison", "electronic_filing_waiver",
		"event_dead_letter", "event_delivery", "event_delivery_attempt", "filing_receipt",
		"goose_db_version", "group_extension_member", "inbox_event",
		"liability_handoff", "liability_handoff_entry", "mandate_view",
		"mandate_view_scope", "marker", "non_filer_case_request",
		"non_filer_case_request_obligation", "obligation", "obligation_extension",
		"obligation_history", "obligation_reminder", "outbox", "paper_barcode_decoding",
		"paper_batch", "paper_batch_exclusion", "paper_document",
		"performance_snapshot", "performance_snapshot_channel", "performance_snapshot_row", "post_filing_finding",
		"prepopulated_return", "print_event", "registration_view", "registration_view_fact",
		"relief_check_skip", "relief_hold_view", "request", "request_contributor",
		"request_history", "request_vote", "return_attachment", "return_draft",
		"return_schedule_row", "return_standing", "return_version",
		"return_version_history", "review_clearance", "schedule_upload", "schedule_upload_row",
		"source_checkpoint", "submission_batch", "submission_batch_item", "tax_return",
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
