package party

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func seedApprovedParty(t *testing.T, s *testServer, reference string) {
	t.Helper()
	owner := "principal-owner"
	office := "A"
	t.Helper()
	profile := validIndividual()
	encoded, err := json.Marshal(profile)
	if err != nil {
		t.Fatalf("marshal seed profile: %v", err)
	}
	if _, err := s.store.Exec(t.Context(),
		`INSERT INTO party_application
		 (reference, kind, purpose, state, owner, source, maker, office,
		  pack_version, revision, lineage, party_ref, created_at, updated_at)
		 VALUES ($1, 'individual', 'full', 'completed', $2, 'self_service', $2, $3,
		         'EXAMPLE-1', 1, $1, $4, $5, $5)`,
		reference+"-app", owner, office, reference, fixedInstant); err != nil {
		t.Fatalf("insert seed application: %v", err)
	}
	if _, err := s.store.Exec(t.Context(),
		`INSERT INTO party
		 (reference, application, kind, owner, office, pack_version, revision,
		  display_name, created_at, updated_at)
		 VALUES ($1, $2, 'individual', $3, $4, 'EXAMPLE-1', 1, 'Ada Lovelace', $5, $5)`,
		reference, reference+"-app", owner, office, fixedInstant); err != nil {
		t.Fatalf("insert seed party: %v", err)
	}
	if _, err := s.store.Exec(t.Context(),
		`INSERT INTO party_profile_version (party, revision, profile, recorded_at)
		 VALUES ($1, 1, $2, $3)`, reference, encoded, fixedInstant); err != nil {
		t.Fatalf("insert seed party profile: %v", err)
	}
}

func amendmentPayload(t *testing.T, mutate func(map[string]any)) map[string]any {
	t.Helper()
	profile := validIndividual()
	if mutate != nil {
		mutate(profile)
	}
	return map[string]any{"kind": "individual", "purpose": PurposeProfileAmendment, "profile": profile}
}

func TestAmendmentDraftCreationBasesSnapshotOnApprovedParty(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	seedApprovedParty(t, s, "party-seed")

	payload := amendmentPayload(t, func(profile map[string]any) {
		profile["addresses"] = []any{map[string]any{
			"use": "physical", "first_line": "2 New Road", "locality": "Town",
			"region": "SOUTH", "postal_code": "12345", "country": "HOME",
		}}
	})
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, payload), "")
	assertStatus(t, rec, http.StatusCreated)
	draft := decodeDraft(t, rec)
	if draft.Purpose != PurposeProfileAmendment || draft.SubjectParty != "party-seed" ||
		draft.PriorPartyRevision != 1 || draft.Office != "A" || draft.Owner != "principal-owner" {
		t.Fatalf("owner amendment draft = %+v", draft)
	}

	staffPayload := amendmentPayload(t, nil)
	staffPayload["subject_party"] = "party-seed"
	staffRec := s.request(t, tokenMakerA, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, staffPayload), "")
	assertStatus(t, staffRec, http.StatusCreated)
	staffDraft := decodeDraft(t, staffRec)
	if staffDraft.Source != "assisted" || staffDraft.Owner != "" || staffDraft.SubjectParty != "party-seed" || staffDraft.Office != "A" {
		t.Fatalf("staff amendment draft = %+v", staffDraft)
	}

	wrongOffice := s.request(t, tokenMakerB, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, staffPayload), "")
	assertStatus(t, wrongOffice, http.StatusNotFound)
	otherOwner := s.request(t, tokenOther, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, staffPayload), "")
	assertStatus(t, otherOwner, http.StatusNotFound)

	missingTarget := amendmentPayload(t, nil)
	missingTarget["subject_party"] = "party-absent"
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, missingTarget), ""), http.StatusNotFound)

	staffNoTarget := amendmentPayload(t, nil)
	rec = s.request(t, tokenMakerA, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, staffNoTarget), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/subject_party"); !ok || issue.Reason != "missing" {
		t.Fatalf("staff missing subject errors = %+v", decodeProblem(t, rec).Errors)
	}

	ownerTransfer := amendmentPayload(t, nil)
	ownerTransfer["owner"] = "principal-other"
	rec = s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, ownerTransfer), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/owner"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("owner transfer errors = %+v", decodeProblem(t, rec).Errors)
	}

	stale := amendmentPayload(t, nil)
	stale["prior_party_revision"] = 2
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, stale), ""), http.StatusConflict)
	zero := amendmentPayload(t, nil)
	zero["prior_party_revision"] = 0
	rec = s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, zero), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/prior_party_revision"); !ok || issue.Reason != "invalid" {
		t.Fatalf("zero prior revision errors = %+v", decodeProblem(t, rec).Errors)
	}
}

