package registration

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func controlCompany(t *testing.T, s *testServer, number, name string, director bool) map[string]any {
	t.Helper()
	acceptNewCompany(t, s, number, name, "2020-01-01")
	p := withAddress(e12bOrgProfile(number, name), map[string]string{"00001234": "1 Main St", "00004321": "2 Other Road", "00001239": "3 North Road"}[number])
	p["trading_name"] = name
	phone := map[string]string{"00001234": "+12345678", "00004321": "+12345679", "00001239": "+19876543"}[number]
	p["contact"] = map[string]any{"email": "office" + number + "@example.test", "phone": phone}
	p["bank_reference"] = "BANK" + number
	allowBankTokenForProof(t, s, "BANK"+number, "COMPANY12345")
	people := []OwnershipParty{{Role: "senior_managing_official", FullName: "Example Manager", Identifier: "M" + number}, {Role: "public_officer", FullName: "Example Officer", Identifier: "P" + number}}
	if director {
		people = append(people, OwnershipParty{Role: "director", FullName: "Example Director", Identifier: "SHARED01"})
	}
	p["ownership"] = people
	provider := s.svc.simulations[ownershipProvider]
	provider.match = func(fields map[string]string) bool { return matchesDeclaration(fields[fieldOwnershipDigest], people) }
	s.svc.simulations[ownershipProvider] = provider
	return p
}

func submitControlCompany(t *testing.T, s *testServer) string {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "organisation", "full", controlCompany(t, s, "00001239", "River Fisheries", true))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateSubmitted || strings.Contains(rec.Body.String(), "review_signals") {
		t.Fatalf("submission state %s holds %v or exposed signals", app.State, app.Holds)
	}
	return draft.Reference
}

func assertDirectorSignal(t *testing.T, s *testServer, ref string, parties ...string) {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
	assertStatus(t, rec, http.StatusOK)
	signals := decodeApp(t, rec).ReviewSignals
	if len(parties) == 0 && len(signals) == 0 {
		return
	}
	if len(signals) != 1 || signals[0].SignalType != "shared_control" || signals[0].Severity != "advisory" || strings.Contains(rec.Body.String(), "SHARED01") {
		t.Fatalf("expected one protected advisory, got %+v", signals)
	}
	var got []string
	for _, related := range signals[0].RelatedParties {
		if !slices.Equal(related.Roles, []string{"director"}) {
			t.Fatalf("roles %v", related.Roles)
		}
		got = append(got, related.Party)
	}
	slices.Sort(parties)
	if !slices.Equal(got, parties) {
		t.Fatalf("related %v want %v", got, parties)
	}
}

