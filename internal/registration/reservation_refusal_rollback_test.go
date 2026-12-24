package registration

import (
	"net/http"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
)

// refusalAuditTables are the tables a refused request may still write: the
// committed refusal audit event and its tamper-evidence chain.
var refusalAuditTables = []string{"audit_record", "audit_head", "audit_link", "audit_checkpoint", "mutation_audit"}

// tableRowCounts counts the rows of every base table in the test database, so
// a refusal can be checked against all durable state rather than a chosen few.
func tableRowCounts(t *testing.T, s *testServer) map[string]int64 {
	t.Helper()
	rows, err := s.store.Query(t.Context(),
		`SELECT table_name FROM information_schema.tables
		 WHERE table_schema IN (current_schema(), 'core') AND table_type = 'BASE TABLE' ORDER BY table_name`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan table name: %v", err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate tables: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("no tables found in the test schema")
	}
	counts := make(map[string]int64, len(tables))
	for _, name := range tables {
		var n int64
		if err := s.store.QueryRow(t.Context(), `SELECT count(*) FROM "`+name+`"`).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		counts[name] = n
	}
	return counts
}

// durableSnapshot is the durable state before a request: every table's row
// count and the newest history row, so rows the request adds can be named.
type durableSnapshot struct {
	counts    map[string]int64
	historyID int64
}

func takeDurableSnapshot(t *testing.T, s *testServer) durableSnapshot {
	t.Helper()
	snap := durableSnapshot{counts: tableRowCounts(t, s)}
	if err := s.store.QueryRow(t.Context(), `SELECT COALESCE(max(id), 0) FROM history_record`).Scan(&snap.historyID); err != nil {
		t.Fatalf("load newest history row: %v", err)
	}
	return snap
}

// assertOnlyRefusalAudited checks that a refused request changed no durable
// state except one committed refusal audit event and its timeline entry, so
// no case, case history, reservation or outbox row survived the refusal.
func assertOnlyRefusalAudited(t *testing.T, s *testServer, before durableSnapshot) {
	t.Helper()
	after := tableRowCounts(t, s)
	assertNonAuditTablesUnchanged(t, before.counts, after)
	if got := after["audit_record"] - before.counts["audit_record"]; got != 1 {
		t.Errorf("audit_record grew by %d after refusal, want 1", got)
	}
	var action, outcome string
	if err := s.store.QueryRow(t.Context(),
		`SELECT action, outcome FROM audit_record ORDER BY id DESC LIMIT 1`).Scan(&action, &outcome); err != nil {
		t.Fatalf("load refusal audit: %v", err)
	}
	if action != audit.ActionRefusal || outcome != audit.OutcomeFailed {
		t.Errorf("latest audit = %s/%s, want %s/%s", action, outcome, audit.ActionRefusal, audit.OutcomeFailed)
	}
	// The refusal audit event writes its own timeline entry; nothing else may.
	var added, refusals int64
	if err := s.store.QueryRow(t.Context(),
		`SELECT count(*), count(*) FILTER (WHERE action = $2 AND outcome = $3) FROM history_record WHERE id > $1`,
		before.historyID, audit.ActionRefusal, audit.OutcomeFailed).Scan(&added, &refusals); err != nil {
		t.Fatalf("load added history: %v", err)
	}
	if added != 1 || refusals != 1 {
		t.Errorf("history rows added = %d (%d refusal events), want only the 1 refusal event", added, refusals)
	}
}

// assertNonAuditTablesUnchanged checks every table outside the refusal audit
// trail kept its row count, and that the snapshot covered the tables a leaked
// case, history, reservation or outbox row would land in.
func assertNonAuditTablesUnchanged(t *testing.T, before, after map[string]int64) {
	t.Helper()
	for name, n := range after {
		if slices.Contains(refusalAuditTables, name) || name == "history_record" {
			continue
		}
		if n != before[name] {
			t.Errorf("table %s rows = %d after refusal, want %d (unchanged)", name, n, before[name])
		}
	}
	for _, name := range []string{"type_registration", "type_registration_status_request", "taxpayer_status_request",
		"history_record", "registration_reservation", "domain_events_outbox"} {
		if _, ok := after[name]; !ok {
			t.Errorf("table %s missing from the durable snapshot", name)
		}
	}
}

// assertActiveReservationConflict checks the 409 problem names the competing
// reservation holder.
func assertActiveReservationConflict(t *testing.T, problem api.Problem) {
	t.Helper()
	issue, ok := findIssue(problem.Errors, pointerActiveReservation)
	if !ok || issue.Reason != reasonReservationConflict {
		t.Fatalf("reservation conflict problem = %+v, want %s at %s", problem.Errors, reasonReservationConflict, pointerActiveReservation)
	}
}

// A later tax type request refused for a competing reservation must leave no
// pending type registration, history, reservation or outbox row behind.
func TestRequestTaxTypesReservationRefusalLeavesNoDurableRows(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveBusiness(t, s, "000000971", "Rhea", "Reed", "500000.00", []any{})
	e5fInsertReservation(t, s, approved.TaxpayerRef, "", ReservationHolderMaintenance, "app-refusal-open")
	before := takeDurableSnapshot(t, s)

	today := fixedInstant.Format("2006-01-02")
	rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(approved.Taxpayer.TIN),
		requestTaxTypesBody(t, []any{map[string]any{"type": "vat", "requested_start": today}}), "")
	assertStatus(t, rec, http.StatusConflict)
	assertActiveReservationConflict(t, decodeProblem(t, rec))

	assertOnlyRefusalAudited(t, s, before)
	holder, found, err := ActiveReservation(t.Context(), s.store, approved.TaxpayerRef, "")
	if err != nil || !found || holder.HolderID != "app-refusal-open" {
		t.Fatalf("active reservation after refusal = %+v found=%v err=%v, want app-refusal-open", holder, found, err)
	}
}

// A tax type closure proposal refused for a competing reservation must leave
// no status request, backing closure case, history, reservation or outbox row.
func TestTypeClosureProposalReservationRefusalLeavesNoDurableRows(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000972", "Sven", "Slate", "500000.00", tirionE4fVATSelections()...)
	e5fInsertReservation(t, fx.s, fx.app.TaxpayerRef, "", ReservationHolderMaintenance, "app-refusal-open")
	before := takeDurableSnapshot(t, fx.s)

	vat := fx.active["vat"]
	rec := fx.s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "type cessation", map[string]any{
			"supporting_reference": "CESS-REFUSAL-1", "event_date": "2026-06-18",
			"verification": documentaryClosureVerification("CESS-REFUSAL-1", "2026-06-18"),
		}), "")
	assertStatus(t, rec, http.StatusConflict)
	assertActiveReservationConflict(t, decodeProblem(t, rec))

	assertOnlyRefusalAudited(t, fx.s, before)
	holder, found, err := ActiveReservation(t.Context(), fx.s.store, fx.app.TaxpayerRef, "")
	if err != nil || !found || holder.HolderID != "app-refusal-open" {
		t.Fatalf("active reservation after refusal = %+v found=%v err=%v, want app-refusal-open", holder, found, err)
	}

	// The registration stays proposable once the competing holder releases.
	e5aExec(t, fx.s, `DELETE FROM registration_reservation WHERE holder_id = 'app-refusal-open'`)
	retry := fx.s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "type cessation", map[string]any{
			"supporting_reference": "CESS-REFUSAL-2", "event_date": "2026-06-18",
			"verification": documentaryClosureVerification("CESS-REFUSAL-2", "2026-06-18"),
		}), "")
	assertStatus(t, retry, http.StatusOK)
}
