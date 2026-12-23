package registration

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

const statusRequestsPath = "/status-requests"

func exemptBody(t *testing.T) (*testServer, string) {
	t.Helper()
	s := newTestServer(t)
	useMutableClock(t, s).Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	p := e10aMissionProfile()
	p["subtype"] = "exempt_body"
	p["legal_form"] = "exempt_body"
	people := []OwnershipParty{{Role: "director", FullName: "Example Director", Identifier: "D01"}, {Role: "senior_managing_official", FullName: "Example Manager", Identifier: "M01"}}
	p["ownership"] = people
	p["accreditation_valid_from"] = "2026-04-01"
	provider := s.svc.simulations[ownershipProvider]
	provider.match = func(fields map[string]string) bool {
		return fields[fieldCompanyNumber] == p["company_number"] && fields[fieldIncorporationCountry] == "HOME" && matchesDeclaration(fields[fieldOwnershipDigest], people)
	}
	s.svc.simulations[ownershipProvider] = provider
	e7bApproveOrganisation(t, s, p)
	return s, "/api/v1/accreditations/" + exemptionView(t, s).Accreditation.Reference
}

func exemptionView(t *testing.T, s *testServer) ProfileView {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", "")
	assertStatus(t, rec, http.StatusOK)
	return decodeView(t, rec)
}

func proposeExemption(t *testing.T, s *testServer, path, state string, rev, status int) string {
	t.Helper()
	body := mustJSON(t, map[string]any{"revision": rev, "state": state, "reason": "Eligibility reviewed", "effective_date": "2026-05-01"})
	rec := s.request(t, tokenMakerCheckerA, http.MethodPost, path+statusRequestsPath, body, "")
	assertStatus(t, rec, status)
	if status != http.StatusOK {
		return ""
	}
	var result struct{ Reference string }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return path + statusRequestsPath + "/" + result.Reference + "/approve"
}

func TestE10jRevocationRestoresFilingAndPreventsRestoration(t *testing.T) {
	t.Parallel()
	s, path := exemptBody(t)
	approve := proposeExemption(t, s, path, "revoked", 1, http.StatusOK)
	if exemptionView(t, s).FilingSignals[0].State != FilingSignalSuppressed {
		t.Fatal("proposal changed filing")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, `{"revision":1}`, ""), http.StatusOK)
	view := exemptionView(t, s)
	if view.Accreditation.State != "revoked" || view.FilingSignals[0].State != FilingSignalActive {
		t.Fatalf("after revocation %+v %+v", view.Accreditation, view.FilingSignals)
	}
	proposeExemption(t, s, path, "active", 2, http.StatusConflict)
	// Stored state: revoked, filing signal returned to active with no exemption
	// link, one approved request, and the refused restoration left nothing.
	requireRows(t, s, "stored exemption", 1, `SELECT count(*) FROM accreditation_exemption WHERE state='revoked' AND revision=2`)
	requireRows(t, s, "stored filing signal", 1, `SELECT count(*) FROM filing_signal WHERE tax_type='income_tax' AND state='active' AND exemption=''`)
	requireRows(t, s, "approved revocation request", 1, `SELECT count(*) FROM accreditation_status_request WHERE proposed_state='revoked' AND maker='principal-maker-checker-a' AND approved_by='principal-checker-a' AND reason='Eligibility reviewed'`)
	requireRows(t, s, "stored requests", 1, `SELECT count(*) FROM accreditation_status_request`)
	requireRows(t, s, "revocation history", 1, `SELECT count(*) FROM history_record WHERE action='accreditation_status_approved' AND previous_state='active' AND next_state='revoked' AND actor='principal-checker-a'`)
	requireRows(t, s, "refused restoration", 1, `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-maker-checker-a' AND reason='conflict'`)
}

func TestE10jDirectExpiryFromSuspendedPreservesHistoryAndFiling(t *testing.T) {
	t.Parallel()
	s, path := exemptBody(t)
	approve := proposeExemption(t, s, path, "suspended", 1, http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, `{"revision":1}`, ""), http.StatusOK)
	before := exemptionView(t, s)
	const count = "SELECT count(*) FROM history_record WHERE target_revision IS NOT NULL"
	n := scalarInt(t, s.store, count)
	proposeExemption(t, s, path, "expired", 2, http.StatusConflict)
	after := exemptionView(t, s)
	if after.Accreditation.State != "suspended" || before.FilingSignals[0] != after.FilingSignals[0] || scalarInt(t, s.store, count) != n {
		t.Fatal("refused expiry changed history, state or filing")
	}
	// The refused move stored no request, and the stored suspension stands.
	requireRows(t, s, "stored requests", 1, `SELECT count(*) FROM accreditation_status_request WHERE proposed_state='suspended' AND approved_by IS NOT NULL`)
	requireRows(t, s, "stored exemption", 1, `SELECT count(*) FROM accreditation_exemption WHERE state='suspended' AND suspended_at IS NOT NULL AND revision=2`)
	requireRows(t, s, "refusal history", 1, `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-maker-checker-a' AND reason='conflict'`)
}

