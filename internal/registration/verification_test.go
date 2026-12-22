package registration

import (
	"net/http"
	"testing"
)

func assertVerification(t *testing.T, s *testServer, app Application, state, person, org, account string) {
	t.Helper()
	if app.State != state || (len(app.Holds) == 0) != (state == StateSubmitted) {
		t.Fatalf("state %s, holds %v; want %s", app.State, app.Holds, state)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference=$1`, app.Reference); got != state {
		t.Fatalf("stored state %s, want %s", got, state)
	}
	const records = ` FROM history_record WHERE target=$1 AND target_revision=$2 AND action='registration_verification' AND purpose IN ('civil', 'company', 'bank')`
	if n := scalarInt(t, s.store, `SELECT count(*)`+records, app.Reference, app.Revision); n != 3 {
		t.Fatalf("got %d check outcomes, want 3", n)
	}
	for check, want := range map[string]string{"civil": person, "company": org, "bank": account} {
		if got := scalarString(t, s.store, `SELECT outcome`+records+` AND purpose=$3`, app.Reference, app.Revision, check); got != want {
			t.Errorf("%s outcome %q, want %q", check, got, want)
		}
	}
}

func TestConversionBankVerification(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	pass := marchPass(t, s, useMutableClock(t, s))
	profile := validIndividual()
	profile["bank_reference"] = "BANK00000002"
	rec := s.request(t, tokenOwner, http.MethodPost, conversionPath(pass), conversionBody(t, 1, profile), "")
	assertStatus(t, rec, http.StatusOK)
	assertVerification(t, s, decodeApp(t, rec), StateHeld, passed, inapplicable, failed)
}

func TestResolutionCannotClearBlockedVerification(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	completeSubmittedIndividual(t, s)
	s.pack.Grants[2].Enabled = false
	draft := createDraft(t, s, tokenOther, "individual", purposeFull, individualWith("000000002", "Ada", "Lovelace"))
	rec := submitDraft(t, s, tokenOther, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	assertVerification(t, s, decodeApp(t, rec), StateHeld, passed, inapplicable, blocked)
	s.pack.Grants[2].Enabled = true
	path := "/api/v1/registrations/" + draft.Reference
	view := decodeApp(t, s.request(t, tokenCheckerA, http.MethodGet, path, "", ""))
	if len(view.Candidates) != 1 {
		t.Fatalf("candidates: %v", view.Candidates)
	}
	resolve := path + "/candidates/" + view.Candidates[0].CandidateReference + "/resolve"
	rec = s.request(t, tokenCheckerA, http.MethodPost, resolve, `{"revision":1,"resolution":"distinct","reason":"different document"}`, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	assertVerification(t, s, app, StateHeld, passed, inapplicable, blocked)
	if len(app.Holds) != 1 || app.Holds[0] != "bank_verification_pending" {
		t.Fatalf("holds: %v", app.Holds)
	}
}

func TestVerification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind                  string
		change                      func(map[string]any)
		state, person, org, account string
	}{
		{"person and account", "individual", nil, StateSubmitted, passed, inapplicable, passed},
		{"company and account", "organisation", nil, StateSubmitted, inapplicable, passed, passed},
		{"missing account", "individual", func(p map[string]any) { delete(p, "bank_reference"); p["expected_refund"] = "1.00" }, StateHeld, passed, inapplicable, missingEvidence},
		{"different holder", "individual", func(p map[string]any) { p["bank_reference"] = "BANK00000002" }, StateHeld, passed, inapplicable, failed},
		{"company only", "organisation", func(p map[string]any) { delete(p, "bank_reference") }, StateHeld, inapplicable, passed, missingEvidence},
		{"inactive company", "organisation", func(p map[string]any) { p["company_number"] = "00001235" }, StateHeld, inapplicable, failed, passed},
		{"holder only", "individual", func(p map[string]any) { p["family_name"] = "Different" }, StateHeld, failed, inapplicable, passed},
		{"other holders proof", "individual", func(p map[string]any) {
			p["bank_reference"] = "BANK00000002"
			p["evidence"] = map[string]any{"reference": "OTHER12345"}
		}, StateHeld, failed, inapplicable, passed},
		{"missing proof", "individual", func(p map[string]any) { delete(p, "evidence") }, StateHeld, missingEvidence, inapplicable, missingEvidence},
		{"missing document", "individual", func(p map[string]any) { delete(p, "identity") }, StateHeld, missingEvidence, inapplicable, passed},
		{"missing company number", "organisation", func(p map[string]any) { delete(p, "company_number") }, StateHeld, inapplicable, missingEvidence, passed},
		{"missing company date", "organisation", func(p map[string]any) { delete(p, "incorporation_date") }, StateHeld, inapplicable, missingEvidence, passed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			p := validIndividual()
			if tc.kind == "organisation" {
				p = validOrganisation()
			}
			if tc.change != nil {
				tc.change(p)
			}
			draft := createDraft(t, s, tokenOwner, tc.kind, purposeFull, p)
			rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
			assertStatus(t, rec, http.StatusOK)
			app := decodeApp(t, rec)
			assertVerification(t, s, app, tc.state, tc.person, tc.org, tc.account)
			if tc.state == StateHeld {
				assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), ""), http.StatusConflict)
			}
		})
	}
}

func TestLightVerificationWithoutBank(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, state, outcome string }{
		{"match", StateSubmitted, passed}, {"mismatch", StateHeld, failed}, {"withheld", StateHeld, blocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			req := lightEntry()
			switch tc.outcome {
			case failed:
				req["profile"].(map[string]any)["birth_date"] = "1991-01-01"
			case blocked:
				s.pack.Grants[0].Enabled = false
			}
			rec := s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, req), "")
			assertStatus(t, rec, http.StatusOK)
			app := decodeApp(t, rec)
			assertVerification(t, s, app, tc.state, tc.outcome, inapplicable, inapplicable)
			if tc.state == StateSubmitted {
				assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), ""), http.StatusOK)
			}
			if n := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action='exchange_dispatch'`); n != 1 {
				t.Fatalf("dispatches: %d", n)
			}
		})
	}
}

func TestBlockedBankHoldsAmendment(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approveIndividual(t, s)
	delete(s.svc.simulations, bank)
	draft := createAmendment(t, s, withAddress(validIndividual(), "2 New Road"))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	assertVerification(t, s, decodeApp(t, rec), StateHeld, passed, inapplicable, blocked)
}
