package registration

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func proposeValidity(t *testing.T, s *testServer, path, action, end, effective string, rev, want int) string {
	t.Helper()
	body := mustJSON(t, map[string]any{"revision": rev, "action": action, "new_end_date": end, "reason": "Evidence verified", "effective_date": effective})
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
	approve := proposeValidity(t, s, path, "renewal", "2027-08-01", "2026-08-03", 2, http.StatusOK)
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
	proposeValidity(t, s, path, "extension", "2026-07-15", "2026-05-01", 1, http.StatusUnprocessableEntity)
	if scalarInt(t, s.store, "SELECT count(*) FROM accreditation_status_request") != 0 {
		t.Fatal("invalid extension saved")
	}
}

func TestE10iExtensionRequiresCurrentRevision(t *testing.T) {
	t.Parallel()
	s, path := exemptBody(t)
	const effective = "2026-05-01"
	approve := proposeValidity(t, s, path, accreditationExtension, "2026-09-01", effective, 1, http.StatusOK)
	stale := proposeValidity(t, s, path, accreditationRenewal, "2026-10-01", effective, 1, http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, `{"revision":1}`, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, stale, `{"revision":2}`, ""), http.StatusConflict)
	v := exemptionView(t, s)
	if v.Accreditation.ValidEnd != "2026-09-01" || v.Accreditation.Revision != 2 || v.FilingSignals[0].State != FilingSignalSuppressed {
		t.Fatalf("extension %+v", v.Accreditation)
	}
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
