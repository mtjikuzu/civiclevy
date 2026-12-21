package registration

import (
	"encoding/json"
	"net/http"
	"testing"
)

func e11aProfile() map[string]any {
	profile := withAddress(validOrganisation(), "1 Exchange Road")
	profile["crs_classification"] = "active_nfe"
	return profile
}

func TestE11aLeiCheckDigitChangeFailsAndOriginalRemains(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	const validLEI = "TEST00SYNTHETICAAA22"
	profile := e11aProfile()
	profile["lei"] = validLEI
	approved := e7bApproveOrganisation(t, s, profile)
	if got := scalarString(t, s.store,
		`SELECT profile->>'lei' FROM party_profile_version WHERE party = $1 AND revision = 1`, approved.Party); got != validLEI {
		t.Fatalf("stored lei = %q, want %q", got, validLEI)
	}
	amendment := withAddress(validOrganisation(), "2 Exchange Road")
	amendment["crs_classification"] = "active_nfe"
	amendment["lei"] = "TEST00SYNTHETICAAA23"
	amendment["relationships"] = []any{map[string]any{
		"kind": "parent", "country": "AWAY", "tin": "FOREIGN123456789",
		"lei": "TEST00SYNTHETICAAA23", "effective_start": "2026-01-01",
	}}
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "organisation", PurposeProfileAmendment, amendment), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/lei"); !ok || issue.Reason != "invalid_checksum" {
		t.Fatalf("problem = %s, want invalid_checksum at /profile/lei", rec.Body.String())
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'lei' FROM party_profile_version WHERE party = $1 AND revision = 1`, approved.Party); got != validLEI {
		t.Fatalf("original lei = %q, want %q", got, validLEI)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 1 {
		t.Fatalf("profile revisions = %d, want 1", got)
	}
}

func TestE11aCRSExtractExportsActiveResidencyPairs(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := e11aProfile()
	profile["tax_residencies"] = []any{
		map[string]any{"country": "NA", "tin": "AWAY-TIN-0001", "effective_start": "2026-01-01"},
		map[string]any{"country": "ZA", "tin": "FAR-TIN-0002", "effective_start": "2026-01-01"},
		map[string]any{"country": "NA", "tin": "AWAY-TIN-0003", "effective_start": "2026-01-01", "effective_end": "2026-06-01"},
	}
	approved := e7bApproveOrganisation(t, s, profile)
	if approved.Taxpayer == nil {
		t.Fatalf("approved taxpayer = %+v", approved)
	}
	path := "/api/v1/taxpayers/" + approved.Taxpayer.TIN + "/exchange-extracts/crs?purpose=crs%20extract"
	rec := s.request(t, tokenService, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	var extract CRSExtract
	if err := json.Unmarshal(rec.Body.Bytes(), &extract); err != nil {
		t.Fatalf("decode extract %s: %v", rec.Body.String(), err)
	}
	if extract.Outcome != ExtractOutcomeAllowed || len(extract.Residencies) != 2 {
		t.Fatalf("extract = %+v, want allowed with 2 residencies", extract)
	}
	got := map[string]string{}
	for _, pair := range extract.Residencies {
		got[pair.Country] = pair.ForeignTIN
	}
	if got["NA"] != "AWAYTIN0001" || got["ZA"] != "FARTIN0002" || len(got) != 2 {
		t.Fatalf("pairs = %v, want NA/ZA active pairs only", got)
	}
	if extract.Fields[ExtractFieldCRSClass] != "active_nfe" {
		t.Fatalf("crs classification = %v", extract.Fields)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_profile_version WHERE party = $1 AND profile->'tax_residencies' = $2::jsonb`,
		approved.Party, `[{"country":"NA","tin":"AWAYTIN0001","effective_start":"2026-01-01"},{"country":"ZA","tin":"FARTIN0002","effective_start":"2026-01-01"},{"country":"NA","tin":"AWAYTIN0003","effective_start":"2026-01-01","effective_end":"2026-06-01"}]`); got != 1 {
		t.Fatalf("stored residencies rows = %d, want 1", got)
	}
}
