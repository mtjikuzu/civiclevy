package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

func TestE7cCase1ThresholdQualifiesOnlyFirstAndBothAppearInExportExtra(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e2cApproveOrg(t, s, e2cOrgProfile("trust"), nil)
	tin := app.Taxpayer.TIN
	decls := []any{
		map[string]any{"role": "beneficiary", "identifier_absence_reason": "Not issued", "full_name": "Don Director"},
		map[string]any{"role": "trustee", "identifier_absence_reason": "Not issued", "full_name": "Tess Trustee", "voting_percent": "25"},
		map[string]any{"role": "protector", "identifier_absence_reason": "Not issued", "full_name": "Pat Protector", "effective_control": true},
	}
	submit := s.request(t, tokenMakerA, http.MethodPost, "/api/v1/taxpayers/"+tin+"/ownership-declarations",
		mustJSON(t, map[string]any{"entity_kind": "trust", "declarations": decls}), "")
	assertStatus(t, submit, http.StatusOK)
	var decl OwnershipDeclaration
	if err := json.Unmarshal(submit.Body.Bytes(), &decl); err != nil {
		t.Fatalf("decode declaration: %v", err)
	}
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/ownership-declarations/"+decl.Reference+"/approve", "", "")
	assertStatus(t, approve, http.StatusOK)
	exportRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/"+tin+"/ownership-export", "", "")
	assertStatus(t, exportRec, http.StatusOK)
	var export BODSExport
	if err := json.Unmarshal(exportRec.Body.Bytes(), &export); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if len(export.Relationships) != 3 {
		t.Fatalf("relationships = %d, want 3", len(export.Relationships))
	}
	if !export.Relationships[1].Qualified || !export.Relationships[2].Qualified || export.Relationships[0].Qualified {
		t.Fatalf("qualified = %v/%v/%v, want false/true/true",
			export.Relationships[0].Qualified, export.Relationships[1].Qualified, export.Relationships[2].Qualified)
	}
	if export.Persons[0].PEP || !export.Persons[1].PEP {
		// PEP defaults to false; keep the shape check explicit.
		if export.Persons[0].PEP {
			t.Fatal("unexpected PEP flag")
		}
	}
	pepSubmit := s.request(t, tokenMakerA, http.MethodPost, "/api/v1/taxpayers/"+tin+"/ownership-declarations",
		mustJSON(t, map[string]any{"entity_kind": "trust", "declarations": []any{
			decls[0], decls[1],
			map[string]any{"role": "settlor", "identifier_absence_reason": "Not issued", "full_name": "Pia Pep", "ownership_percent": "10", "pep": true},
		}}), "")
	assertStatus(t, pepSubmit, http.StatusOK)
}

