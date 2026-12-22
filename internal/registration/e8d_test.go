package registration

import (
	"encoding/json"
	"testing"
	"time"
)

const (
	bankAction    = "walk_in_bank_change"
	bankDraftPath = "/api/v1/parties/drafts"
)

func bankClient(t *testing.T, signed bool) delegationFixture {
	t.Helper()
	mc := &mutableClock{at: fixedInstant}
	s := newTestServerAt(t, e8aReferencePack(t), mc)
	client := approveIndividual(t, s)
	rep := e8bApproveAs(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper"))
	agent := e8bRegisterAgent(t, s, tokenOther, rep.Taxpayer.TIN, "PR-000001")
	mc.Set(time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC))
	path := e8bMandatePath(client.Taxpayer.TIN)
	offer := map[string]any{"representative": agent.Reference, "actions": []string{"read_profile", "file_vat_return"}, "tax_types": []string{"vat", "paye"}, "valid_from": "2027-01-01", "valid_until": "2028-01-01"}
	if signed {
		offer["actions"] = []string{bankAction}
		assertStatus(t, s.request(t, tokenOwner, "POST", path, mustJSON(t, offer), ""), 403)
		offer["step_up_proof"] = "taxpayer-signature-proof"
	}
	rec := s.request(t, tokenOwner, "POST", path, mustJSON(t, offer), "")
	assertStatus(t, rec, 200)
	path += "/" + decodeMandate(t, rec.Body.Bytes()).Reference
	rec = s.request(t, tokenOther, "POST", path+"/accept", "{}", "")
	assertStatus(t, rec, 200)
	return delegationFixture{s, mc, client, decodeMandate(t, rec.Body.Bytes()), path}
}

func (f delegationFixture) captureBank(t *testing.T, change bool, status int) string {
	t.Helper()
	profile := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	if change {
		profile["bank_reference"] = e2fWalkInBankToken
	} else {
		profile = withAddress(profile, "2 Walk Address Road")
	}
	body := mustJSON(t, map[string]any{"kind": "individual", "purpose": PurposeProfileAmendment, "subject_party": f.client.Party, "profile": profile,
		"walk_in": map[string]any{"representative": f.mandate.RepresentativeAgent, "digital_bank_authority_reference": f.mandate.Reference}})
	rec := f.request(t, tokenMakerA, "POST", bankDraftPath, body, "")
	assertStatus(t, rec, status)
	if status != 201 {
		return ""
	}
	var d struct{ Reference string }
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	uploadWalkProofs(t, f.testServer, d.Reference)
	return d.Reference
}

