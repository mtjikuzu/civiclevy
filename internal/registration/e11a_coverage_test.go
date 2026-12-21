package registration

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func e11aCRSPack(t *testing.T, mutate func(*countrypack.Grant)) *countrypack.Pack {
	t.Helper()
	base := newTestServer(t)
	copied := *base.pack
	copied.Grants = append([]countrypack.Grant(nil), base.pack.Grants...)
	for i := range copied.Grants {
		if copied.Grants[i].Recipient == "crs" && copied.Grants[i].Purpose == ExtractPurposeCRS {
			mutate(&copied.Grants[i])
			return &copied
		}
	}
	t.Fatal("CRS grant not found in reference pack")
	return nil
}

func e11aExtractPath(tin, recipient, purpose string) string {
	path := "/api/v1/taxpayers/" + tin + "/exchange-extracts/" + recipient
	if purpose != "" {
		path += "?purpose=" + url.QueryEscape(purpose)
	}
	return path
}

func TestE11aCRSExtractHandlerAndPermissionBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e7bApproveOrganisation(t, s, e11aProfile())
	if approved.Taxpayer == nil {
		t.Fatalf("approved taxpayer = %+v", approved)
	}
	tin := approved.Taxpayer.TIN
	assertStatus(t, s.request(t, tokenService, http.MethodPost, e11aExtractPath(tin, "crs", ExtractPurposeCRS), "", ""), http.StatusMethodNotAllowed)
	assertStatus(t, s.request(t, "", http.MethodGet, e11aExtractPath(tin, "crs", ExtractPurposeCRS), "", ""), http.StatusUnauthorized)
	assertStatus(t, s.request(t, tokenService, http.MethodGet, e11aExtractPath(tin, "crs", ""), "", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenService, http.MethodGet, e11aExtractPath(tin, "bank", ExtractPurposeCRS), "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodGet, e11aExtractPath(tin, "crs", ExtractPurposeCRS), "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenService, http.MethodGet, e11aExtractPath("000000024", "crs", ExtractPurposeCRS), "", ""), http.StatusNotFound)

	ctx := t.Context()
	service := testPrincipal(t, tokenService)
	if _, err := s.svc.CRSExtract(ctx, auth.Principal{}, "req-empty", "crs", ExtractPurposeCRS, tin); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor extract = %v, want forbidden", err)
	}
	pack := s.svc.pack
	s.svc.pack = nil
	_, nilPackErr := s.svc.CRSExtract(ctx, service, "req-nil-pack", "crs", ExtractPurposeCRS, tin)
	s.svc.pack = pack
	if !errors.Is(nilPackErr, domain.ErrForbidden) {
		t.Fatalf("nil pack extract = %v, want forbidden", nilPackErr)
	}
	checkerB := testPrincipal(t, tokenCheckerB)
	if _, err := s.svc.CRSExtract(ctx, checkerB, "req-office", "crs", ExtractPurposeCRS, tin); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("mismatched office extract = %v, want forbidden", err)
	}
}

func TestE11aCRSExtractWithheldAndFields(t *testing.T) {
	t.Parallel()
	t.Run("withheld_grant", runE11aWithheldGrant)
	t.Run("parent_lei_and_residency_fields", runE11aParentLEIAndResidency)
	t.Run("scalar_only_grant", runE11aScalarOnlyGrant)
	t.Run("no_fields_grant", runE11aNoFieldsGrant)
}

func runE11aWithheldGrant(t *testing.T) {
	t.Parallel()
	pack := e11aCRSPack(t, func(g *countrypack.Grant) { g.Enabled = false })
	s := newTestServerWithPack(t, pack)
	approved := e7bApproveOrganisation(t, s, e11aProfile())
	rec := s.request(t, tokenService, http.MethodGet, e11aExtractPath(approved.Taxpayer.TIN, "crs", ExtractPurposeCRS), "", "")
	assertStatus(t, rec, http.StatusOK)
	var extract CRSExtract
	if err := json.Unmarshal(rec.Body.Bytes(), &extract); err != nil {
		t.Fatalf("decode extract %s: %v", rec.Body.String(), err)
	}
	if extract.Outcome != ExtractOutcomeWithheld || extract.Reason != "disabled" {
		t.Fatalf("extract = %+v, want withheld disabled", extract)
	}
}