func TestE10jIndependentApprovalAndDatedRestoration(t *testing.T) {
	t.Parallel()
	s, path := exemptBody(t)
	approve := proposeExemption(t, s, path, accreditationStateSuspend, 1, http.StatusOK)
	stale := proposeExemption(t, s, path, accreditationRevoked, 1, http.StatusOK)
	const first = `{"revision":1}`
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, approve, first, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, approve, first, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, "{}", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, `{"revision":2}`, ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, first, "approve-suspension"), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, first, "approve-suspension"), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, stale, `{"revision":2}`, ""), http.StatusConflict)
	for day, want := range map[string]string{"2026-03-31": "not_started", "2026-04-30": "active", "2026-05-01": "suspended", "2026-08-01": "expired"} {
		rec := s.request(t, tokenAuditorA, http.MethodGet, path+"/status?date="+day, "", "")
		assertStatus(t, rec, http.StatusOK)
		var got accreditationStatus
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.State != want || got.Revision != 2 {
			t.Fatalf("%s: %s, want %s at revision 2", day, rec.Body.String(), want)
		}
	}
	restore := proposeExemption(t, s, path, accreditationStateActive, 2, http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, restore, `{"revision":2}`, ""), http.StatusOK)
	v := exemptionView(t, s)
	if v.Accreditation.State != accreditationStateActive || v.Accreditation.SuspendedAt != nil || v.Accreditation.Revision != 3 || v.FilingSignals[0].State != FilingSignalSuppressed || v.FilingSignals[0].Exemption != v.Accreditation.Reference {
		t.Fatalf("restored %+v %+v", v.Accreditation, v.FilingSignals)
	}
	// Three requests were stored: the approved suspension, the stale revocation
	// that never got a decision, and the approved restoration. The replayed
	// approval wrote one history row.
	requireRows(t, s, "stored requests", 3, `SELECT count(*) FROM accreditation_status_request`)
	requireRows(t, s, "approved requests", 2, `SELECT count(*) FROM accreditation_status_request WHERE approved_by='principal-checker-a'`)
	requireRows(t, s, "unapproved stale revocation", 1, `SELECT count(*) FROM accreditation_status_request WHERE proposed_state='revoked' AND approved_by IS NULL`)
	requireRows(t, s, "suspension approval history", 1, `SELECT count(*) FROM history_record WHERE action='accreditation_status_approved' AND previous_state='active' AND next_state='suspended'`)
	requireRows(t, s, "restoration approval history", 1, `SELECT count(*) FROM history_record WHERE action='accreditation_status_approved' AND previous_state='suspended' AND next_state='active'`)
	requireRows(t, s, "stored filing signal", 1, `SELECT count(*) FROM filing_signal WHERE tax_type='income_tax' AND state='suppressed' AND exemption=$1`, v.Accreditation.Reference)
}

func TestE10jGuardedInputsAndAtomicFiling(t *testing.T) {
	t.Parallel()
	s, path := exemptBody(t)
	for token, status := range map[string]int{tokenOwner: http.StatusForbidden, tokenMakerB: http.StatusNotFound, tokenMakerA: http.StatusUnprocessableEntity} {
		assertStatus(t, s.request(t, token, http.MethodPost, path+statusRequestsPath, "{}", ""), status)
		assertStatus(t, s.request(t, token, http.MethodGet, path+"/status", "", ""), status)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, "/api/v1/accreditations/missing/status?date=2026-05-01", "", ""), http.StatusNotFound)
	approve := proposeExemption(t, s, path, accreditationRevoked, 1, http.StatusOK)
	renameTable(t, s, "filing_signal", "hidden_signals")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, `{"revision":1}`, ""), http.StatusInternalServerError)
	renameTable(t, s, "hidden_signals", "filing_signal")
	v := exemptionView(t, s)
	if v.Accreditation.Revision != 1 || v.Accreditation.State != accreditationStateActive || v.FilingSignals[0].State != FilingSignalSuppressed {
		t.Fatalf("approval did not roll back %+v", v)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, `{"revision":1}`, ""), http.StatusOK)
	rec := s.request(t, tokenMakerA, http.MethodGet, path+"/status?date=2026-08-01", "", "")
	assertStatus(t, rec, http.StatusOK)
	var got accreditationStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.State != accreditationRevoked {
		t.Fatalf("terminal state %s", rec.Body.String())
	}
	// The failed approval rolled back completely and the retry stored one
	// approval, one revocation in history and the restored filing signal.
	requireRows(t, s, "approved requests", 1, `SELECT count(*) FROM accreditation_status_request WHERE approved_by='principal-checker-a'`)
	requireRows(t, s, "revocation history", 1, `SELECT count(*) FROM history_record WHERE action='accreditation_status_approved' AND next_state='revoked'`)
	requireRows(t, s, "stored filing signal", 1, `SELECT count(*) FROM filing_signal WHERE tax_type='income_tax' AND state='active' AND exemption=''`)
	requireRows(t, s, "stored exemption", 1, `SELECT count(*) FROM accreditation_exemption WHERE state='revoked'`)
}

func TestE10jTransitionTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to         string
		renewal, allowed bool
	}{
		{"active", "suspended", false, true}, {"active", "revoked", false, true},
		{"suspended", "active", false, true}, {"suspended", "revoked", false, true},
		{"expired", "active", false, false}, {"expired", "active", true, true},
		{"withdrawn", "active", true, false}, {"revoked", "active", true, false},
		{"active", "active", false, false}, {"suspended", "expired", false, false},
	} {
		a := accreditationSnapshot{AccreditationView: AccreditationView{State: tc.from}}
		if (a.transition(tc.to, tc.renewal) == nil) != tc.allowed {
			t.Errorf("unexpected transition %+v", tc)
		}
	}
}