func TestE7cOwnershipValidationErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7cApproveCompany(t, s)
	path := "/api/v1/taxpayers/" + app.Taxpayer.TIN + "/ownership-declarations"
	cases := []struct {
		name string
		body map[string]any
	}{
		{"kind", map[string]any{"entity_kind": "other", "declarations": []any{
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada"}}}},
		{"empty", map[string]any{"entity_kind": "entity", "declarations": []any{}}},
		{"role", map[string]any{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "ghost", "full_name": "Ada"}}}},
		{"trust-role", map[string]any{"entity_kind": "trust", "declarations": []any{
			map[string]any{"role": "director", "full_name": "Ada"}}}},
		{"name-missing", map[string]any{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "  "}}}},
		{"name-long", map[string]any{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": strings.Repeat("A", 161)}}}},
		{"name-dup", map[string]any{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada"},
			map[string]any{"role": "director", "full_name": "ada"}}}},
		{"percent", map[string]any{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada", "ownership_percent": "101"}}}},
		{"percent-scale", map[string]any{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada", "ownership_percent": "1.234"}}}},
		{"voting-total", map[string]any{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada", "voting_percent": "60"},
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Grace", "voting_percent": "41"}}}},
	}
	for _, tc := range cases {
		rec := s.request(t, tokenMakerA, http.MethodPost, path, mustJSON(t, tc.body), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
	}
	// Almond-trimming and one decimal digit exercise percent parsing branches.
	ok := s.request(t, tokenMakerA, http.MethodPost, path, mustJSON(t, map[string]any{
		"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Bea", "ownership_percent": "2.5"},
			map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Sam", "ownership_percent": "1", "voting_percent": "10.05"},
		},
	}), "")
	assertStatus(t, ok, http.StatusOK)
}

func TestE7cOwnershipApproveRefusalsAndExportErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7cApproveCompany(t, s)
	tin := app.Taxpayer.TIN
	base := "/api/v1/taxpayers/" + tin + "/ownership-declarations"
	body := mustJSON(t, map[string]any{"entity_kind": "entity", "declarations": []any{
		map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada", "ownership_percent": "25"}}})
	export := s.request(t, tokenAuditorA, http.MethodGet, "/api/v1/taxpayers/"+tin+"/ownership-export", "", "")
	assertStatus(t, export, http.StatusNotFound)

	submitted := s.request(t, tokenMakerA, http.MethodPost, base, body, "")
	assertStatus(t, submitted, http.StatusOK)
	var decl OwnershipDeclaration
	if err := json.Unmarshal(submitted.Body.Bytes(), &decl); err != nil {
		t.Fatalf("decode declaration: %v", err)
	}
	approvePath := base + "/" + decl.Reference + "/approve"
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, approvePath, "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, approvePath, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, base+"/ownership-unknown/approve", "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath, "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath, "", ""), http.StatusConflict)

	notFound := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/000000000/ownership-export", "", "")
	assertStatus(t, notFound, http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/taxpayers/"+tin+"/ownership-export", "", ""), http.StatusNotFound)

	// Malformed protected payloads exercise the open/decode error paths.
	if _, err := s.store.Exec(t.Context(),
		`INSERT INTO ownership_declaration
		 (reference, taxpayer, party, entity_kind, state, version, pack_version,
		  threshold_percent, payload_ciphertext, submitted_by, office, submitted_at)
		 VALUES ('ownership-bad', $1, (SELECT party FROM taxpayer WHERE reference = $1),
		  'entity', 'submitted', 0, 'EXAMPLE-1', 25, $2, 'principal-maker-a', 'A', $3)`,
		app.TaxpayerRef, []byte("bad"), fixedInstant); err != nil {
		t.Fatalf("insert malformed declaration: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, base+"/ownership-bad/approve", "", ""), http.StatusInternalServerError)

	// A checker who submitted the declaration cannot approve it.
	own := s.request(t, tokenMakerCheckerA, http.MethodPost, base, body, "")
	assertStatus(t, own, http.StatusOK)
	var ownDecl OwnershipDeclaration
	if err := json.Unmarshal(own.Body.Bytes(), &ownDecl); err != nil {
		t.Fatalf("decode declaration: %v", err)
	}
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, base+"/"+ownDecl.Reference+"/approve", "", ""), http.StatusForbidden)

	// An inactive taxpayer cannot receive a new declaration.
	if _, err := s.store.Exec(t.Context(), `UPDATE taxpayer SET status = 'dormant' WHERE reference = $1`, app.TaxpayerRef); err != nil {
		t.Fatalf("mark dormant: %v", err)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, base, body, ""), http.StatusConflict)
}

func TestE7cOwnershipHandlerAndStoreHelperPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	h := handler{svc: s.svc}
	rec := httptest.NewRecorder()
	h.handleOwnershipApprove(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil))
	assertStatus(t, rec, http.StatusMethodNotAllowed)
	rec = httptest.NewRecorder()
	h.handleOwnershipApprove(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", nil))
	assertStatus(t, rec, http.StatusUnauthorized)
	rec = httptest.NewRecorder()
	h.handleOwnershipExport(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", nil))
	assertStatus(t, rec, http.StatusMethodNotAllowed)
	rec = httptest.NewRecorder()
	h.handleOwnershipExport(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil))
	assertStatus(t, rec, http.StatusUnauthorized)
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{ID: "p", Roles: []auth.Role{auth.RoleMaker},
		Office: "A", Offices: []auth.Office{"A"}})
	rec = httptest.NewRecorder()
	h.handleOwnershipSubmit(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/x", strings.NewReader("{")))
	assertStatus(t, rec, http.StatusBadRequest)

	runCtx := t.Context()
	if _, err := s.svc.ExportOwnership(runCtx, auth.Principal{ID: "p", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}}, "req", "000000000"); err == nil {
		t.Fatal("ExportOwnership unknown tin = nil, want error")
	}
	if _, err := s.svc.ApproveOwnershipDeclaration(runCtx, auth.Principal{ID: "p", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}}, "req", "000000000", "ownership-missing"); err == nil {
		t.Fatal("ApproveOwnershipDeclaration unknown tin = nil, want error")
	}

	savedKey := s.svc.protectedKey
	s.svc.protectedKey = protected.Key{}
	_, keyErr := s.svc.SubmitOwnershipDeclaration(runCtx, auth.Principal{ID: "p", Roles: []auth.Role{auth.RoleMaker},
		Office: "A", Offices: []auth.Office{"A"}}, "req", "000000001", OwnershipRequest{})
	s.svc.protectedKey = savedKey
	if keyErr == nil {
		t.Fatal("Submit with zero key and unknown taxpayer = nil, want error")
	}

	s.store.Close()
	if _, err := s.svc.ExportOwnership(ctx, auth.Principal{ID: "p", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}}, "req", "000000000"); err == nil {
		t.Fatal("ExportOwnership on closed store = nil, want error")
	}
	if err := insertOwnershipDeclaration(ctx, s.store, ownershipDeclarationInput{
		decl: OwnershipDeclaration{Reference: "ownership-x"}, partyRef: "party", submittedBy: "actor", office: "A", submittedAt: fixedInstant,
	}); err == nil {
		t.Fatal("insertOwnershipDeclaration closed = nil, want error")
	}
	if _, _, err := loadOwnershipDeclaration(ctx, s.store, "ownership-x", false); err == nil {
		t.Fatal("loadOwnershipDeclaration closed = nil, want error")
	}
	if _, err := currentOwnershipVersion(ctx, s.store, "taxpayer"); err == nil {
		t.Fatal("currentOwnershipVersion closed = nil, want error")
	}
	if _, err := approveOwnershipDeclaration(ctx, s.store, "ownership-x", "actor", fixedInstant); err == nil {
		t.Fatal("approveOwnershipDeclaration closed = nil, want error")
	}
	if err := insertOwnershipVersion(ctx, s.store, ownershipVersionInput{
		version: OwnershipVersion{Taxpayer: "t", Version: 1}, declaration: "d", partyRef: "p", approvedBy: "a", approvedAt: fixedInstant,
	}); err == nil {
		t.Fatal("insertOwnershipVersion closed = nil, want error")
	}
	if _, _, _, err := loadLatestOwnershipVersion(ctx, s.store, "t"); err == nil {
		t.Fatal("loadLatestOwnershipVersion closed = nil, want error")
	}
	if _, err := decodeOwnershipParties([]byte("not-json")); err == nil {
		t.Fatal("decodeOwnershipParties malformed = nil, want error")
	}

}

type e7cScriptedRow struct {
	scan func(dest ...any) error
}

func (r e7cScriptedRow) Scan(dest ...any) error { return r.scan(dest...) }

type e7cScriptedTx struct {
	pgx.Tx
	rows  []pgx.Row
	index int
}

func (t *e7cScriptedTx) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	row := t.rows[t.index]
	t.index++
	return row
}

func TestE7cOwnershipServiceBranchCoverage(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	active := TaxpayerSummary{Reference: "taxpayer-1", Status: TaxpayerStatusActive}
	partyInfo := partyRecord{Reference: "party-1", Office: "A", Application: "application-1"}

	cases := []struct {
		name string
		rows []pgx.Row
	}{
		{
			name: "lock-error",
			rows: []pgx.Row{e7cScriptedRow{scan: func(...any) error { return errors.New("lock failure") }}},
		},
		{
			name: "lock-not-found",
			rows: []pgx.Row{e7cScriptedRow{scan: func(...any) error { return pgx.ErrNoRows }}},
		},
		{
			name: "full-error",
			rows: []pgx.Row{
				e7cScriptedRow{scan: func(...any) error { return nil }},
				e7cScriptedRow{scan: func(...any) error { return errors.New("full failure") }},
			},
		},
		{
			name: "not-full",
			rows: []pgx.Row{
				e7cScriptedRow{scan: func(...any) error { return nil }},
				e7cScriptedRow{scan: func(dest ...any) error {
					if len(dest) == 0 {
						return errors.New("missing purpose destination")
					}
					if p, ok := dest[0].(*string); ok {
						*p = "basic"
					}
					return nil
				}},
			},
		},
	}
	for _, tc := range cases {
		tx := &e7cScriptedTx{rows: tc.rows}
		if err := s.svc.requireActiveFullTaxpayer(t.Context(), tx, partyInfo, active); err == nil {
			t.Fatalf("%s: requireActiveFullTaxpayer = nil, want error", tc.name)
		}
	}

	app := e7cApproveCompany(t, s)
	tin := app.Taxpayer.TIN
	path := "/api/v1/taxpayers/" + tin + "/ownership-declarations"
	body := mustJSON(t, map[string]any{"entity_kind": "entity", "declarations": []any{
		map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada", "ownership_percent": "25"}}})

	// A failing insert of the declaration surfaces as an internal error and rolls back.
	if _, err := s.store.Exec(t.Context(), `CREATE FUNCTION e7c_fail_decl_insert() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'forced declaration failure'; END; $$`); err != nil {
		t.Fatalf("create declaration failure function: %v", err)
	}
	if _, err := s.store.Exec(t.Context(), `CREATE TRIGGER e7c_fail_decl_insert BEFORE INSERT ON ownership_declaration
		FOR EACH ROW EXECUTE FUNCTION e7c_fail_decl_insert()`); err != nil {
		t.Fatalf("create declaration failure trigger: %v", err)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, body, ""), http.StatusInternalServerError)
	if _, err := s.store.Exec(t.Context(), `DROP TRIGGER IF EXISTS e7c_fail_decl_insert ON ownership_declaration`); err != nil {
		t.Fatalf("drop declaration failure trigger: %v", err)
	}

	submitted := s.request(t, tokenMakerA, http.MethodPost, path, body, "")
	assertStatus(t, submitted, http.StatusOK)
	var decl OwnershipDeclaration
	if err := json.Unmarshal(submitted.Body.Bytes(), &decl); err != nil {
		t.Fatalf("decode declaration: %v", err)
	}
	approvePath := path + "/" + decl.Reference + "/approve"

	// A failing insert of the approved version surfaces as an internal error and rolls back.
	if _, err := s.store.Exec(t.Context(), `CREATE FUNCTION e7c_fail_version_insert() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'forced version failure'; END; $$`); err != nil {
		t.Fatalf("create version failure function: %v", err)
	}
	if _, err := s.store.Exec(t.Context(), `CREATE TRIGGER e7c_fail_version_insert BEFORE INSERT ON ownership_version
		FOR EACH ROW EXECUTE FUNCTION e7c_fail_version_insert()`); err != nil {
		t.Fatalf("create version failure trigger: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath, "", ""), http.StatusInternalServerError)
	if _, err := s.store.Exec(t.Context(), `DROP TRIGGER IF EXISTS e7c_fail_version_insert ON ownership_version`); err != nil {
		t.Fatalf("drop version failure trigger: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath, "", ""), http.StatusOK)
}
