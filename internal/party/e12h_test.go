package party

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestE12hRepeatedSecondarySectorRefused(t *testing.T) {
	t.Parallel()
	assertValidationCase(t, newTestServer(t), validationCase{
		name: "repeated secondary", kind: kindOrganisation,
		mutate:  func(p map[string]any) { p["secondary_sectors"] = []string{"6201", "6201"} },
		pointer: "/profile/secondary_sectors/1", reason: "duplicate",
	})
}

func TestE12hSecondaryMatchingPrimaryKeepsSavedRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	draft := createDraft(t, s, tokenOwner, kindIndividual, purposeFull, profile)
	path := "/api/v1/parties/drafts/" + draft.Reference
	profile["secondary_sectors"] = []string{"6201"}
	rec := s.request(t, tokenOwner, http.MethodPut, path, reviseBody(t, draft.Revision, profile), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/secondary_sectors/0")
	if !ok || issue.Reason != "duplicate" {
		t.Errorf("expected a primary sector conflict, got %s", rec.Body.String())
	}
	read := s.request(t, tokenOwner, http.MethodGet, path, "", "")
	assertStatus(t, read, http.StatusOK)
	saved := decodeDraft(t, read)
	if saved.Revision != draft.Revision || !reflect.DeepEqual(saved.Profile, draft.Profile) {
		t.Fatal("rejected update changed the saved profile or revision")
	}
}

func TestE12hSecondarySectorMustBeEnabled(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)
	profile := Profile{SecondarySectors: []string{"", "0111"}}
	issues := ValidateProfile(kindIndividual, purposeFull, &profile, pack, e12aToday)
	if !e12aHasIssue(issues, "/profile/secondary_sectors/0", "blank") || !e12aHasIssue(issues, "/profile/secondary_sectors/1", "unknown_code") {
		t.Fatalf("unexpected sector issues: %+v", issues)
	}
}

func TestE12hAmendmentPreservesSectorOrderAndPrimaryRules(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	seedApprovedParty(t, s, "party-sectors")
	pack := s.svc.pack
	pack.Sectors = append(pack.Sectors, countrypack.Sector{Code: "0111", Label: "Cereal growing"})
	profile := validIndividual()
	base := e12aProfile(t, pack, profile)
	want := []string{"4690", "0111"}
	profile["secondary_sectors"] = want
	draft := createDraft(t, s, tokenOwner, kindIndividual, PurposeProfileAmendment, profile)
	rec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+draft.Reference, "", "")
	assertStatus(t, rec, http.StatusOK)
	saved := decodeDraft(t, rec).Profile
	if !slices.Equal(saved.SecondarySectors, want) {
		t.Fatalf("saved sectors = %v, want %v", saved.SecondarySectors, want)
	}
	if pack.ChangeTierForField("/profile/secondary_sectors") != countrypack.ChangeTierMedium {
		t.Error("expected economic activity review tier")
	}
	if SegmentationInputsChanged(base, saved) || !reflect.DeepEqual(SegmentationFacts(kindIndividual, base, false), SegmentationFacts(kindIndividual, saved, false)) {
		t.Error("secondary sectors changed segmentation or tax-choice facts")
	}
}
