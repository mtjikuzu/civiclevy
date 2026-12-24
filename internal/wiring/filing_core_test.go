package wiring

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

func TestFilingStoreUsesSharedCoreMechanisms(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, _, filingStore := openModuleStores(t)
	now := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	writer := audit.NewWriter(clock.NewFixedClock(now))

	const target = "filing-core-target"
	if err := writer.WriteHistory(ctx, filingStore, audit.HistoryRecord{
		Target:               target,
		Action:               "filing_opened",
		Actor:                domain.PrincipalID("filing-worker"),
		Office:               "A",
		Outcome:              audit.OutcomeSuccess,
		Channel:              audit.ChannelService,
		CorrelationReference: "req-filing-core",
	}); err != nil {
		t.Fatalf("write history through Filing store: %v", err)
	}
	head, err := audit.ReadChainHead(ctx, filingStore)
	if err != nil {
		t.Fatalf("read chain head through Filing store: %v", err)
	}
	if head.Position != 2 {
		t.Fatalf("chain head position = %d, want 2 for history and mutation records", head.Position)
	}
	if err := audit.VerifyChain(ctx, filingStore, head); err != nil {
		t.Fatalf("verify chain through Filing store: %v", err)
	}
	entries, err := audit.ReadHistory(ctx, filingStore, target)
	if err != nil || len(entries) != 1 || entries[0].Action != "filing_opened" {
		t.Fatalf("history through Filing store = %v, %v; want one filing_opened entry", entries, err)
	}

	key := jobs.Key{Job: "filing-job", Scope: "office-A", Window: now}
	lease, err := jobs.Claim(ctx, filingStore, clock.NewFixedClock(now), key, now)
	if err != nil || lease == nil {
		t.Fatalf("claim through Filing store = %v, %v; want lease", lease, err)
	}
	if err := lease.RecordFailure(ctx, 7); err != nil {
		t.Fatalf("record failure through Filing store: %v", err)
	}
	if err := lease.Run(ctx, func(ctx context.Context) error {
		return filingStore.WithTx(ctx, lease.Advance)
	}); err != nil {
		t.Fatalf("advance and complete through Filing store: %v", err)
	}
	var progress int64
	var completed bool
	if err := filingStore.QueryRow(ctx, `
		SELECT progress, completed_at IS NOT NULL FROM job_run
		WHERE job = $1 AND scope = $2 AND due_window = $3`,
		key.Job, key.Scope, key.Window).Scan(&progress, &completed); err != nil {
		t.Fatalf("read claimed job run: %v", err)
	}
	if progress != 1 || !completed {
		t.Fatalf("job run = progress %d completed %v, want 1 and true", progress, completed)
	}
	var attempts int
	if err := filingStore.QueryRow(ctx,
		`SELECT attempts FROM job_item_failure WHERE item_id = 7`).Scan(&attempts); err != nil {
		t.Fatalf("read job item failure: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("job item failure attempts = %d, want 1", attempts)
	}

	executions := 0
	handler := idempotency.New(filingStore).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		executions++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"accepted":true}`))
	}))
	principal := auth.Principal{ID: domain.PrincipalID("filing-principal"), Roles: []auth.Role{auth.RoleApplicant}}
	requestCtx := auth.WithPrincipal(ctx, principal)
	send := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(requestCtx, http.MethodPost, "/api/v1/filing/items", strings.NewReader(body))
		req.Header.Set(idempotency.HeaderKey, "filing-core-key")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	first := send(`{"item":"one"}`)
	replay := send(`{"item":"one"}`)
	if first.Code != http.StatusCreated || replay.Code != http.StatusCreated ||
		first.Body.String() != replay.Body.String() {
		t.Fatalf("idempotent responses = %d %q / %d %q", first.Code, first.Body.String(), replay.Code, replay.Body.String())
	}
	if executions != 1 {
		t.Fatalf("idempotent handler executions = %d, want 1", executions)
	}
}

func TestFilingRoleCoreRefusalsArchiveAndGrants(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base, registryStore, filingStore := openModuleStores(t)
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	writer := audit.NewWriter(clock.NewFixedClock(now))

	if err := writer.WriteHistory(ctx, filingStore, audit.HistoryRecord{
		Target:               "filing-append-only-target",
		Action:               "filing_opened",
		Actor:                domain.PrincipalID("filing-worker"),
		Office:               "A",
		Outcome:              audit.OutcomeSuccess,
		Channel:              audit.ChannelService,
		CorrelationReference: "req-filing-append-only",
	}); err != nil {
		t.Fatalf("seed history through Filing store: %v", err)
	}
	snapshot := func() string {
		var state string
		if err := filingStore.QueryRow(ctx, `
			SELECT COALESCE(jsonb_agg(to_jsonb(h) ORDER BY h.id), '[]'::jsonb)::text
			FROM history_record h`).Scan(&state); err != nil {
			t.Fatalf("snapshot history_record: %v", err)
		}
		return state
	}
	before := snapshot()
	_, updateErr := filingStore.Exec(ctx, `UPDATE history_record SET reason = 'tampered'`)
	if !permissionDenied(updateErr) {
		t.Fatalf("Filing role UPDATE history_record = %v, want permission denied", updateErr)
	}
	_, deleteErr := filingStore.Exec(ctx, `DELETE FROM history_record`)
	if !permissionDenied(deleteErr) {
		t.Fatalf("Filing role DELETE history_record = %v, want permission denied", deleteErr)
	}
	if after := snapshot(); after != before {
		t.Fatalf("refused mutations changed history_record:\nbefore: %s\nafter:  %s", before, after)
	}

	checksum := strings.Repeat("a", 64)
	edition := []byte(`{"edition":"filing-core-test"}`)
	if _, err := registryStore.Exec(ctx,
		`INSERT INTO pack_archive (checksum, edition) VALUES ($1, $2)`, checksum, edition); err != nil {
		t.Fatalf("seed pack_archive through registry store: %v", err)
	}
	var archived []byte
	if err := filingStore.QueryRow(ctx,
		`SELECT edition FROM pack_archive WHERE checksum = $1`, checksum).Scan(&archived); err != nil {
		t.Fatalf("read pack_archive through Filing store: %v", err)
	}
	if !bytes.Equal(archived, edition) {
		t.Fatalf("archived edition = %q, want %q", archived, edition)
	}

	assertCoreGrantsMatchBothRuntimeRoles(t, base)
}

func assertCoreGrantsMatchBothRuntimeRoles(t *testing.T, base string) {
	t.Helper()
	admin := connectURL(t, base)
	relations := coreRelationNames(t, admin)
	want := coreRelationPrivileges()
	if len(relations) != len(want) {
		t.Fatalf("core relations = %v, want %d known relations", relations, len(want))
	}
	for _, name := range relations {
		expected, known := want[name]
		if !known {
			t.Fatalf("unexpected core relation %s", name)
		}
		assertCoreRelationPrivileges(t, admin, name, expected)
	}
	assertCoreSchemaAndRoutineGrants(t, admin)
}

func coreRelationNames(t *testing.T, admin *pgx.Conn) []string {
	t.Helper()
	rows, err := admin.Query(t.Context(), `
		SELECT c.relname
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'core' AND c.relkind IN ('r', 'p', 'f', 'v', 'm')
		ORDER BY c.relname`)
	if err != nil {
		t.Fatalf("list core relations: %v", err)
	}
	defer rows.Close()
	var relations []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan core relation: %v", err)
		}
		relations = append(relations, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate core relations: %v", err)
	}
	return relations
}

func coreRelationPrivileges() map[string]map[string]bool {
	readOnly := map[string]bool{"SELECT": true}
	appendOnly := map[string]bool{"SELECT": true, "INSERT": true}
	readWrite := map[string]bool{"SELECT": true, "UPDATE": true}
	mutable := map[string]bool{"SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true}
	return map[string]map[string]bool{
		"audit_checkpoint":   readOnly,
		"audit_head":         readWrite,
		"audit_link":         appendOnly,
		"audit_record":       appendOnly,
		"audit_source":       readOnly,
		"history_record":     appendOnly,
		"idempotency_record": mutable,
		"job_item_failure":   mutable,
		"job_run":            mutable,
		"mutation_audit":     appendOnly,
		"pack_archive":       appendOnly,
	}
}

func assertCoreRelationPrivileges(t *testing.T, admin *pgx.Conn, name string, expected map[string]bool) {
	t.Helper()
	qualified := pgx.Identifier{"core", name}.Sanitize()
	for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
		registryHas, filingHas := coreRelationPrivilege(t, admin, qualified, privilege)
		if registryHas != filingHas {
			t.Fatalf("%s %s = registry %v filing %v, want identical", qualified, privilege, registryHas, filingHas)
		}
		if registryHas != expected[privilege] {
			t.Fatalf("%s %s = %v, want %v", qualified, privilege, registryHas, expected[privilege])
		}
	}
}

func coreRelationPrivilege(t *testing.T, admin *pgx.Conn, qualified, privilege string) (bool, bool) {
	t.Helper()
	var registryHas, filingHas bool
	if err := admin.QueryRow(t.Context(), `
		SELECT has_table_privilege($1, $2, $3),
		       has_table_privilege($4, $2, $3)`,
		registryRole, qualified, privilege, filingRole,
	).Scan(&registryHas, &filingHas); err != nil {
		t.Fatalf("read privileges on %s: %v", qualified, err)
	}
	return registryHas, filingHas
}

func assertCoreSchemaAndRoutineGrants(t *testing.T, admin *pgx.Conn) {
	t.Helper()
	var schemaUsageRegistry, schemaUsageFiling bool
	if err := admin.QueryRow(t.Context(), `
		SELECT has_schema_privilege($1, 'core', 'USAGE'),
		       has_schema_privilege($2, 'core', 'USAGE')`,
		registryRole, filingRole).Scan(&schemaUsageRegistry, &schemaUsageFiling); err != nil {
		t.Fatalf("read schema privileges: %v", err)
	}
	if !schemaUsageRegistry || !schemaUsageFiling {
		t.Fatalf("core USAGE = registry %v filing %v, want both", schemaUsageRegistry, schemaUsageFiling)
	}
	var routines, executable int
	if err := admin.QueryRow(t.Context(), `
		SELECT count(*),
		       count(*) FILTER (
		           WHERE has_function_privilege($1, p.oid, 'EXECUTE')
		             AND has_function_privilege($2, p.oid, 'EXECUTE'))
		FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = 'core'`, registryRole, filingRole).Scan(&routines, &executable); err != nil {
		t.Fatalf("read routine privileges: %v", err)
	}
	if routines == 0 || executable != routines {
		t.Fatalf("core routines executable by both roles = %d/%d, want all", executable, routines)
	}
}
