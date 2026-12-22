package registration

import (
	"net/http"
	"testing"
)

func e7aBranch(index int) map[string]any {
	district := "DIST-A"
	if index%2 == 1 {
		district = "DIST-B"
	}
	return map[string]any{
		"reference":    "BR" + branchOrdinal(index),
		"name":         "Outlet " + branchOrdinal(index),
		"opening_date": "2025-03-01",
		"main":         index == 0,
		"address": map[string]any{
			"use":         "physical",
			"first_line":  branchFirstLine(index),
			"locality":    "Town",
			"region":      "NORTH",
			"postal_code": "12345",
			"country":     "HOME",
		},
		"district":       district,
		"location":       "Outlet " + branchOrdinal(index),
		"activity":       "Retail " + branchOrdinal(index),
		"contact":        map[string]any{"email": "outlet@example.test", "phone": "+12345678"},
		"type_reference": "vat",
	}
}

func branchFirstLine(index int) string {
	return branchOrdinal(index) + " Outlet Road"
}

func branchOrdinal(index int) string {
	digits := ""
	n := index + 1
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

func e7aCompanyProfile() map[string]any {
	profile := validOrganisation()
	branches := make([]any, 0, 25)
	for i := 0; i < 25; i++ {
		branches = append(branches, e7aBranch(i))
	}
	profile["branches"] = branches
	profile["trading_names"] = []any{"Exco Wholesale", "Exco Retail"}
	return profile
}

func e7aApproveCompany(t *testing.T, s *testServer) Application {
	t.Helper()
	return approveBranchCompany(t, s, e7aCompanyProfile())
}

func approveBranchCompany(t *testing.T, s *testServer, profile map[string]any) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	verifiedTurnoverProof(t, s, draft.Reference)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func TestE7aCase1CompanyWith25OutletsReadableUnderOneTIN(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e7aApproveCompany(t, s)
	if approved.Taxpayer == nil || approved.Taxpayer.TIN == "" {
		t.Fatalf("approved company taxpayer = %+v", approved.Taxpayer)
	}
	tin := approved.Taxpayer.TIN

	proposed := e7aCompanyProfile()
	proposed["branches"].([]any)[0].(map[string]any)["activity"] = "Wholesale"
	e7aApproveAmendment(t, s, proposed, approved.Party)

	rec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/"+tin, "", "")
	assertStatus(t, rec, http.StatusOK)
	view := decodeView(t, rec)
	if view.Revision != 2 || len(view.Profile.Branches) != 25 {
		t.Fatalf("readable branches under TIN = revision %d count %d, want revision 2 count 25",
			view.Revision, len(view.Profile.Branches))
	}
	if view.Taxpayer.TIN != tin {
		t.Fatalf("read TIN = %q, want %q", view.Taxpayer.TIN, tin)
	}
	addresses := make(map[string]bool)
	activities := make(map[string]bool)
	for _, branch := range view.Profile.Branches {
		if branch.Address == nil || branch.Address.FirstLine == nil || branch.Activity == nil {
			t.Fatalf("incomplete branch = %+v", branch)
		}
		addresses[*branch.Address.FirstLine] = true
		activities[*branch.Activity] = true
	}
	if !activities["Wholesale"] {
		t.Fatal("amended branch activity missing")
	}
	if len(addresses) != 25 || len(activities) != 25 {
		t.Fatalf("distinct branch addresses/activities = %d/%d, want 25/25", len(addresses), len(activities))
	}
	if got := scalarString(t, s.store,
		`SELECT profile->'branches'->24->'address'->>'first_line'
		 FROM party_profile_version WHERE party = $1 AND revision = 2`, approved.Party); got != "25 Outlet Road" {
		t.Fatalf("stored 25th branch address = %q, want 25 Outlet Road", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer WHERE tin = $1 AND party = $2`, tin, approved.Party); got != 1 {
		t.Fatalf("taxpayer rows under one TIN = %d, want 1", got)
	}
}

func e7aApproveAmendment(t *testing.T, s *testServer, proposed map[string]any, partyRef string) {
	t.Helper()
	// Exercise the independent review path for branch amendments.
	e2mForceReview(s)
	draft := createDraft(t, s, tokenOwner, "organisation", PurposeProfileAmendment, proposed)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(draft.Reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{"EVIDENCE12345"},
	}), "")
	assertStatus(t, rec, http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference),
		reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	approved := decodeApp(t, approveRec)
	if approved.State != StateCompleted || approved.Party != partyRef {
		t.Fatalf("approved amendment = state %q party %q, want completed/%q",
			approved.State, approved.Party, partyRef)
	}
}

func e7aSoleTraderProfile(names []any) map[string]any {
	profile := withAddress(individualWith("000000021", "Ada", "Lovelace"), "1 Main St")
	profile["subtype"] = "sole_proprietor"
	profile["trading_names"] = names
	return profile
}

func e7aApproveSoleTrader(t *testing.T, s *testServer, profile map[string]any) Application {
	t.Helper()
	s.addCivilRecord("000000021", "Ada Lovelace")
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func e7aApproveSoleTraderAmendment(t *testing.T, s *testServer, proposed map[string]any, partyRef string) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", PurposeProfileAmendment, proposed)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(draft.Reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{"EVIDENCE12345"},
	}), "")
	assertStatus(t, rec, http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference),
		reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	approved := decodeApp(t, approveRec)
	if approved.State != StateCompleted || approved.Party != partyRef {
		t.Fatalf("approved sole trader amendment = state %q party %q, want completed/%q",
			approved.State, approved.Party, partyRef)
	}
	return approved
}

func TestE7aCase2SoleTraderSecondAliasResolvesToSameParty(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e7aApproveSoleTrader(t, s, e7aSoleTraderProfile([]any{"Ada Consulting"}))
	if approved.Taxpayer == nil {
		t.Fatalf("approved sole trader has no taxpayer: %+v", approved)
	}
	tin := approved.Taxpayer.TIN

	e7aApproveSoleTraderAmendment(t, s, e7aSoleTraderProfile([]any{"Ada Consulting", "Lovelace Advisory"}),
		approved.Party)

	own := s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", "")
	assertStatus(t, own, http.StatusOK)
	view := decodeView(t, own)
	if view.Party != approved.Party || view.Taxpayer.TIN != tin {
		t.Fatalf("owner profile party/TIN = %q/%q, want %q/%q",
			view.Party, view.Taxpayer.TIN, approved.Party, tin)
	}
	if len(view.Profile.TradingNames) != 2 ||
		view.Profile.TradingNames[0] != "Ada Consulting" ||
		view.Profile.TradingNames[1] != "Lovelace Advisory" {
		t.Fatalf("current trading names = %v, want both aliases", view.Profile.TradingNames)
	}

	lookup := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/"+tin, "", "")
	assertStatus(t, lookup, http.StatusOK)
	looked := decodeView(t, lookup)
	if looked.Party != approved.Party || len(looked.Profile.TradingNames) != 2 {
		t.Fatalf("lookup under TIN = party %q aliases %v", looked.Party, looked.Profile.TradingNames)
	}

	if got := scalarString(t, s.store,
		`SELECT jsonb_array_length(profile->'trading_names')
		 FROM party_profile_version WHERE party = $1 AND revision = 1`, approved.Party); got != "1" {
		t.Fatalf("prior revision alias count = %s, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer WHERE party = $1 AND tin = $2`, approved.Party, tin); got != 1 {
		t.Fatalf("taxpayer rows for same party TIN = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party WHERE reference = $1`, approved.Party); got != 1 {
		t.Fatalf("party rows = %d, want 1", got)
	}
}