func (f delegationFixture) checkReadOnly(t *testing.T, ref string, want bool) {
	t.Helper()
	rec := f.request(t, tokenMakerA, "GET", bankDraftPath+"/"+ref, "", "")
	assertStatus(t, rec, 200)
	var d struct {
		Permissions struct {
			ReadOnly *bool `json:"bank_reference_read_only"`
		} `json:"field_permissions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil || d.Permissions.ReadOnly == nil || *d.Permissions.ReadOnly != want {
		t.Fatalf("want bank read-only %v, got %+v: %v", want, d, err)
	}
}

func bankSubmitBody(t *testing.T, ref string) string {
	t.Helper()
	return walkInSubmitBody(t, walkInPayload([]string{"REPIDENT001", "REPIDENT002"}, []string{"POA12345678"}, true, ref),
		map[string]any{"step_up_proof": "step-up-proof-123", "evidence_references": []string{"BANKPROOF12345"}})
}

func TestE8dViewingAndFilingOnlyLocksBankAndDeniesCIT(t *testing.T) {
	t.Parallel()
	f := bankClient(t, false)
	f.captureBank(t, true, 403)
	ref := f.captureBank(t, false, 201)
	f.checkReadOnly(t, ref, true)
	// Identity and attorney evidence permit the address amendment only.
	e2mForceReview(f.testServer)
	body := walkInSubmitBody(t, walkInPayload([]string{"REPIDENT001", "REPIDENT002"}, []string{"POA12345678"}, true, f.mandate.Reference), nil)
	assertStatus(t, f.request(t, tokenMakerA, "POST", submitPath(ref), body, ""), 200)
	if scalarInt(t, f.store, `SELECT count(*) FROM walk_in_authority WHERE application=$1 AND NOT digital_bank_authority AND cardinality(identity_evidence_references)=2 AND cardinality(power_of_attorney_references)=1`, ref) != 1 {
		t.Fatal("identity proofs or viewing mandate granted bank authority")
	}
	assertStatus(t, f.request(t, tokenOther, "POST", f.path+"/profile-amendments", `{"profile":{"bank_reference":"BANK0001"}}`, ""), 403)
	assertStatus(t, f.request(t, tokenOther, "POST", f.path+"/tax-types", `{"selections":[{"type":"cit"}]}`, ""), 403)
}

func TestE8dRevokedOneSecondBeforeApproval(t *testing.T) {
	t.Parallel()
	f := bankClient(t, true)
	allowBankTokenForProof(t, f.testServer, e2fWalkInBankToken, "PROOF12345")
	ref := f.captureBank(t, true, 201)
	f.checkReadOnly(t, ref, false)
	assertStatus(t, f.request(t, tokenMakerA, "POST", submitPath(ref), bankSubmitBody(t, f.mandate.Reference), ""), 200)
	f.revokeBank(t)
	assertStatus(t, f.request(t, tokenCheckerA, "POST", approvePath(ref), reviewApproveBody(t, 1), ""), 403)
	if effectiveBank(t, f.testServer, f.client.Party, 1) != "BANKREF12345" || scalarInt(t, f.store, "SELECT revision FROM party WHERE reference=$1", f.client.Party) != 1 {
		t.Fatal("bank changed despite revocation")
	}
}

func (f delegationFixture) revokeBank(t *testing.T) {
	t.Helper()
	assertStatus(t, f.request(t, tokenOwner, "POST", f.path+"/revoke", `{"reason":"client revoked"}`, ""), 200)
	f.clock.Set(f.clock.Now().Add(time.Second))
}

func TestE8dBankCaptureWithoutAuthority(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	client := approveIndividual(t, s)
	profile := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	profile["bank_reference"] = e2fWalkInBankToken
	body := mustJSON(t, map[string]any{"kind": "individual", "purpose": PurposeProfileAmendment, "subject_party": client.Party, "profile": profile})
	assertStatus(t, s.request(t, tokenMakerA, "POST", bankDraftPath, body, ""), 403)
}

func TestE8dRechecksAtSubmissionAndOnDraftReload(t *testing.T) {
	t.Parallel()
	f := bankClient(t, true)
	ref := f.captureBank(t, true, 201)
	for _, forged := range []string{"", "MANDATE00001"} {
		assertStatus(t, f.request(t, tokenMakerA, "POST", submitPath(ref), bankSubmitBody(t, forged), ""), 403)
	}
	assertStatus(t, f.request(t, tokenOther, "POST", f.path+"/profile-amendments", `{"profile":{"bank_reference":"BANK0001"}}`, ""), 403)
	f.revokeBank(t)
	f.checkReadOnly(t, ref, true)
	assertStatus(t, f.request(t, tokenMakerA, "POST", submitPath(ref), bankSubmitBody(t, f.mandate.Reference), ""), 403)
	assertE2fDraftUnchanged(t, f.testServer, ref, f.client.Party)
	assertE2fNoAuthorityRows(t, f.testServer, ref)
}

func TestE8dExpiredOrMismatchedMandateCannotCapture(t *testing.T) {
	t.Parallel()
	f := bankClient(t, true)
	wrong := f
	wrong.mandate.RepresentativeAgent = "another-agent"
	wrong.captureBank(t, true, 403)
	f.clock.Set(time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC))
	f.captureBank(t, true, 403)
}

func TestE8dRevisionsCheckBankRemoval(t *testing.T) {
	t.Parallel()
	f := bankClient(t, true)
	ref := f.captureBank(t, false, 201)
	profile := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	delete(profile, "bank_reference")
	body := mustJSON(t, map[string]any{"revision": 1, "profile": profile})
	f.revokeBank(t)
	assertStatus(t, f.request(t, tokenMakerA, "PUT", bankDraftPath+"/"+ref, body, ""), 403)
	assertStatus(t, f.request(t, tokenMakerA, "POST", revisePath(ref), body, ""), 403)
	assertE2fDraftUnchanged(t, f.testServer, ref, f.client.Party)
}
