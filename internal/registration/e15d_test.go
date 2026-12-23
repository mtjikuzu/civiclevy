package registration

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func companyRule(kinds ...string) countrypack.EvidenceRule {
	return countrypack.EvidenceRule{Action: "registration", LegalForm: "company", Channel: "self_service", Kinds: kinds, Mandatory: new(true)}
}

func setCompanyCatalogue(s *testServer) {
	optional := companyRule("CLEARANCELETTER")
	optional.Mandatory = new(false)
	s.pack.Evidence.Catalogues = []countrypack.EvidenceCatalogue{{Version: "1.9", Entries: []countrypack.EvidenceRule{companyRule("INCORPORATION"), optional}}}
}

func readChecklist(t *testing.T, s *testServer, ref string) *EvidenceChecklist {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
	assertStatus(t, rec, 200)
	c := decodeApp(t, rec).EvidenceChecklist
	if c == nil {
		t.Fatal("missing checklist")
	}
	return c
}

func TestE15dCompanyOptionalClearanceAndFrozenRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	setCompanyCatalogue(s)
	draft := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation())
	uploadProof(t, s, tokenOwner, draft.Reference, 1, "INCORPORATION", samplePDF)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, 200)
	got := decodeApp(t, rec).EvidenceChecklist
	if got == nil || got.Version != "1.9" || len(got.Items) != 2 || !got.Items[0].Satisfied || got.Items[1].Satisfied || len(got.Missing) != 0 {
		t.Fatalf("submission checklist %+v", got)
	}
	t.Run("publication of 1.10 leaves 1.9 in force", func(t *testing.T) {
		s.pack.Evidence.Catalogues = append(s.pack.Evidence.Catalogues, countrypack.EvidenceCatalogue{Version: "1.10", Entries: []countrypack.EvidenceRule{companyRule("NEWPROOF")}})
		if again := readChecklist(t, s, draft.Reference); !reflect.DeepEqual(again, got) {
			t.Fatalf("changed checklist %+v", again)
		}
		// The frozen snapshot is one stored row with both entries, it is immutable, and the submission is in history.
		wantRows(t, "frozen catalogue", scalarInt(t, s.store, `SELECT count(*) FROM submission_evidence_catalogue WHERE target = $1 AND revision = 1 AND version = '1.9' AND jsonb_array_length(requirements) = 2`, draft.Reference), 1)
		if _, err := s.store.Exec(t.Context(), `UPDATE submission_evidence_catalogue SET version = '1.10' WHERE target = $1`, draft.Reference); err == nil {
			t.Fatal("frozen catalogue was mutable")
		}
		wantRows(t, "frozen catalogue after update attempt", scalarInt(t, s.store, `SELECT count(*) FROM submission_evidence_catalogue WHERE target = $1 AND version = '1.9'`, draft.Reference), 1)
		wantRows(t, "submission history", historyRows(t, s, draft.Reference, "application_submitted"), 1)
	})
}

func TestE15dNameChangeNeedsAmendedConstitution(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2gApproveCompany(t, s, validOrganisation())
	profile := validOrganisation()
	profile["registered_name"] = "Renamed Holdings Ltd"
	draft := createDraft(t, s, tokenOwner, "organisation", PurposeProfileAmendment, profile)
	rules := []countrypack.EvidenceRule{companyRule("RESOLUTION"), companyRule("AMENDEDCONSTITUTION")}
	for i := range rules {
		rules[i].Action = "profile_change"
		rules[i].FieldPath = "/profile/registered_name"
	}
	s.pack.Evidence.Catalogues = []countrypack.EvidenceCatalogue{{Version: "1.9", Entries: rules}}
	uploadProof(t, s, tokenOwner, draft.Reference, 1, "RESOLUTION", samplePDF)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, 422)
	if !strings.Contains(rec.Body.String(), "AMENDEDCONSTITUTION") || strings.Contains(rec.Body.String(), "RESOLUTION") {
		t.Fatal(rec.Body.String())
	}
	// The refusal is audited; nothing was frozen and the amendment was not submitted.
	wantRows(t, "refusal audit", auditRows(t, s, draft.Reference, "refusal", "failed"), 1)
	wantRows(t, "frozen catalogue", scalarInt(t, s.store, `SELECT count(*) FROM submission_evidence_catalogue WHERE target = $1`, draft.Reference), 0)
	wantRows(t, "submission history", historyRows(t, s, draft.Reference, "application_submitted"), 0)
}

