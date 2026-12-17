package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func submitLightEntry(t *testing.T, s *testServer) string {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, lightEntry()), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateSubmitted || app.Reference == "" {
		t.Fatalf("expected a submitted light application, got %+v", app)
	}
	return app.Reference
}

func TestLightApprovalFailurePreservesSubmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, setup string
		status      int
	}{
		{"decision unavailable", `ALTER TABLE registration_decision ADD CONSTRAINT block_approval CHECK (action <> 'approved')`, http.StatusInternalServerError},
		{"history unavailable", `ALTER TABLE history_record ADD CONSTRAINT block_approval CHECK (action <> 'application_approved')`, http.StatusInternalServerError},
		{"completion rejected", `ALTER TABLE party_application ADD CONSTRAINT block_completion CHECK (state <> 'completed')`, http.StatusInternalServerError},
		{"stale completion", `CREATE FUNCTION suppress_completion() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER skip_completion BEFORE UPDATE ON party_application FOR EACH ROW WHEN (NEW.state='completed') EXECUTE FUNCTION suppress_completion()`, http.StatusConflict},
		{"missing counter", `DELETE FROM pass_sequence`, http.StatusInternalServerError},
		{"exhausted range", `UPDATE pass_sequence SET next_serial=100000000`, http.StatusServiceUnavailable},
		{"pass insert rejected", `ALTER TABLE trading_pass ADD CONSTRAINT refuse_insert CHECK (revision > 1)`, http.StatusInternalServerError},
		{"evidence missing at review", `UPDATE party_application_version SET profile=profile-'evidence'`, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			ref := submitLightEntry(t, s)
			if _, err := s.store.Exec(t.Context(), tc.setup); err != nil {
				t.Fatal(err)
			}
			const sequence = `SELECT coalesce(max(next_serial),0) FROM pass_sequence`
			before := scalarInt(t, s.store, sequence)
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), tc.status)
			if scalarInt(t, s.store, sequence) != before || scalarInt(t, s.store, `SELECT (SELECT count(*) FROM party)+(SELECT count(*) FROM trading_pass)+(SELECT count(*) FROM registration_decision WHERE action='approved')`) != 0 {
				t.Fatal("partial completion")
			}
			if scalarInt(t, s.store, `SELECT count(*) FROM identity_record WHERE application=$1 AND state='pending' AND party=''`, ref) != 1 {
				t.Fatal("identity reservation was not preserved")
			}
			if scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action IN ('pass_issued','application_approved','registration_completed')`) != 0 {
				t.Fatal("approval history escaped rollback")
			}
			if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference=$1`, ref); got != StateSubmitted {
				t.Fatalf("state: %s", got)
			}
		})
	}
}

func TestLightEntryValidationAndAuthorizationLeaveNoDraft(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	body := mustJSON(t, lightEntry())
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, lightPath, body, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, lightPath, "{", ""), http.StatusBadRequest)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, lightPath, "{}", ""), http.StatusUnprocessableEntity)
	req := lightEntry()
	req["profile"].(map[string]any)["economic_activity"] = false
	denied := s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, req), "")
	assertStatus(t, denied, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, denied).Errors, "/profile/economic_activity"); !ok || issue.Reason != "activity_required" {
		t.Fatal(denied.Body.String())
	}
	s.svc.clock = clock.NewFixedClock(fixedInstant.AddDate(10, 0, 0))
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, lightPath, body, ""), http.StatusConflict)
	if scalarInt(t, s.store, `SELECT count(*) FROM party_application`) != 0 {
		t.Fatal("draft stored")
	}
	assertNoIssuance(t, s)
}

func TestCompletedLightReadFailsClosedWithoutPass(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := submitLightEntry(t, s)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(), `ALTER TABLE trading_pass RENAME TO unavailable_pass`); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+ref, "", ""), http.StatusInternalServerError)
}
