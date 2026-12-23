package registration

import (
	"net/http"
	"testing"
)

func TestE13lImmediateOwnershipMatchesSubmittedRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "organisation", purposeFull, validOrganisation())
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	attempts := listProviderAttempts(t, s, app.Reference, "ownership")
	if app.State != StateSubmitted || len(attempts) != 1 || attempts[0].Revision != app.Revision || attempts[0].Outcome != passed || attempts[0].BasisReference != s.pack.Edition+"/Example 10" {
		t.Fatalf("state %s holds %v ownership attempts %+v", app.State, app.Holds, attempts)
	}
}

func TestE13lDelayedContactChecksCannotClearCorrection(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	providers := []string{"telecom", "utility"}
	for _, provider := range providers {
		s.svc.simulations[provider] = simulation{fault: pendingCheck}
	}
	p := validIndividual()
	ref := createDraft(t, s, tokenOwner, "individual", purposeFull, p).Reference
	rec := submitDraft(t, s, tokenOwner, ref, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateHeld || len(app.Holds) != 2 {
		t.Fatalf("initial holds %v", app.Holds)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "correct contact"), ""), http.StatusOK)
	p["contact"].(map[string]any)["phone"] = "+12345679"
	p["addresses"].([]any)[0].(map[string]any)["first_line"] = "2 Corrected St"
	rec = s.request(t, tokenOwner, http.MethodPost, revisePath(ref), mustJSON(t, map[string]any{"revision": 1, "reason": "correct contact", "profile": p}), "")
	assertStatus(t, rec, http.StatusOK)
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 2, ""), http.StatusOK)
	for _, provider := range providers {
		rec := postVerificationResult(t, s, tokenService, ref, r11cResult(1, 1, 1, provider, passed))
		assertStatus(t, rec, http.StatusConflict)
		attempts := listProviderAttempts(t, s, ref, provider)
		if len(attempts) != 2 || attempts[0].Outcome != pendingCheck || attempts[1].Revision != 2 || attempts[1].Outcome != pendingCheck {
			t.Fatalf("attempts %+v", attempts)
		}
	}
	app := decodeApp(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+ref, "", ""))
	if app.State != StateHeld || !hasHold(app, "telecom_verification_pending") || !hasHold(app, "utility_verification_pending") {
		t.Fatalf("corrected holds %v", app.Holds)
	}
}

func TestE13lOnlyAuthorisedFieldsReachReceivers(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for i, g := range s.pack.Grants {
		switch g.Recipient {
		case ownershipProvider, telecomProvider, utilityProvider:
			s.pack.Grants[i].Fields = []string{"registered_name"}
			s.svc.simulations[g.Recipient] = simulation{fault: pendingCheck}
		}
	}
	draft := createDraft(t, s, tokenOwner, "organisation", purposeFull, validOrganisation())
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	for provider, fields := range map[string]string{
		ownershipProvider: "company_number,incorporation_country,ownership_digest",
		telecomProvider:   "phone",
		utilityProvider:   "country,first_line,locality",
	} {
		attempts := listProviderAttempts(t, s, app.Reference, provider)
		if len(attempts) != 1 || attempts[0].Outcome != blocked || attempts[0].Reason != "field_not_permitted" || !hasHold(app, verificationHoldReason(provider, false)) {
			t.Fatalf("%s attempts %+v holds %v", provider, attempts, app.Holds)
		}
		got := scalarString(t, s.store, `SELECT array_to_string(changed_fields, ',') FROM history_record
    WHERE target=$1 AND action='exchange_dispatch' AND outcome='withheld'`, "exchange:"+provider)
		if got != fields {
			t.Fatalf("%s sent fields %q want %q", provider, got, fields)
		}
	}
}

func TestE13lQueuedOwnershipKeepsDispatchGrant(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.svc.simulations[ownershipProvider] = simulation{fault: pendingCheck}
	ref := createDraft(t, s, tokenOwner, "organisation", purposeFull, validOrganisation()).Reference
	rec := submitDraft(t, s, tokenOwner, ref, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if !hasHold(decodeApp(t, rec), verificationHoldReason(ownershipProvider, false)) {
		t.Fatal("missing ownership hold")
	}
	untrusted := r11cResult(1, 1, 1, ownershipProvider, passed)
	untrusted["basis_reference"] = "untrusted"
	assertStatus(t, postVerificationResult(t, s, tokenService, ref, untrusted), http.StatusBadRequest)
	rec = postVerificationResult(t, s, tokenService, ref, r11cResult(1, 1, 1, ownershipProvider, passed))
	assertStatus(t, rec, http.StatusOK)
	receipt := decodeCheckReceipt(t, rec)
	if a := receipt.Attempt; !receipt.Applied || a.BasisReference != s.pack.Edition+"/Example 10" || a.Outcome != passed {
		t.Fatalf("receipt %+v", receipt)
	}
	if got := listProviderAttempts(t, s, ref, ownershipProvider); len(got) != 1 || got[0].BasisReference != s.pack.Edition+"/Example 10" {
		t.Fatalf("stored ownership attempts %+v", got)
	}
	app := decodeApp(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+ref, "", ""))
	if app.State != StateSubmitted || len(app.Holds) != 0 {
		t.Fatalf("state %s holds %v", app.State, app.Holds)
	}
}

func TestE13lDifferentDeclarationDoesNotMatch(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := validOrganisation()
	p["ownership"].([]map[string]any)[0]["identifier"] = "M02"
	ref := createDraft(t, s, tokenOwner, "organisation", purposeFull, p).Reference
	rec := submitDraft(t, s, tokenOwner, ref, 1, "")
	assertStatus(t, rec, http.StatusOK)
	attempts := listProviderAttempts(t, s, ref, ownershipProvider)
	if len(attempts) != 1 || attempts[0].Outcome != failed || !hasHold(decodeApp(t, rec), verificationHoldReason(ownershipProvider, false)) {
		t.Fatalf("changed ownership attempts %+v", attempts)
	}
}

func TestE13lUnknownRegistryRecordsNeverPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		provider string
		fields   map[string]string
	}{
		{telecomProvider, map[string]string{channelPhone: "+10000000"}},
		{utilityProvider, map[string]string{"country": "HOME", "locality": "Town", "first_line": "Unknown Road"}},
		{utilityProvider, map[string]string{"country": "HOME", "locality": "Elsewhere", "first_line": "1 Main St"}},
		{ownershipProvider, map[string]string{fieldIncorporationCountry: "UNKNOWN", fieldCompanyNumber: "00001234"}},
		{ownershipProvider, map[string]string{fieldIncorporationCountry: "HOME", fieldCompanyNumber: "00000000"}},
		{ownershipProvider, map[string]string{fieldIncorporationCountry: "HOME", fieldCompanyNumber: "00004321", fieldOwnershipDigest: "different"}},
	} {
		if exampleSimulations()[tc.provider].match(tc.fields) {
			t.Errorf("%s matched unknown record", tc.provider)
		}
	}
}