func TestE15dChecklistMatchesSubmission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	setCompanyCatalogue(s)
	draft := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation())
	checklist := readChecklist(t, s, draft.Reference)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, 422)
	var problem struct{ Errors issueList }
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if len(checklist.Missing) != 1 || !reflect.DeepEqual(checklist.Missing, problem.Errors) || strings.Contains(rec.Body.String(), "CLEARANCELETTER") {
		t.Fatalf("%+v vs %s", checklist, rec.Body)
	}
	s.pack.Evidence.Catalogues = nil
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), 422)
	// Both refusals (missing item, then unreadable catalogue) are audited and nothing was frozen or submitted.
	wantRows(t, "refusal audits", auditRows(t, s, draft.Reference, "refusal", "failed"), 2)
	wantRows(t, "frozen catalogue", scalarInt(t, s.store, `SELECT count(*) FROM submission_evidence_catalogue WHERE target = $1`, draft.Reference), 0)
	wantRows(t, "submission history", historyRows(t, s, draft.Reference, "application_submitted"), 0)
}

func TestE15dBankReplacementAndAlternatives(t *testing.T) {
	t.Parallel()
	app := Application{Purpose: PurposeProfileAmendment, Kind: "individual", Source: "self_service", priorProfile: &party.Profile{BankReference: new("OLD")}, Profile: party.Profile{BankReference: new("NEW")}}
	c, err := applicationEvidenceContext(app)
	if err != nil {
		t.Fatal(err)
	}
	r := countrypack.EvidenceRule{Action: "bank_change", Account: "removed_account", PartyKind: "individual", Channel: "self_service", Kinds: []string{"OLDBANKLETTER", "CLOSUREPROOF"}, Mandatory: new(true)}
	if !c.matches(r) {
		t.Fatal("missing removal")
	}
	n := r
	n.Account = "new_account"
	n.Kinds = []string{"NEWBANKLETTER"}
	if !c.matches(n) {
		t.Fatal("missing addition")
	}
	cat := countrypack.EvidenceCatalogue{Version: "1.0", Entries: []countrypack.EvidenceRule{r, n}}
	got := checklist(cat, func(k string) bool { return k == "CLOSUREPROOF" })
	if !got.Items[0].Satisfied || len(got.Missing) != 1 {
		t.Fatal(got)
	}
	app.Profile.BankReference = nil
	c, err = applicationEvidenceContext(app)
	if err != nil || !c.matches(r) || c.matches(n) {
		t.Fatal(c, err)
	}
	app.priorProfile = nil
	if _, err := applicationEvidenceContext(app); err == nil {
		t.Fatal("missing approved profile")
	}
}

func TestE15dClosureRequiresMatchingEvidence(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000927", "Lea", "Lake")
	s := fx.s
	rule := countrypack.EvidenceRule{PartyKind: "individual", Channel: "self_service", Action: "closure", Ground: "closure", TaxType: "vat", Kinds: []string{"closure_evidence"}, Mandatory: new(true)}
	s.pack.Evidence.Catalogues = []countrypack.EvidenceCatalogue{{Version: "1.9", Entries: []countrypack.EvidenceRule{rule}}}
	rec := s.request(t, tokenOwner, http.MethodPost, ownerClosurePath(fx), ownerProposalBody, "")
	assertStatus(t, rec, 422)
	if !strings.Contains(rec.Body.String(), "closure_evidence") {
		t.Fatal(rec.Body)
	}
	rule.Mandatory = new(false)
	s.pack.Evidence.Catalogues[0].Entries[0] = rule
	ref := proposeOwnerClosure(t, fx)
	if scalarInt(t, s.store, `SELECT count(*) FROM submission_evidence_catalogue WHERE target=$1 AND version='1.9'`, ref) != 1 {
		t.Fatal("missing closure snapshot")
	}
}

func TestE15dLaterTaxApplication(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin := e7bApproveOrganisation(t, s, validOrganisation()).Taxpayer.TIN
	rule := companyRule("INCOMEPROOF")
	rule.Action = "type_application"
	rule.TaxType = "income_tax"
	s.pack.Evidence.Catalogues = []countrypack.EvidenceCatalogue{{Version: "1.9", Entries: []countrypack.EvidenceRule{rule}}}
	body := requestTaxTypesBody(t, []any{map[string]any{"type": "income_tax"}})
	rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), body, "")
	assertStatus(t, rec, 422)
	if !strings.Contains(rec.Body.String(), "INCOMEPROOF") {
		t.Fatal(rec.Body)
	}
	wantRows(t, "registrations after refusal", scalarInt(t, s.store, `SELECT count(*) FROM type_registration`), 0)
	s.pack.Evidence.Catalogues[0].Entries[0].TaxType = "vat"
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), body, ""), 200)
	wantRows(t, "registrations after acceptance", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE state = 'pending' AND type = 'income_tax'`), 1)
	wantRows(t, "requested history", scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = 'type_registration_requested'`), 1)
}