func runE11aParentLEIAndResidency(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := e11aProfile()
	profile["relationships"] = []any{map[string]any{
		"kind": "parent", "country": "AWAY", "tin": "FOREIGN123456789",
		"lei": "5493001KJTIIGC8Y1R35", "effective_start": "2026-01-01",
	}}
	profile["tax_residencies"] = []any{map[string]any{
		"country": "AWAY", "tin": "AWAYTIN0001", "effective_start": "2026-01-01",
	}}
	approved := e7bApproveOrganisation(t, s, profile)
	rec := s.request(t, tokenService, http.MethodGet, e11aExtractPath(approved.Taxpayer.TIN, "crs", ExtractPurposeCRS), "", "")
	assertStatus(t, rec, http.StatusOK)
	var extract CRSExtract
	if err := json.Unmarshal(rec.Body.Bytes(), &extract); err != nil {
		t.Fatalf("decode extract %s: %v", rec.Body.String(), err)
	}
	if extract.Fields[ExtractFieldParentLEI] != "5493001KJTIIGC8Y1R35" {
		t.Fatalf("fields = %+v, want parent LEI", extract.Fields)
	}
	if len(extract.Residencies) != 1 || extract.Residencies[0].Country != "AWAY" {
		t.Fatalf("residencies = %+v, want one AWAY pair", extract.Residencies)
	}
}

func runE11aScalarOnlyGrant(t *testing.T) {
	t.Parallel()
	pack := e11aCRSPack(t, func(g *countrypack.Grant) {
		g.Fields = []string{ExtractFieldCRSClass}
	})
	s := newTestServerWithPack(t, pack)
	profile := e11aProfile()
	profile["tax_residencies"] = []any{map[string]any{
		"country": "AWAY", "tin": "AWAYTIN0001", "effective_start": "2026-01-01",
	}}
	approved := e7bApproveOrganisation(t, s, profile)
	rec := s.request(t, tokenService, http.MethodGet, e11aExtractPath(approved.Taxpayer.TIN, "crs", ExtractPurposeCRS), "", "")
	assertStatus(t, rec, http.StatusOK)
	var extract CRSExtract
	if err := json.Unmarshal(rec.Body.Bytes(), &extract); err != nil {
		t.Fatalf("decode extract %s: %v", rec.Body.String(), err)
	}
	if len(extract.Residencies) != 0 || extract.Fields[ExtractFieldCRSClass] != "active_nfe" {
		t.Fatalf("extract = %+v, want no residencies and crs class only", extract)
	}
}

func runE11aNoFieldsGrant(t *testing.T) {
	t.Parallel()
	pack := e11aCRSPack(t, func(g *countrypack.Grant) { g.Fields = nil })
	s := newTestServerWithPack(t, pack)
	approved := e7bApproveOrganisation(t, s, e11aProfile())
	rec := s.request(t, tokenService, http.MethodGet, e11aExtractPath(approved.Taxpayer.TIN, "crs", ExtractPurposeCRS), "", "")
	assertStatus(t, rec, http.StatusOK)
	var extract CRSExtract
	if err := json.Unmarshal(rec.Body.Bytes(), &extract); err != nil {
		t.Fatalf("decode extract %s: %v", rec.Body.String(), err)
	}
	if len(extract.Fields) != 0 || len(extract.Residencies) != 0 {
		t.Fatalf("extract = %+v, want no fields or residencies", extract)
	}
}

func TestE11aCRSExtractAuditAndStoreErrors(t *testing.T) {
	t.Parallel()
	t.Run("read_audit_failure", runE11aReadAuditFailure)
	t.Run("denied_audit_failure", runE11aDeniedAuditFailure)
	t.Run("profile_missing", runE11aProfileMissing)
	t.Run("profile_query_error", runE11aProfileQueryError)
	t.Run("party_query_error", runE11aPartyQueryError)
	t.Run("closed_store_deny", runE11aClosedStoreDeny)
}

func runE11aReadAuditFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e7bApproveOrganisation(t, s, e11aProfile())
	cleanup := failRelation(t, s, "e11a_fail_read_audit", "audit_record", "INSERT")
	defer cleanup()
	if _, err := s.svc.CRSExtract(t.Context(), testPrincipal(t, tokenService), "req-read-audit",
		"crs", ExtractPurposeCRS, approved.Taxpayer.TIN); err == nil {
		t.Fatal("read audit failure = nil, want error")
	}
}

func runE11aDeniedAuditFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e7bApproveOrganisation(t, s, e11aProfile())
	cleanup := failRelation(t, s, "e11a_fail_denied_audit", "audit_record", "INSERT")
	defer cleanup()
	if _, err := s.svc.CRSExtract(t.Context(), testPrincipal(t, tokenCheckerB), "req-denied-audit",
		"crs", ExtractPurposeCRS, approved.Taxpayer.TIN); err == nil {
		t.Fatal("denied audit failure = nil, want error")
	}
	if _, err := s.svc.CRSExtract(t.Context(), auth.Principal{}, "req-deny-audit",
		"crs", ExtractPurposeCRS, approved.Taxpayer.TIN); err == nil {
		t.Fatal("deny audit failure = nil, want error")
	}
}

