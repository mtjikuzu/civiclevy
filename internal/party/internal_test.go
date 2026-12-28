package party

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestExportedProfileParseAndValidateHelpers(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	raw, err := json.Marshal(validIndividual())
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	profile, issues := ParseProfile(raw, pack)
	if len(issues) != 0 || profile.GivenNames == nil || *profile.GivenNames != "Ada" {
		t.Fatalf("ParseProfile valid = %+v/%+v", profile, issues)
	}
	_, issues = ParseProfile(json.RawMessage(`{"annual_turnover":"10.000"}`), pack)
	if len(issues) != 1 || issues[0].Pointer != "/profile/annual_turnover" || issues[0].Reason != "invalid_money" {
		t.Fatalf("ParseProfile invalid money = %+v", issues)
	}
	_, issues = ParseProfile(json.RawMessage(`{"unknown":1}`), pack)
	if len(issues) != 1 || issues[0].Pointer != "/profile" || issues[0].Reason != "invalid" {
		t.Fatalf("ParseProfile unknown field = %+v", issues)
	}
	_, issues = ParseProfile(json.RawMessage(`not-json`), pack)
	if len(issues) != 1 || issues[0].Pointer != "/profile" {
		t.Fatalf("ParseProfile malformed = %+v", issues)
	}
	if invalid := ValidateProfile("individual", "full", &profile, pack, "2026-12-15"); len(invalid) != 0 {
		t.Fatalf("ValidateProfile valid = %+v", invalid)
	}
	future := "2030-01-01"
	profile.BirthDate = &future
	invalid := ValidateProfile("individual", "full", &profile, pack, "2026-12-15")
	if len(invalid) != 1 || invalid[0].Pointer != "/profile/birth_date" || invalid[0].Reason != "future_date" {
		t.Fatalf("ValidateProfile future birth = %+v", invalid)
	}
}

func TestValidationErrorAndHelpers(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	err := &ValidationError{Issues: []FieldIssue{{Pointer: "/x", Reason: "missing", Detail: "required"}}}
	if err.Error() != "validation failed" {
		t.Fatalf("ValidationError.Error() = %q", err.Error())
	}
	statuses := []struct {
		status int
		want   string
	}{
		{status: http.StatusBadRequest, want: "invalid request body"},
		{status: http.StatusUnauthorized, want: "authentication required"},
		{status: http.StatusForbidden, want: "forbidden"},
		{status: http.StatusNotFound, want: "not found"},
		{status: http.StatusConflict, want: "conflict"},
		{status: http.StatusRequestEntityTooLarge, want: "request body too large"},
		{status: http.StatusUnprocessableEntity, want: "invalid input"},
		{status: http.StatusTeapot, want: "internal server error"},
	}
	for _, tt := range statuses {
		if got := safeDetail(tt.status); got != tt.want {
			t.Fatalf("safeDetail(%d) = %q, want %q", tt.status, got, tt.want)
		}
	}
	if got := refusalReason(errors.New("other")); got != "refused" {
		t.Fatalf("refusalReason(other) = %q", got)
	}
	if got := refusalReason(domain.ErrConflict); got != "stale_revision" {
		t.Fatalf("refusalReason(conflict) = %q", got)
	}
}

