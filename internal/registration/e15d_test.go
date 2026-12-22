package registration

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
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
}

func TestE15dChecklistMatchesSubmission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	setCompanyCatalogue(s)
	draft := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation())
	checklist := readChecklist(t, s, draft.Reference)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, 422)
	if len(checklist.Missing) != 1 || !strings.Contains(rec.Body.String(), checklist.Missing[0].Detail) || strings.Contains(rec.Body.String(), "CLEARANCELETTER") {
		t.Fatalf("%+v vs %s", checklist, rec.Body)
	}
	s.pack.Evidence.Catalogues = nil
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), 422)
}
