package registration

import "testing"

// requireRows fails unless the query returns want. It is the one shared helper
// the durable-assertion tests use to read audit, history, outbox and state rows.
func requireRows(t *testing.T, s *testServer, what string, want int64, query string, args ...any) {
	t.Helper()
	if got := scalarInt(t, s.store, query, args...); got != want {
		t.Errorf("%s = %d, want %d", what, got, want)
	}
}

// requireRefusalRecorded checks the audit row (keyed by the target the refusal
// named) and the history row (keyed by actor and reason) that a refused request
// leaves behind. Call it in a test whose server saw only that many refusals.
func requireRefusalRecorded(t *testing.T, s *testServer, actor, target string, want int64) {
	t.Helper()
	requireRows(t, s, "refusal audit rows for "+target, want,
		`SELECT count(*) FROM audit_record WHERE action='refusal' AND outcome='failed' AND actor=$1 AND target=$2 AND reason='validation_failed'`, actor, target)
	requireRows(t, s, "refusal history rows for "+target, want,
		`SELECT count(*) FROM history_record WHERE action='refusal' AND actor=$1 AND reason='validation_failed'`, actor)
}