func TestAmendmentIdentityVisitorsAndReviseValidation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	seedApprovedParty(t, s, "party-seed")

	identityChange := amendmentPayload(t, func(profile map[string]any) {
		profile["identity"] = map[string]any{"document_kind": "card", "issuing_country": "HOME", "document_number": "000000099"}
	})
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, identityChange), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/identity"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("identity change errors = %+v", decodeProblem(t, rec).Errors)
	}

	kindChange := map[string]any{"kind": "organisation", "purpose": PurposeProfileAmendment, "profile": validOrganisation()}
	rec = s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, kindChange), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/kind"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("kind change errors = %+v", decodeProblem(t, rec).Errors)
	}

	valid := amendmentPayload(t, func(profile map[string]any) {
		profile["contact"] = map[string]any{"email": "changed@example.test", "phone": "+12345678"}
	})
	rec = s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, valid), "")
	assertStatus(t, rec, http.StatusCreated)
	draft := decodeDraft(t, rec)

	badRevise := amendmentPayload(t, func(profile map[string]any) {
		profile["birth_date"] = "1991-01-01"
	})
	rec = s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+draft.Reference,
		mustJSON(t, map[string]any{"revision": 1, "profile": badRevise["profile"]}), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/birth_date"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("bad amendment revise errors = %+v", decodeProblem(t, rec).Errors)
	}

	goodProfile := validIndividual()
	goodProfile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "3 Revised Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	rec = s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+draft.Reference,
		mustJSON(t, map[string]any{"revision": 1, "profile": goodProfile}), "")
	assertStatus(t, rec, http.StatusOK)
	if revised := decodeDraft(t, rec); revised.Revision != 2 || *revised.Profile.Addresses[0].FirstLine != "3 Revised Road" {
		t.Fatalf("revised amendment draft = %+v", revised)
	}

	completeness := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+draft.Reference+"/completeness", "", "")
	assertStatus(t, completeness, http.StatusOK)
	if result := decodeCompleteness(t, completeness); !result.Complete {
		t.Fatalf("amendment completeness = %+v", result)
	}
}

func TestValidateAmendmentProfileAndPurposeHelpers(t *testing.T) {
	t.Parallel()
	if ValidationPurpose(PurposeProfileAmendment) != "full" || ValidationPurpose("light") != "light" {
		t.Fatal("ValidationPurpose mismatch")
	}
	pack, err := countrypack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	base, issues := ParseProfile(json.RawMessage(mustJSON(t, validIndividual())), pack)
	if len(issues) != 0 {
		t.Fatalf("parse base profile issues = %+v", issues)
	}
	if got := ValidateAmendmentProfile(base, base); len(got) != 0 {
		t.Fatalf("unchanged amendment issues = %+v", got)
	}
	changed := base
	changed.GivenNames = stringPtrForTest("Grace")
	changed.PostalPreference = stringPtrForTest("digital")
	address := "9 New Road"
	changed.Addresses = []Address{{FirstLine: &address}}
	if got := ValidateAmendmentProfile(base, changed); len(got) != 0 {
		t.Fatalf("legal name and postal preference amendment issues = %+v", got)
	}
	changed.BirthDate = stringPtrForTest("1991-01-01")
	got := ValidateAmendmentProfile(base, changed)
	if len(got) != 1 || got[0].Pointer != "/profile/birth_date" || got[0].Reason != "not_allowed" {
		t.Fatalf("immutable amendment issues = %+v", got)
	}
	if strings.TrimSpace(got[0].Detail) == "" {
		t.Fatal("empty amendment issue detail")
	}
}

func stringPtrForTest(value string) *string {
	return &value
}

func TestTakeoverProtectsAllIdentityFields(t *testing.T) {
	t.Parallel()
	name, number, form := "Example Ltd", "00001234", "company"
	base := Profile{RegisteredName: &name, CompanyNumber: &number, LegalForm: &form}
	if err := validateTakeover("purchase-1", base, base); err != nil {
		t.Fatal(err)
	}
	err := validateTakeover("purchase-1", base, Profile{})
	var validation *ValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 3 {
		t.Fatalf("identity issues = %v", err)
	}
	for _, issue := range validation.Issues {
		if issue.Reason != "identity_locked" || !strings.Contains(issue.Detail, "purchase-1") {
			t.Fatalf("issue = %+v", issue)
		}
	}
}
