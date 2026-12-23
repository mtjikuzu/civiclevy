package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

const eidProofToken = "PROOF12345"

// writeEIDAssertion writes one locally provisioned identity assertion in the
// directory the production wiring reads from CIVICLEVY_EID_DIR.
func writeEIDAssertion(t *testing.T, dir, handle string, claims map[string]any) {
	t.Helper()
	data, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("encode EID assertion %s: %v", handle, err)
	}
	if err := os.WriteFile(filepath.Join(dir, handle+".json"), data, 0o600); err != nil {
		t.Fatalf("write EID assertion %s: %v", handle, err)
	}
}

// registerApprovedEIDIndividual creates a digital-identity draft, completes
// its mutable profile, submits it and gets it approved through the production
// routes. The verified identity claims stay locked and skip manual review.
func registerApprovedEIDIndividual(t *testing.T, a *app, token, assertion string, profile map[string]any) approvedTaxpayer {
	t.Helper()
	body := journeyBody(t, "create EID draft", map[string]any{
		"kind": "individual", "purpose": "full", "eid_assertion": assertion, "profile": map[string]any{},
	})
	created := journeyCall(t, a, "create EID draft", http.MethodPost, "/api/v1/parties/drafts", token, body)
	journeyStatus(t, "create EID draft", created, http.StatusCreated)
	var draft draftResponse
	journeyDecode(t, "create EID draft", created, &draft)
	requireJourneyTrue(t, "EID draft reference", draft.Reference != "")

	revised := journeyCall(t, a, "complete EID draft", http.MethodPut,
		"/api/v1/parties/drafts/"+draft.Reference, token,
		journeyBody(t, "complete EID draft", map[string]any{"revision": draft.Revision, "profile": profile}))
	journeyStatus(t, "complete EID draft", revised, http.StatusOK)
	journeyDecode(t, "complete EID draft", revised, &draft)

	submitted := journeyCall(t, a, "submit EID registration", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", token,
		journeyBody(t, "submit EID registration", map[string]any{"revision": draft.Revision}))
	journeyStatus(t, "submit EID registration", submitted, http.StatusOK)
	var pending applicationResponse
	journeyDecode(t, "submit EID registration", submitted, &pending)
	requireJourneyEqual(t, "EID submitted state", pending.State, "submitted")

	approved := journeyCall(t, a, "approve EID registration", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/approve", testTokenCheckerA, mustApprove(pending.Revision))
	journeyStatus(t, "approve EID registration", approved, http.StatusOK)
	var completed applicationResponse
	journeyDecode(t, "approve EID registration", approved, &completed)
	requireJourneyTrue(t, "EID approved taxpayer", completed.Party != "" && completed.Taxpayer != nil &&
		completed.Taxpayer.TIN != "" && completed.Taxpayer.Status == "active")
	return approvedTaxpayer{
		Application: completed,
		Reference:   draft.Reference,
		Party:       completed.Party,
		TIN:         completed.Taxpayer.TIN,
	}
}

// eidIndividualProfile returns the mutable profile fields for an EID-verified
// individual whose verified identity claims are filled by the read-only claim
// binding on create.
func eidIndividualProfile(claims map[string]any, profile map[string]any) map[string]any {
	p := validIndividualProfile()
	p["given_names"] = claims["given_names"]
	p["family_name"] = claims["family_name"]
	p["birth_date"] = claims["birth_date"]
	p["gender"] = claims["gender"]
	p["nationality"] = claims["citizenship"]
	p["vital_status"] = claims["vital_status"]
	p["identity"] = map[string]any{
		"document_kind":   claims["document_kind"],
		"issuing_country": claims["issuing_country"],
		"document_number": claims["document_number"],
	}
	p["evidence"] = map[string]any{"reference": claims["evidence_token"]}
	for key, value := range profile {
		p[key] = value
	}
	return p
}

func eidClaims(document, given, family, birth, gender string) map[string]any {
	return map[string]any{
		"verified": true, "principal": "principal-applicant-2", "subject": "eid-" + document,
		"given_names": given, "family_name": family, "birth_date": birth,
		"gender": gender, "citizenship": "HOME", "vital_status": "alive",
		"document_kind": "card", "issuing_country": "HOME", "document_number": document,
		"evidence_token": eidProofToken,
	}
}
