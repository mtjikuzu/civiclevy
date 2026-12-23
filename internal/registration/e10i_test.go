package registration

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func proposeValidity(t *testing.T, s *testServer, path, action, end string, rev, want int) string {
	t.Helper()
	body := mustJSON(t, map[string]any{"revision": rev, "action": action, "new_end_date": end, "reason": "Evidence verified", "effective_date": s.svc.clock.Now().UTC().Format(time.DateOnly)})
	rec := s.request(t, tokenMakerCheckerA, http.MethodPost, path+statusRequestsPath, body, "")
	assertStatus(t, rec, want)
	if want != http.StatusOK {
		return ""
	}
	var result struct{ Reference string }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return path + statusRequestsPath + "/" + result.Reference + "/approve"
}

func TestE10iRenewExpiredMissionSuppressesFilingAndRecordsDates(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	clk.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	app := e10aApproveMission(t, s)
	clk.Set(time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC))
	e10aRunDueWorkHTTP(t, s, "")
	before := exemptionView(t, s)
	path := "/api/v1/accreditations/" + before.Accreditation.Reference
	clk.Set(time.Date(2026, 8, 3, 9, 0, 0, 0, time.UTC))
	approve := proposeValidity(t, s, path, "renewal", "2027-08-01", 2, http.StatusOK)
	pending := exemptionView(t, s)
	if pending.Accreditation.State != accreditationStateSuspend || pending.FilingSignals[0].State != FilingSignalActive {
		t.Fatal("proposal changed expired mission")
	}
	const decision = `{"revision":2}`
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, approve, decision, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, approve, decision, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, decision, ""), http.StatusOK)
	v := exemptionView(t, s)
	a := v.Accreditation
	if a.State != accreditationStateActive || a.SuspendedAt != nil || a.Revision != 3 || a.ValidEnd != "2027-08-01" || v.FilingSignals[0].State != FilingSignalSuppressed || v.FilingSignals[0].Exemption != a.Reference {
		t.Fatalf("renewal %+v %+v", a, v.FilingSignals)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target=$1 AND action='accreditation_renewal_approved' AND reason='Evidence verified' AND metadata @> '{"old_end_date":"2026-08-01","new_end_date":"2027-08-01","effective_date":"2026-08-03"}'`, app.Party) != 1 {
		t.Fatal("missing renewal history")
	}
	// Stored state: the exemption is active again at revision 3 with the new
	// end date, the filing signal is suppressed against it, and the request
	// records the renewal, both end dates and the independent approver.
	requireRows(t, s, "stored exemption", 1, `SELECT count(*) FROM accreditation_exemption WHERE reference=$1 AND state='active' AND suspended_at IS NULL AND revision=3 AND valid_end='2027-08-01'`, a.Reference)
	requireRows(t, s, "stored filing signal", 1, `SELECT count(*) FROM filing_signal WHERE party=$1 AND tax_type='income_tax' AND state='suppressed' AND exemption=$2`, app.Party, a.Reference)
	requireRows(t, s, "approved renewal request", 1, `SELECT count(*) FROM accreditation_status_request WHERE accreditation=$1 AND validity_action='renewal' AND old_end_date='2026-08-01' AND new_end_date='2027-08-01' AND maker='principal-maker-checker-a' AND approved_by='principal-checker-a' AND reason='Evidence verified'`, a.Reference)
	requireRows(t, s, "refused approvals", 2, `SELECT count(*) FROM history_record WHERE action='refusal' AND ((actor='principal-maker-checker-a' AND reason='forbidden') OR (actor='principal-checker-b' AND reason='not_found'))`)
	for day, want := range map[string]string{"2026-08-02": "expired", "2026-08-03": "active", "2027-08-01": "expired"} {
		rec := s.request(t, tokenAuditorA, http.MethodGet, path+"/status?date="+day, "", "")
		assertStatus(t, rec, http.StatusOK)
		var got accreditationStatus
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.State != want {
			t.Errorf("%s: %s", day, rec.Body.String())
		}
	}
}

func TestE10iRefuseExtensionFromAugustToJuly(t *testing.T) {
	t.Parallel()
	s, path := exemptBody(t)
	proposeValidity(t, s, path, "extension", "2026-07-15", 1, http.StatusUnprocessableEntity)
	if scalarInt(t, s.store, "SELECT count(*) FROM accreditation_status_request") != 0 {
		t.Fatal("invalid extension saved")
	}
	requireRows(t, s, "refusal history", 1, `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-maker-checker-a'`)
	requireRows(t, s, "extension history", 0, `SELECT count(*) FROM history_record WHERE action LIKE 'accreditation_extension%'`)
	requireRows(t, s, "stored end date", 1, `SELECT count(*) FROM accreditation_exemption WHERE valid_end='2026-08-01' AND revision=1`)
}