func runE11aProfileMissing(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e7bApproveOrganisation(t, s, e11aProfile())
	execR7bSQL(t, s, `DELETE FROM party_profile_version WHERE party = $1`, approved.Party)
	if _, err := s.svc.CRSExtract(t.Context(), testPrincipal(t, tokenService), "req-missing-profile",
		"crs", ExtractPurposeCRS, approved.Taxpayer.TIN); err == nil {
		t.Fatal("missing profile = nil, want error")
	}
}

func runE11aProfileQueryError(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e7bApproveOrganisation(t, s, e11aProfile())
	execR7bSQL(t, s, `ALTER TABLE party_profile_version RENAME TO e11a_profile_version_moved`)
	if _, err := s.svc.CRSExtract(t.Context(), testPrincipal(t, tokenService), "req-profile-error",
		"crs", ExtractPurposeCRS, approved.Taxpayer.TIN); err == nil {
		t.Fatal("profile query error = nil, want error")
	}
}

func runE11aPartyQueryError(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e7bApproveOrganisation(t, s, e11aProfile())
	execR7bSQL(t, s, `ALTER TABLE taxpayer RENAME TO e11a_taxpayer_moved`)
	if _, err := s.svc.CRSExtract(t.Context(), testPrincipal(t, tokenService), "req-party-error",
		"crs", ExtractPurposeCRS, approved.Taxpayer.TIN); err == nil {
		t.Fatal("party query error = nil, want error")
	}
}

func runE11aClosedStoreDeny(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.store.Close()
	if _, err := s.svc.CRSExtract(t.Context(), auth.Principal{}, "req-closed-deny",
		"crs", ExtractPurposeCRS, "000000024"); err == nil {
		t.Fatal("closed store deny = nil, want error")
	}
	if _, err := s.svc.CRSExtract(t.Context(), testPrincipal(t, tokenService), "req-closed-tx",
		"crs", ExtractPurposeCRS, "000000024"); err == nil {
		t.Fatal("closed store extract = nil, want error")
	}
}

func TestE11aResidencyAndScalarHelpers(t *testing.T) {
	t.Parallel()
	crsClass := "active_nfe"
	day := "2026-12-15"
	residency := party.TaxResidency{Country: "AWAY", TIN: "", EffectiveStart: "2026-01-01"}
	if pairs := activeResidencyPairs([]party.TaxResidency{residency}, day, map[string]bool{ExtractFieldForeignTIN: true}); len(pairs) != 0 {
		t.Fatalf("empty-TIN pairs = %+v, want none", pairs)
	}
	openStart := party.TaxResidency{Country: "AWAY", TIN: "AWAYTIN0001", EffectiveStart: ""}
	if pairs := activeResidencyPairs([]party.TaxResidency{openStart}, day, map[string]bool{ExtractFieldCountry: true}); len(pairs) != 0 {
		t.Fatalf("open-start pairs = %+v, want none", pairs)
	}
	if pairs := activeResidencyPairs(nil, day, map[string]bool{ExtractFieldCountry: true}); pairs != nil {
		t.Fatalf("empty residency pairs = %+v, want nil", pairs)
	}
	profile := party.Profile{
		CRSClassification: &crsClass,
		Relationships: []party.Relationship{
			{Kind: "subsidiary", LEI: "5493001KJTIIGC8Y1R35"},
			{Kind: "parent", LEI: "5493001KJTIIGC8Y1R36"},
			{Kind: "parent", LEI: ""},
		},
	}
	granted := map[string]bool{ExtractFieldCRSClass: true, ExtractFieldParentLEI: true}
	fields := extractScalarFields(profile, granted, "organisation")
	if fields[ExtractFieldCRSClass] != "active_nfe" || fields[ExtractFieldParentLEI] != "5493001KJTIIGC8Y1R36" {
		t.Fatalf("scalar fields = %+v", fields)
	}
	if got := extractScalarFields(party.Profile{}, map[string]bool{}, "organisation"); got != nil {
		t.Fatalf("empty scalar fields = %+v, want nil", got)
	}
	if got := ultimateParentLEI(profile.Relationships[:1]); got != "" {
		t.Fatalf("non-parent LEI = %q, want empty", got)
	}
}