func TestAttributeMatchers(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	formats := []struct {
		name   string
		format countrypack.FormatSpec
		value  string
		want   bool
	}{
		{
			name:   "literal and digits match",
			format: countrypack.FormatSpec{Segments: []countrypack.Segment{{Kind: "literal", Literal: "PR-"}, {Kind: "digits", Length: 4}}},
			value:  "PR-1234",
			want:   true,
		},
		{
			name:   "literal mismatch",
			format: countrypack.FormatSpec{Segments: []countrypack.Segment{{Kind: "literal", Literal: "PR-"}, {Kind: "digits", Length: 4}}},
			value:  "XX-1234",
			want:   false,
		},
		{
			name:   "letters wrong char",
			format: countrypack.FormatSpec{Segments: []countrypack.Segment{{Kind: "letters", Length: 2}}},
			value:  "12",
			want:   false,
		},
		{
			name:   "digits wrong char",
			format: countrypack.FormatSpec{Segments: []countrypack.Segment{{Kind: "digits", Length: 2}}},
			value:  "1A",
			want:   false,
		},
		{
			name:   "alnum wrong char",
			format: countrypack.FormatSpec{Segments: []countrypack.Segment{{Kind: "alnum", Length: 2}}},
			value:  "A-",
			want:   false,
		},
		{
			name:   "unknown segment kind",
			format: countrypack.FormatSpec{Segments: []countrypack.Segment{{Kind: "bogus", Length: 1}}},
			value:  "A",
			want:   false,
		},
	}
	for _, tt := range formats {
		if got := matchesFormat(tt.format, tt.value); got != tt.want {
			t.Fatalf("case %q: matchesFormat = %v, want %v", tt.name, got, tt.want)
		}
	}

	postcodes := []struct {
		name  string
		spec  countrypack.PostcodeSpec
		value string
		want  bool
	}{
		{name: "digits exact", spec: countrypack.PostcodeSpec{Kind: "digits", Length: 4}, value: "1234", want: true},
		{name: "digits wrong char", spec: countrypack.PostcodeSpec{Kind: "digits", Length: 4}, value: "12A4", want: false},
		{name: "digits wrong length", spec: countrypack.PostcodeSpec{Kind: "digits", Length: 4}, value: "123", want: false},
		{name: "alnum optional", spec: countrypack.PostcodeSpec{Kind: "alnum", MaxLength: 6}, value: "AB12", want: true},
		{name: "alnum empty", spec: countrypack.PostcodeSpec{Kind: "alnum", MaxLength: 6}, value: "", want: false},
		{name: "alnum wrong char", spec: countrypack.PostcodeSpec{Kind: "alnum", MaxLength: 6}, value: "A-12", want: false},
		{name: "unknown kind", spec: countrypack.PostcodeSpec{Kind: "bogus", Length: 2}, value: "12", want: false},
	}
	for _, tt := range postcodes {
		if got := matchesPostcode(tt.spec, tt.value); got != tt.want {
			t.Fatalf("case %q: matchesPostcode = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestStoreHelpersAndAuthorityErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := Draft{
		Reference:   "draft-helper",
		Kind:        "individual",
		Purpose:     "full",
		State:       string(StateDraft),
		Owner:       "principal-owner",
		Source:      "self_service",
		Maker:       "principal-owner",
		Office:      "A",
		PackVersion: "EXAMPLE-1",
		Revision:    1,
		CreatedAt:   fixedInstant,
		UpdatedAt:   fixedInstant,
	}
	if err := insertDraft(t.Context(), s.store, draft); err != nil {
		t.Fatalf("insertDraft = %v", err)
	}
	if err := insertVersion(t.Context(), s.store, draft.Reference, 1, draft.Profile, fixedInstant); err != nil {
		t.Fatalf("insertVersion = %v", err)
	}
	if err := addContributor(t.Context(), s.store, draft.Reference, draft.Maker); err != nil {
		t.Fatalf("addContributor = %v", err)
	}
	stale := draft
	stale.Revision = 2
	affected, err := updateDraftRevision(t.Context(), s.store, stale, nil, fixedInstant)
	if err != nil || affected {
		t.Fatalf("update with stale revision = affected %v err %v, want false nil", affected, err)
	}

	kind := "individual"
	purpose := "full"
	_, err = s.svc.Create(t.Context(), auth.Principal{}, "req-no-principal",
		createRequest{Kind: &kind, Purpose: &purpose, Profile: &profileInput{}})
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("Create without principal = %v, want forbidden", err)
	}

	s.store.Close()
	if err := insertDraft(t.Context(), s.store, draft); err == nil {
		t.Fatal("insertDraft on closed store = nil, want error")
	}
	if err := insertVersion(t.Context(), s.store, draft.Reference, 2, draft.Profile, fixedInstant); err == nil {
		t.Fatal("insertVersion on closed store = nil, want error")
	}
	if err := addContributor(t.Context(), s.store, draft.Reference, "principal-2"); err == nil {
		t.Fatal("addContributor on closed store = nil, want error")
	}
	if _, err := updateDraftRevision(t.Context(), s.store, draft, nil, fixedInstant); err == nil {
		t.Fatal("updateDraftRevision on closed store = nil, want error")
	}
}

func TestTurnoverMustFitMinorUnitsBeforeEligibility(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatal(err)
	}
	pack.FractionalDigits = 8
	profile, issues := ParseProfile(json.RawMessage(`{"annual_turnover":"99999999999999"}`), pack)
	if profile.AnnualTurnover != nil || len(issues) != 1 || issues[0].Reason != "invalid_money" {
		t.Fatalf("overflowing turnover accepted: %v, %v", profile.AnnualTurnover, issues)
	}
}
