package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func trustDeclarations() []map[string]any {
	return []map[string]any{
		{"role": "settlor", "full_name": "Synthetic Settlor", "identifier": "SET", "profit_percent": "25", "pep": true},
		{"role": "protector", "full_name": "Synthetic Protector", "identifier": "PRO", "effective_control": true},
		{"role": "beneficiary", "full_name": "Synthetic Beneficiary", "identifier": "BEN", "ownership_percent": "24.99"},
		{"role": "trustee", "full_name": "Synthetic Trustee", "identifier_absence_reason": "Pending issue"},
	}
}

func TestE7eSubmissionReportsEveryOwnershipDefect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, form string
		people     []map[string]any
		want       []string
	}{
		{"direct shares total 101", "company", []map[string]any{{"role": "shareholder", "full_name": "One", "ownership_percent": "50"}, {"role": "shareholder", "full_name": "Two", "ownership_percent": "51"}}, []string{"total_exceeds_limit", "public_officer", "/0/identifier", "/1/identifier"}},
		{"single partner", "partnership", []map[string]any{{"role": "partner", "full_name": "One", "identifier": "ONE"}}, []string{"partner", "/0/ownership_percent"}},
		{"trust refuses shareholder", "trust", []map[string]any{{"role": "shareholder", "full_name": "One"}, {"role": "director", "full_name": "Two"}}, []string{"/0/role", "/1/role", "trustee", "beneficiary"}},
		{"missing public officer", "company", []map[string]any{{"role": "senior_managing_official", "full_name": "One", "identifier": "ONE"}}, []string{"public_officer"}},
		{"empty company", "company", nil, []string{"public_officer", "shareholder"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			p := validOrganisation()
			p["legal_form"] = tc.form
			p["ownership"] = tc.people
			d := createDraft(t, s, tokenOwner, "organisation", "full", p)
			rec := submitDraft(t, s, tokenOwner, d.Reference, 1, "")
			assertStatus(t, rec, http.StatusUnprocessableEntity)
			for _, want := range tc.want {
				if !strings.Contains(rec.Body.String(), want) {
					t.Errorf("missing %s in %s", want, rec.Body)
				}
			}
		})
	}
}

func TestE7eTrustExportAndRefusalToEndLastTrusteeOrBeneficiary(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := e12aTrustProfile()
	p["company_number"] = "00001234"
	people := trustDeclarations()
	p["ownership"] = people
	app := e2cApproveOrg(t, s, p, nil)
	for _, i := range []int{3, 2} {
		people[i]["effective_end"] = "2030-01-01"
		d := e2cAmendment(t, s, p)
		rec := submitDraft(t, s, tokenOwner, d.Reference, 1, "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if !strings.Contains(rec.Body.String(), people[i]["role"].(string)) {
			t.Fatal(rec.Body)
		}
		delete(people[i], "effective_end")
	}
	rec := s.request(t, tokenAuditorA, http.MethodGet, "/api/v1/taxpayers/"+app.Taxpayer.TIN+"/ownership-export", "", "")
	assertStatus(t, rec, http.StatusOK)
	var export BODSExport
	if err := json.Unmarshal(rec.Body.Bytes(), &export); err != nil {
		t.Fatal(err)
	}
	if export.Version != "0.4" || export.OwnershipVer != 1 || len(export.Relationships) != 4 || !export.Persons[0].PEP {
		t.Fatal(rec.Body)
	}
	for i, r := range export.Relationships {
		if r.Role != people[i]["role"] || r.Qualified != (i < 2) {
			t.Fatal(rec.Body)
		}
	}
}

type e7eRoutingCase struct {
	name, check, state string
	tier               int
}

func TestE7eAmendmentRoutingAndProtectedRevisions(t *testing.T) {
	t.Parallel()
	for _, tc := range []e7eRoutingCase{
		{"director match", CheckOutcomePassed, StateCompleted, 2},
		{"director mismatch", CheckOutcomeFailed, StateSubmitted, 2},
		{"director inconclusive", CheckOutcomeUnavailable, StateHeld, 2},
		{"beneficial interest", CheckOutcomePassed, StateSubmitted, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e7eAssertAmendmentRouting(t, tc)
		})
	}
}

