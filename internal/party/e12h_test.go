package party

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestE12hRepeatedSecondarySectorRefused(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	assertValidationCase(t, s, validationCase{
		name: "repeated secondary", kind: kindOrganisation,
		mutate:  func(p map[string]any) { p["secondary_sectors"] = []string{"6201", "6201"} },
		pointer: "/profile/secondary_sectors/1", reason: "duplicate",
	})
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != 0 {
		t.Errorf("stored applications = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action='refusal' AND outcome='failed' AND actor='principal-owner' AND reason='validation_failed'`); got != 1 {
		t.Errorf("refusal audit rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-owner' AND reason='validation_failed'`); got != 1 {
		t.Errorf("refusal history rows = %d, want 1", got)
	}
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
	// The stored revision count and history also show the earlier revision kept.
	for what, c := range map[string]struct {
		query string
		want  int64
	}{
		"stored revision":      {`SELECT revision FROM party_application WHERE reference = $1`, 1},
		"stored versions":      {`SELECT count(*) FROM party_application_version WHERE application = $1`, 1},
		"revision history":     {`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'draft_revised'`, 0},
		"refusal audit rows":   {`SELECT count(*) FROM audit_record WHERE action='refusal' AND outcome='failed' AND target = $1 AND reason='validation_failed'`, 1},
		"refusal history rows": {`SELECT count(*) FROM history_record WHERE action='refusal' AND reason='validation_failed' AND actor='principal-owner'`, 1},
	} {
		args := []any{}
		if strings.Contains(c.query, "$1") {
			args = append(args, draft.Reference)
		}
		if got := scalarInt(t, s.store, c.query, args...); got != c.want {
			t.Errorf("%s = %d, want %d", what, got, c.want)
		}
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
