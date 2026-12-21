package registration

import (
	"encoding/json"
	"net/http"
	"testing"
)

func e7cApproveCompany(t *testing.T, s *testServer) Application {
	t.Helper()
	// Start without an application graph to exercise the first standalone declaration.
	profile := validOrganisation()
	profile["legal_form"] = "cooperative"
	delete(profile, "ownership")
	draft := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func TestE7cCase1ThresholdQualifiesOnlyFirstAndBothAppearInExport(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7cApproveCompany(t, s)
	tin := app.Taxpayer.TIN
	body := mustJSON(t, map[string]any{
		"entity_kind": "entity",
		"declarations": []any{
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada Lovelace", "ownership_percent": "25"},
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Grace Hopper", "ownership_percent": "24.99"},
		},
	})
	submitted := s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/ownership-declarations", body, "")
	assertStatus(t, submitted, http.StatusOK)
	var decl OwnershipDeclaration
	if err := json.Unmarshal(submitted.Body.Bytes(), &decl); err != nil {
		t.Fatalf("decode declaration: %v", err)
	}
	if decl.ThresholdPercent != 25 || decl.State != ownershipStateSubmitted {
		t.Fatalf("declaration = %+v, want submitted threshold 25", decl)
	}
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/ownership-declarations/"+decl.Reference+"/approve", "", "")
	assertStatus(t, approve, http.StatusOK)
	exportRec := s.request(t, tokenAuditorA, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/ownership-export", "", "")
	assertStatus(t, exportRec, http.StatusOK)
	var export BODSExport
	if err := json.Unmarshal(exportRec.Body.Bytes(), &export); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if len(export.Relationships) != 2 || len(export.Persons) != 2 {
		t.Fatalf("export persons/relationships = %d/%d, want 2/2", len(export.Persons), len(export.Relationships))
	}
	if export.Relationships[0].Qualified != true || export.Relationships[1].Qualified != false {
		t.Fatalf("qualified = %v/%v, want true/false",
			export.Relationships[0].Qualified, export.Relationships[1].Qualified)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM ownership_version WHERE taxpayer = $1`, app.TaxpayerRef); got != 1 {
		t.Fatalf("ownership versions = %d, want 1", got)
	}
}

func TestE7cCase2TotalAbove100FailsAndKeepsApprovedVersion(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7cApproveCompany(t, s)
	tin := app.Taxpayer.TIN
	body := mustJSON(t, map[string]any{
		"entity_kind": "entity",
		"declarations": []any{
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada Lovelace", "ownership_percent": "51"},
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Grace Hopper", "ownership_percent": "50"},
		},
	})
	rec := s.request(t, tokenMakerA, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/ownership-declarations", body, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM ownership_version WHERE taxpayer = $1`, app.TaxpayerRef); got != 0 {
		t.Fatalf("approved ownership versions = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM ownership_declaration WHERE taxpayer = $1`, app.TaxpayerRef); got != 0 {
		t.Fatalf("ownership declarations = %d, want 0", got)
	}
}