func e7eAssertAmendmentRouting(t *testing.T, tc e7eRoutingCase) {
	t.Helper()
	s := newTestServer(t)
	p := validOrganisation()
	app := e2cApproveOrg(t, s, p, nil)
	switch tc.check {
	case CheckOutcomeFailed:
		e2mForceReview(s)
	case CheckOutcomeUnavailable:
		s.svc.simulations[registryProvider] = simulation{fault: tc.check}
	}
	director := map[string]any{"role": "director", "full_name": "Synthetic Director", "identifier": "DIR", "pep": true}
	if tc.tier == 3 {
		director["voting_percent"] = "30"
	}
	p["ownership"] = append(p["ownership"].([]map[string]any), director)
	d := e2cAmendment(t, s, p)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(d.Reference), mustJSON(t, map[string]any{"revision": 1, "step_up_proof": "proof", "evidence_references": []string{"OWNERSHIP1"}}), "")
	assertStatus(t, rec, http.StatusOK)
	submitted := decodeApp(t, rec)
	if submitted.State != tc.state || submitted.TierRouting == nil || submitted.TierRouting.Tier != tc.tier {
		t.Fatalf("state %s route %+v", submitted.State, submitted.TierRouting)
	}
	if strings.Contains(rec.Body.String(), "Synthetic Director") || strings.Contains(rec.Body.String(), `"pep"`) {
		t.Fatal("protected declaration leaked")
	}
	if tc.state != StateCompleted {
		e7eApprovePendingAmendment(t, s, app.TaxpayerRef, d.Reference, tc.tier)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party=$1 AND profile ? 'ownership' AND profile::text NOT LIKE '%Synthetic Director%'`, app.Party); got != 2 {
		t.Fatalf("protected snapshots %d", got)
	}
	export := s.request(t, tokenAuditorA, http.MethodGet, "/api/v1/taxpayers/"+app.Taxpayer.TIN+"/ownership-export", "", "")
	assertStatus(t, export, http.StatusOK)
	if !strings.Contains(export.Body.String(), `"pep":true`) {
		t.Fatal(export.Body)
	}
}

func e7eApprovePendingAmendment(t *testing.T, s *testServer, taxpayer, reference string, tier int) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT count(*) FROM ownership_version WHERE taxpayer=$1`, taxpayer); got != 1 {
		t.Fatalf("pending version count %d", got)
	}
	if tier == 2 {
		assertStatus(t, e2mApproveWithEvidence(t, s, tokenCheckerA, reference, nil), http.StatusUnprocessableEntity)
	}
	assertStatus(t, e2mApproveWithEvidence(t, s, tokenCheckerA, reference, []string{e2mReviewEvidence}), http.StatusOK)
}

func TestE7eReplacementMustCoverExclusiveEndWithoutGap(t *testing.T) {
	t.Parallel()
	rule := e2cPack(t).OwnershipByForm["trust"]
	people := []OwnershipParty{
		{Role: "trustee", FullName: "Outgoing", Identifier: "OLD", EffectiveEnd: "2027-01-01"},
		{Role: "trustee", FullName: "Incoming", Identifier: "NEW", EffectiveStart: "2027-01-01"},
		{Role: "beneficiary", FullName: "Recipient", Identifier: "BEN"},
	}
	if issues := checkApplicationPeople(people, rule, "2026-01-01"); len(issues) != 0 {
		t.Fatal(issues)
	}
	people[1].EffectiveStart = "2027-01-02"
	if issues := checkApplicationPeople(people, rule, "2026-01-01"); len(issues) != 1 || !strings.Contains(issues[0].Detail, "trustee") {
		t.Fatal(issues)
	}
}

func TestE7ePartnerIdentityAndIndependentShareTotals(t *testing.T) {
	t.Parallel()
	rule := e2cPack(t).OwnershipByForm["partnership"]
	people := []OwnershipParty{
		{Role: "partner", FullName: "First", Identifier: "A", OwnershipPercent: "60", ProfitPercent: "40", VotingPercent: "50"},
		{Role: "partner", FullName: "Second", Identifier: "B", OwnershipPercent: "40", ProfitPercent: "60", VotingPercent: "50"},
	}
	if issues := checkApplicationPeople(people, rule, "2026-01-01"); len(issues) != 0 {
		t.Fatal(issues)
	}
	people[1].Identifier = "A"
	people[1].ProfitPercent = "60.01"
	people[1].VotingPercent = "50.01"
	issues := checkApplicationPeople(people, rule, "2026-01-01")
	if len(issues) != 3 || issues[0].Reason != "duplicate" || issues[1].Reason != reasonTotalExceeds || issues[2].Reason != reasonTotalExceeds {
		t.Fatal(issues)
	}
}