func TestE10iExtensionRequiresCurrentRevision(t *testing.T) {
	t.Parallel()
	s, path := exemptBody(t)
	approve := proposeValidity(t, s, path, accreditationExtension, "2026-09-01", 1, http.StatusOK)
	stale := proposeValidity(t, s, path, accreditationRenewal, "2026-10-01", 1, http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, `{"revision":1}`, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, stale, `{"revision":2}`, ""), http.StatusConflict)
	v := exemptionView(t, s)
	if v.Accreditation.ValidEnd != "2026-09-01" || v.Accreditation.Revision != 2 || v.FilingSignals[0].State != FilingSignalSuppressed {
		t.Fatalf("extension %+v", v.Accreditation)
	}
	// The extension is stored and approved. The stale renewal stayed unapproved
	// and the conflict is recorded.
	requireRows(t, s, "approved extension", 1, `SELECT count(*) FROM accreditation_status_request WHERE validity_action='extension' AND new_end_date='2026-09-01' AND approved_by='principal-checker-a'`)
	requireRows(t, s, "unapproved stale renewal", 1, `SELECT count(*) FROM accreditation_status_request WHERE validity_action='renewal' AND approved_by IS NULL`)
	requireRows(t, s, "stored exemption", 1, `SELECT count(*) FROM accreditation_exemption WHERE valid_end='2026-09-01' AND revision=2 AND state='active'`)
	requireRows(t, s, "conflict refusal", 1, `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-checker-a' AND reason='conflict'`)
}

func TestE10iValidityBoundaries(t *testing.T) {
	t.Parallel()
	const today = "2026-08-01"
	const later = "2026-08-02"
	for _, tc := range []struct {
		state, last, action, end, newEnd string
		allowed                          bool
	}{
		{"active", "", "other", later, later, false},
		{"active", "", "renewal", later, today, false},
		{"active", "", "renewal", later, "invalid", false},
		{"active", "", "renewal", later, "2026-09-01", true},
		{"active", "", "extension", later, later, false},
		{"active", "", "extension", today, later, false},
		{"active", "", "renewal", today, later, true},
		{"suspended", "", "extension", today, later, false},
		{"suspended", "suspended", "renewal", today, later, false},
		{"suspended", "", "renewal", later, "2026-09-01", false},
		{"expired", "", "renewal", today, later, true},
		{"revoked", "", "renewal", today, later, false},
		{"withdrawn", "", "renewal", today, later, false},
	} {
		a := accreditationSnapshot{AccreditationView: AccreditationView{State: tc.state, ValidEnd: tc.end}, lastState: tc.last}
		p := accreditationProposal{Action: tc.action, NewEnd: tc.newEnd}
		if (a.validateValidity(p, today) == nil) != tc.allowed {
			t.Errorf("unexpected result for %+v", tc)
		}
		p.State = accreditationStateActive
		if a.validateValidity(p, today) == nil {
			t.Error("accepted combined state and validity change")
		}
	}
}
