package registration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/protected"
)

func TestE7cOwnershipModelHelpers(t *testing.T) {
	t.Parallel()
	if partyQualifies(OwnershipParty{OwnershipPercent: "abc"}, 25) {
		t.Fatal("invalid percent qualified")
	}
	if partyQualifies(OwnershipParty{VotingPercent: ""}, 25) {
		t.Fatal("empty voting percent qualified")
	}
	if !partyQualifies(OwnershipParty{VotingPercent: "25"}, 25) {
		t.Fatal("voting threshold did not qualify")
	}
	if !partyQualifies(OwnershipParty{EffectiveControl: true}, 100) {
		t.Fatal("effective control did not qualify")
	}
	if _, ok := hundredthsOf("1.2.3"); ok {
		t.Fatal("three-part percent parsed")
	}
	if _, ok := hundredthsOf("a"); ok {
		t.Fatal("non-digit whole parsed")
	}
	if _, ok := hundredthsOf(".5"); ok {
		t.Fatal("empty whole parsed")
	}
	if _, ok := hundredthsOf("1.x"); ok {
		t.Fatal("non-digit fraction parsed")
	}
	if _, ok := atoi("12a"); ok {
		t.Fatal("non-digit parsed")
	}
	if v, ok := atoi("12"); !ok || v != 12 {
		t.Fatalf("atoi = %d/%v, want 12/true", v, ok)
	}
	if partyQualifies(OwnershipParty{OwnershipPercent: "1.234"}, 1) {
		t.Fatal("three-digit fraction qualified")
	}
	if !partyQualifies(OwnershipParty{OwnershipPercent: "2.5"}, 2) {
		t.Fatal("one-digit fraction at threshold did not qualify")
	}
	if partyQualifies(OwnershipParty{OwnershipPercent: "2.5"}, 3) {
		t.Fatal("one-digit fraction below threshold qualified")
	}
}

func TestE7cOwnershipSubmitRefusalsAndErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7cApproveCompany(t, s)
	tin := app.Taxpayer.TIN
	path := "/api/v1/taxpayers/" + tin + "/ownership-declarations"
	body := mustJSON(t, map[string]any{"entity_kind": "entity", "declarations": []any{
		map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada", "ownership_percent": "25"}}})
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, "/api/v1/taxpayers/000000000/ownership-declarations", body, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, body, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost, path, body, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, body, ""), http.StatusOK)

	savedKey := s.svc.protectedKey
	s.svc.protectedKey = protected.Key{}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, body, ""), http.StatusInternalServerError)
	s.svc.protectedKey = savedKey

	installTriggerFailure(t, s.store, "e7c_fail_submit", ownershipActionSubmitted)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, body, ""), http.StatusInternalServerError)
	if _, err := s.store.Exec(t.Context(), `DROP TRIGGER IF EXISTS e7c_fail_submit ON history_record`); err != nil {
		t.Fatalf("drop submit trigger: %v", err)
	}
}

func TestE7cOwnershipApproveAndExportFailurePaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7cApproveCompany(t, s)
	tin := app.Taxpayer.TIN
	base := "/api/v1/taxpayers/" + tin + "/ownership-declarations"
	body := mustJSON(t, map[string]any{"entity_kind": "entity", "declarations": []any{
		map[string]any{"role": "shareholder", "identifier_absence_reason": "Not issued", "full_name": "Ada", "ownership_percent": "25"}}})
	submitted := s.request(t, tokenMakerA, http.MethodPost, base, body, "")
	assertStatus(t, submitted, http.StatusOK)
	var decl OwnershipDeclaration
	if err := json.Unmarshal(submitted.Body.Bytes(), &decl); err != nil {
		t.Fatalf("decode declaration: %v", err)
	}
	approvePath := base + "/" + decl.Reference + "/approve"

	installTriggerFailure(t, s.store, "e7c_fail_approve_history", ownershipActionApproved)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath, "", ""), http.StatusInternalServerError)
	if _, err := s.store.Exec(t.Context(), `DROP TRIGGER IF EXISTS e7c_fail_approve_history ON history_record`); err != nil {
		t.Fatalf("drop approve trigger: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath, "", ""), http.StatusOK)

	// Corrupt latest version payload makes export fail while opening protected data.
	if _, err := s.store.Exec(t.Context(), `INSERT INTO ownership_version
		 (taxpayer, version, declaration, party, entity_kind, pack_version,
		  threshold_percent, payload_ciphertext, approved_by, approved_at)
		 VALUES ($1, 2, $2, (SELECT party FROM taxpayer WHERE reference = $1),
		  'entity', 'EXAMPLE-1', 25, $3, 'principal-checker-a', $4)`,
		app.TaxpayerRef, decl.Reference, []byte("bad"), fixedInstant); err != nil {
		t.Fatalf("insert corrupt version: %v", err)
	}
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodGet, "/api/v1/taxpayers/"+tin+"/ownership-export", "", ""), http.StatusInternalServerError)

}
