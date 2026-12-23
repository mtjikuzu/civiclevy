package registration

import (
	"testing"
	"time"
)

// Durable-outcome helpers for batch 10: they read the history, audit and
// outbox tables directly so a route-driven test can prove what was stored,
// not only what the API reads back.

func historyRows(t *testing.T, s *testServer, target, action string) int64 {
	t.Helper()
	return scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE target = $1 AND action = $2", target, action)
}

func outboxRows(t *testing.T, s *testServer, subject, eventType string) int64 {
	t.Helper()
	return scalarInt(t, s.store, "SELECT count(*) FROM domain_events_outbox WHERE subject = $1 AND event_type = $2", subject, eventType)
}

func auditRows(t *testing.T, s *testServer, target, action, outcome string) int64 {
	t.Helper()
	return scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE target = $1 AND action = $2 AND outcome = $3", target, action, outcome)
}

func wantRows(t *testing.T, what string, got, want int64) {
	t.Helper()
	if got != want {
		t.Fatalf("%s rows = %d, want %d", what, got, want)
	}
}

// publicLookupAudits returns the outcomes of every audited anonymous public consultation, in order.
func publicLookupAudits(t *testing.T, s *testServer) string {
	t.Helper()
	return scalarString(t, s.store, `SELECT coalesce(string_agg(reason, ',' ORDER BY id), '') FROM audit_record WHERE target = 'public_validity' AND action = 'protected_read' AND actor = 'anonymous'`)
}

// assertNoRowMentions fails when any audit or history row carries the text, which keeps a queried number
// or protected value out of the durable trail.
func assertNoRowMentions(t *testing.T, s *testServer, values ...string) {
	t.Helper()
	for _, v := range values {
		n := scalarInt(t, s.store, `SELECT (SELECT count(*) FROM audit_record a WHERE a.target = 'public_validity' AND row_to_json(a)::text LIKE '%' || $1 || '%')
			+ (SELECT count(*) FROM history_record h WHERE h.target = 'public_validity' AND row_to_json(h)::text LIKE '%' || $1 || '%')`, v)
		if n != 0 {
			t.Fatalf("public consultation rows mention %q", v)
		}
	}
}

// wantRecordedAt asserts that exactly one history row for the action carries the recording instant.
func wantRecordedAt(t *testing.T, s *testServer, action string, at time.Time) {
	t.Helper()
	wantRows(t, action+" recorded at "+at.Format(time.RFC3339Nano),
		scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = $1 AND recorded_at = $2`, action, at), 1)
}

// wantRegistryReads asserts how many audited cutoff reads of each Registry view were stored.
func wantRegistryReads(t *testing.T, s *testServer, want int64) {
	t.Helper()
	for _, reason := range []string{"type_membership_read", "effective_permissions_read"} {
		wantRows(t, reason+" audits", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND reason = $1 AND actor = 'principal-checker-a'`, reason), want)
		wantRows(t, reason+" history", scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = 'protected_read' AND reason = $1`, reason), want)
	}
}