func TestE15cSharedDirectorListsTwoPartiesAndAllowsApproval(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	a := approveNewProfile(t, s, "organisation", controlCompany(t, s, "00001234", "Amber Textiles", true))
	b := approveNewProfile(t, s, "organisation", controlCompany(t, s, "00004321", "Quartz Mining", true))
	ref := submitControlCompany(t, s)
	assertDirectorSignal(t, s, ref, a.Party, b.Party)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if decodeApp(t, rec).TaxpayerRef == "" {
		t.Fatal("missing taxpayer")
	}
	assertDirectorSignal(t, s, ref, a.Party, b.Party)
	// Stored advisory: one non-blocking signal row listing both related parties and never the identity key;
	// no hold was recorded, approval is in history, and both reviewer reads are audited.
	wantRows(t, "stored advisory signal", scalarInt(t, s.store, `SELECT count(*) FROM risk_signal WHERE application = $1 AND application_revision = 1 AND signal_type = 'shared_control' AND severity = 'advisory' AND jsonb_array_length(related_parties) = 2 AND related_parties::text NOT LIKE '%SHARED01%'`, ref), 1)
	wantRows(t, "held history", historyRows(t, s, ref, "application_held"), 0)
	wantRows(t, "approved history", historyRows(t, s, ref, "application_approved"), 1)
	wantRows(t, "reviewer read audits", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE target = $1 AND action = 'protected_read' AND reason = 'registration_read' AND actor = 'principal-checker-a'`, ref), 2)
}

func TestE15cRemovingDirectorPreservesEarlierRevisionSignal(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	a := approveNewProfile(t, s, "organisation", controlCompany(t, s, "00001234", "Amber Textiles", true))
	ref := submitControlCompany(t, s)
	assertDirectorSignal(t, s, ref, a.Party)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "correct director"), ""), http.StatusOK)
	profile := controlCompany(t, s, "00001239", "River Fisheries", false)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(ref), mustJSON(t, map[string]any{"revision": 1, "profile": profile}), ""), http.StatusOK)
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 2, ""), http.StatusOK)
	assertDirectorSignal(t, s, ref)
	if got := scalarInt(t, s.store, `SELECT application_revision FROM risk_signal WHERE application=$1 AND signal_type='shared_control'`, ref); got != 1 {
		t.Fatalf("history revision %d", got)
	}
	// Stored history: one signal row only (revision 1, kept), none for the corrected revision; the return
	// and the second submission are both recorded and no hold was raised.
	wantRows(t, "signal rows", scalarInt(t, s.store, `SELECT count(*) FROM risk_signal WHERE application = $1 AND signal_type = 'shared_control'`, ref), 1)
	wantRows(t, "return history", historyRows(t, s, ref, "application_returned"), 1)
	wantRows(t, "submission history", historyRows(t, s, ref, "application_submitted"), 2)
	wantRows(t, "held history", historyRows(t, s, ref, "application_held"), 0)
}

func TestE15cApprovalRechecksCurrentControl(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := submitControlCompany(t, s)
	assertDirectorSignal(t, s, ref)
	other := createDraft(t, s, tokenOther, "organisation", "full", controlCompany(t, s, "00001234", "Amber Textiles", true))
	assertStatus(t, submitDraft(t, s, tokenOther, other.Reference, 1, ""), http.StatusOK)
	approved := s.request(t, tokenCheckerA, http.MethodPost, approvePath(other.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approved, http.StatusOK)
	a := decodeApp(t, approved)
	controlCompany(t, s, "00001239", "River Fisheries", true)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	assertDirectorSignal(t, s, ref, a.Party)
	for _, token := range []string{tokenOwner, tokenCheckerB} {
		read := s.request(t, token, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
		if strings.Contains(read.Body.String(), "review_signals") || strings.Contains(read.Body.String(), a.Party) {
			t.Fatal("unscoped read revealed control")
		}
	}
}

func TestE15cActiveMandateMatchesRepresentativeIdentity(t *testing.T) {
	t.Parallel()
	f := e8bNewFixture(t, nil)
	mandate := f.offer(t)
	f.accept(t, mandate)
	roles := sharedRoles{}
	if err := matchMandates(t.Context(), f.s.store, "", []string{"000000009"}, f.mc.Now(), roles); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(roles[f.client.Party], []string{mandate.Kind}) {
		t.Fatalf("roles %v", roles)
	}
}

func TestE15cWalkInRepresentativeAndBankSignals(t *testing.T) {
	t.Parallel()
	f := bankClient(t, true)
	s := f.testServer
	p := withAddress(controlCompany(t, s, "00004321", "Quartz Mining", true), "1 Main St")
	people := p["ownership"].([]OwnershipParty)
	people[2].Identifier = "000000009"
	p["bank_reference"] = e2fWalkInBankToken
	allowBankTokenForProof(t, s, e2fWalkInBankToken, "COMPANY12345")
	company := approveNewProfile(t, s, "organisation", p)
	allowBankTokenForProof(t, s, e2fWalkInBankToken, "PROOF12345")
	ref := f.captureBank(t, true, http.StatusCreated)
	assertStatus(t, f.request(t, tokenMakerA, http.MethodPost, submitPath(ref), bankSubmitBody(t, f.mandate.Reference), ""), http.StatusOK)
	read := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
	assertStatus(t, read, http.StatusOK)
	signals := decodeApp(t, read).ReviewSignals
	if len(signals) != 3 || signals[2].SignalType != addressSignal || signals[0].SignalType != riskSignalSharedBankType || signals[1].SignalType != "shared_control" || len(signals[1].RelatedParties) != 1 || signals[1].RelatedParties[0].Party != company.Party {
		t.Fatalf("signals %+v", signals)
	}
}

func TestE15cControlRequiresAnActiveIdentifiedPerson(t *testing.T) {
	t.Parallel()
	const day = "2026-01-01"
	for _, tc := range []struct {
		p    OwnershipParty
		want bool
	}{
		{OwnershipParty{Role: "trustee", Identifier: "T"}, true},
		{OwnershipParty{Role: "trustee", IdentifierAbsenceReason: "Pending"}, false},
		{OwnershipParty{Role: "director", Identifier: "D", EffectiveEnd: day}, false},
		{OwnershipParty{Role: "representative", Identifier: "R", EffectiveStart: day}, true},
		{OwnershipParty{Role: "shareholder", Identifier: "S", VotingPercent: "24.99"}, false},
		{OwnershipParty{Role: "shareholder", Identifier: "S", VotingPercent: "25"}, true},
		{OwnershipParty{Role: "beneficiary", Identifier: "B", EffectiveControl: true}, true},
	} {
		if controlRole(tc.p, 25, day) != tc.want {
			t.Errorf("unexpected control for %s, want %t", tc.p.Role, tc.want)
		}
	}
}
