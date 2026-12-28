package party

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func mustPartyDecimal(t *testing.T, value string) domain.Decimal {
	t.Helper()
	parsed, err := domain.ParseDecimal(value, 2)
	if err != nil {
		t.Fatalf("parse decimal %q: %v", value, err)
	}
	return parsed
}

func compulsoryProfile(turnover *domain.Decimal) Profile {
	resident := "resident"
	activity := true
	return Profile{ResidenceStatus: &resident, EconomicActivity: &activity, AnnualTurnover: turnover}
}

func compulsoryBody(t *testing.T, profile map[string]any, selections, compulsory any) string {
	t.Helper()
	return mustJSON(t, map[string]any{
		"kind": "individual", "purpose": "full", "profile": profile,
		"selections": selections, "compulsory": compulsory,
	})
}

func TestCompulsoryDraftRequestValidationAndPersistence(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := withTurnover(validIndividual(), "600000.00")
	valid := map[string]any{
		"source": "evidenced_turnover", "evidence_reference": "PROOF12345", "statutory_start": "2026-04-01",
	}
	selections := []any{map[string]any{"type": "vat"}}
	rec := s.request(t, tokenMakerA, http.MethodPost, "/api/v1/parties/drafts",
		compulsoryBody(t, profile, selections, valid), "")
	assertStatus(t, rec, http.StatusCreated)
	draft := decodeDraft(t, rec)
	if draft.Compulsory == nil || draft.Compulsory.Source != "evidenced_turnover" ||
		draft.Compulsory.EvidenceReference != "PROOF12345" || draft.Compulsory.StatutoryStart != "2026-04-01" {
		t.Fatalf("compulsory draft = %+v", draft)
	}
	if len(draft.Selections) != 1 || draft.Selections[0].RequestedStart != "2026-04-01" || draft.Selections[0].Voluntary {
		t.Fatalf("compulsory selection = %+v", draft.Selections)
	}
	reloadedRec := s.request(t, tokenMakerA, http.MethodGet, "/api/v1/parties/drafts/"+draft.Reference, "", "")
	assertStatus(t, reloadedRec, http.StatusOK)
	if got := decodeDraft(t, reloadedRec); got.Compulsory == nil || got.Compulsory.StatutoryStart != "2026-04-01" {
		t.Fatalf("reloaded compulsory draft = %+v", got)
	}

	cases := []struct {
		name string
		body string
		ptr  string
	}{
		{"self service cannot compel", compulsoryBody(t, profile, selections, valid), "/compulsory"},
		{"missing source", compulsoryBody(t, profile, selections, map[string]any{
			"evidence_reference": "PROOF12345", "statutory_start": "2026-04-01"}), "/compulsory/source"},
		{"source too long", compulsoryBody(t, profile, selections, map[string]any{
			"source":             "12345678901234567890123456789012345678901234567890123456789012345",
			"evidence_reference": "PROOF12345", "statutory_start": "2026-04-01"}), "/compulsory/source"},
		{"missing evidence", compulsoryBody(t, profile, selections, map[string]any{
			"source": "evidenced_turnover", "statutory_start": "2026-04-01"}), "/compulsory/evidence_reference"},
		{"invalid evidence", compulsoryBody(t, profile, selections, map[string]any{
			"source": "evidenced_turnover", "evidence_reference": "bad token", "statutory_start": "2026-04-01"}),
			"/compulsory/evidence_reference"},
		{"missing statutory start", compulsoryBody(t, profile, selections, map[string]any{
			"source": "evidenced_turnover", "evidence_reference": "PROOF12345"}), "/compulsory/statutory_start"},
		{"invalid statutory start", compulsoryBody(t, profile, selections, map[string]any{
			"source": "evidenced_turnover", "evidence_reference": "PROOF12345", "statutory_start": "2026-02-30"}),
			"/compulsory/statutory_start"},
		{"missing selection", compulsoryBody(t, profile, []any{}, valid), "/selections"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := s.request(t, tokenMakerA, http.MethodPost, "/api/v1/parties/drafts", tc.body, "")
			if tc.name == "self service cannot compel" {
				rec = s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", tc.body, "")
			}
			assertStatus(t, rec, http.StatusUnprocessableEntity)
			if _, ok := findIssue(decodeProblem(t, rec).Errors, tc.ptr); !ok {
				t.Fatalf("missing issue at %s: %+v", tc.ptr, decodeProblem(t, rec).Errors)
			}
		})
	}
}

func TestCompulsoryOnlyAllowedOnFullRegistration(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	body := mustJSON(t, map[string]any{
		"kind": "individual", "purpose": "light", "profile": withTurnover(validIndividual(), "600000.00"),
		"selections": []any{map[string]any{"type": "vat"}},
		"compulsory": map[string]any{
			"source": "evidenced_turnover", "evidence_reference": "PROOF12345", "statutory_start": "2026-04-01",
		},
	})
	rec := s.request(t, tokenMakerA, http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if _, ok := findIssue(decodeProblem(t, rec).Errors, "/compulsory"); !ok {
		t.Fatalf("light compulsory errors = %+v", decodeProblem(t, rec).Errors)
	}
}

func TestCompulsoryTaxChoiceVolumeBandRequiresProvenLiability(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	below := mustPartyDecimal(t, "100000.00")
	profile := compulsoryProfile(&below)
	_, _, issues := ValidateCompulsoryTaxChoices(profile,
		[]countrypack.TaxChoice{{Type: "vat"}}, pack, "2026-04-01", "2026-12-15")
	if len(issues) == 0 {
		t.Fatal("compulsory below voluntary band = no issues, want refusal")
	}
	turnover := mustPartyDecimal(t, "600000.00")
	eligible := compulsoryProfile(&turnover)
	normalized, decisions, issues := ValidateCompulsoryTaxChoices(eligible,
		[]countrypack.TaxChoice{{Type: "vat", Voluntary: true}}, pack, "2026-04-01", "2026-12-15")
	if len(issues) != 0 || len(decisions) != 1 || len(normalized) != 1 {
		t.Fatalf("compulsory eligible = %+v %+v %+v", normalized, decisions, issues)
	}
	if normalized[0].RequestedStart != "2026-04-01" || normalized[0].Voluntary {
		t.Fatalf("normalized compulsory choice = %+v", normalized[0])
	}
}

func TestParseCompulsoryRequestDirectBoundaries(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	if got, issues := ParseCompulsoryRequest(nil, true, pack, "2026-12-15"); got != nil || issues != nil {
		t.Fatalf("nil compulsory input = %+v %+v", got, issues)
	}
	got, issues := ParseCompulsoryRequest(&CompulsoryRegistration{
		Source: " evidenced_turnover ", EvidenceReference: " PROOF12345 ", StatutoryStart: " 2026-04-01 ",
	}, true, pack, "2026-12-15")
	if len(issues) != 0 || got.Source != "evidenced_turnover" || got.EvidenceReference != "PROOF12345" ||
		got.StatutoryStart != "2026-04-01" {
		t.Fatalf("trimmed compulsory = %+v %+v", got, issues)
	}
	if _, issues := ParseCompulsoryRequest(&CompulsoryRegistration{
		Source: "evidenced_turnover", EvidenceReference: "PROOF12345", StatutoryStart: "2026-04-01",
	}, true, nil, "2026-12-15"); len(issues) == 0 {
		t.Fatal("nil pack accepted compulsory request")
	}
}
