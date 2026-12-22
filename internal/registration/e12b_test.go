package registration

import (
	"net/http"
	"strings"
	"testing"
)

const e12bLEI = "TEST00SYNTHETICAAA22"

func e12bOrgProfile(number, name string) map[string]any {
	profile := validOrganisation()
	profile["company_number"] = number
	profile["registered_name"] = name
	delete(profile, "bank_reference")
	return profile
}

func TestE12bCase1ConcurrentCompanyNumberReservesOneKey(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	first := createDraft(t, s, tokenOwner, "organisation", "full",
		e12bOrgProfile("00001234", "First Name Holdings Ltd"))
	second := createDraft(t, s, tokenOther, "organisation", "full",
		e12bOrgProfile("00001234", "Second Name Trading Ltd"))
	refs := []string{first.Reference, second.Reference}
	tokens := []string{tokenOwner, tokenOther}
	results := e2aRaceSubmissions(t, s, refs, tokens)
	winnerRef := scalarString(t, s.store, `SELECT application FROM identity_record WHERE number = '00001234'`)
	for i, rec := range results {
		assertStatus(t, rec, http.StatusOK)
		if refs[i] != winnerRef {
			assertExactHold(t, s, tokens[i], refs[i], winnerRef)
			if got := scalarInt(t, s.store, `SELECT count(*) FROM review_candidate WHERE application = $1`, refs[i]); got != 1 {
				t.Fatalf("losing controller cases = %d, want 1", got)
			}
		}
	}

	if got := scalarInt(t, s.store, `SELECT count(*) FROM identity_record WHERE kind = 'organisation' AND issuer = 'HOME' AND document_kind = 'company_number' AND number = '00001234'`); got != 1 {
		t.Fatalf("reserved company keys = %d, want 1", got)
	}
	if winnerRef != first.Reference && winnerRef != second.Reference {
		t.Fatalf("unexpected winner %q", winnerRef)
	}
}

func TestE12bCase2(t *testing.T) {
	t.Parallel()
	t.Run("lei", e12bCase2LEI)
	t.Run("bank", e12bCase2Bank)
}

func e12bCase2LEI(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	holder := withAddress(validOrganisation(), "1 Main St")
	holder["trading_name"] = "Lei Holder Co"
	holder["lei"] = e12bLEI
	approved := approveNewProfile(t, s, "organisation", holder)
	if _, err := s.store.Exec(t.Context(), `UPDATE taxpayer SET status = 'dormant' WHERE reference = $1`, approved.TaxpayerRef); err != nil {
		t.Fatalf("set dormant: %v", err)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, approved.TaxpayerRef); got != TaxpayerStatusDormant {
		t.Fatalf("holder status = %q, want dormant", got)
	}
	if got := scalarString(t, s.store, `SELECT profile->>'lei' FROM party_profile_version WHERE party = $1 AND revision = 1`, approved.Party); got != e12bLEI {
		t.Fatalf("holder stored lei = %q", got)
	}

	acceptNewCompany(t, s, "00001239", "Other Trading Ltd", "2020-06-01")
	allowBankTokenForProof(t, s, "BANKNEW22334", "COMPANY12345")
	applicantProfile := e12bOrgProfile("00001239", "Other Trading Ltd")
	applicantProfile["trading_name"] = "Other Trade Co"
	applicantProfile["incorporation_date"] = "2020-06-01"
	applicantProfile["bank_reference"] = "BANKNEW22334"
	applicantProfile["lei"] = e12bLEI
	draft := createDraft(t, s, tokenOwner, "organisation", "full", applicantProfile)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || !hasHold(app, HoldPossibleMatch) {
		t.Fatalf("lei-matching application = state %q holds %v, want held possible_match", app.State, app.Holds)
	}
	if len(app.Candidates) != 0 {
		t.Fatalf("applicant saw candidates: %+v", app.Candidates)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateHeld {
		t.Fatalf("stored state = %q, want held", got)
	}
	if got := scalarString(t, s.store, `SELECT COALESCE(string_agg(criterion || ':' || candidate_application, ','),'') FROM review_candidate WHERE application = $1 AND revision = 1`, draft.Reference); !strings.Contains(got, "lei_equal:"+approved.Reference) {
		t.Fatalf("lei candidate rows = %q, want 1 open lei_equal for %q", got, approved.Reference)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND candidate_application = $2`, draft.Reference, approved.Reference); got != 1 {
		t.Fatalf("lei candidate application link rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows = %d, want only the dormant holder", got)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), ""), http.StatusConflict)
}

func e12bCase2Bank(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	holder := approveIndividual(t, s)
	if got := scalarString(t, s.store, `SELECT profile->>'bank_reference' FROM party_profile_version WHERE party = $1 AND revision = 1`, holder.Party); got != "BANKREF12345" {
		t.Fatalf("holder stored bank = %q", got)
	}

	s.addCivilRecord("000000009", "Grace Hopper")
	applicantProfile := individualWith("000000009", "Grace", "Hopper")
	applicantProfile["bank_reference"] = "BANKREF12345"
	draft := createDraft(t, s, tokenOwner, "individual", "full", applicantProfile)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || !hasHold(app, HoldPossibleMatch) {
		t.Fatalf("bank-matching application = state %q holds %v, want held possible_match", app.State, app.Holds)
	}
	if len(app.Candidates) != 0 {
		t.Fatalf("applicant saw candidates: %+v", app.Candidates)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateHeld {
		t.Fatalf("stored state = %q, want held", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND criterion = 'bank_reference_equal' AND resolution = 'open'`, draft.Reference); got != 1 {
		t.Fatalf("bank candidate rows = %d, want 1 open", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND candidate_application = $2`, draft.Reference, holder.Reference); got != 1 {
		t.Fatalf("bank candidate application link rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows = %d, want only the active holder", got)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), ""), http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after refused approval = %d, want 1", got)
	}
}

func TestE12bNormalizedStoredKeysMatch(t *testing.T) {
	t.Parallel()
	t.Run("bank", e12bNormalizedBankSubtest)
	t.Run("lei", e12bNormalizedLEISubtest)
}

func e12bNormalizedBankSubtest(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	holder := approveIndividual(t, s)
	if _, err := s.store.Exec(t.Context(), `UPDATE party_profile_version SET profile = jsonb_set(profile, '{bank_reference}', to_jsonb('bank-ref 12345'::text)) WHERE party = $1 AND revision = 1`, holder.Party); err != nil {
		t.Fatalf("set formatted bank reference: %v", err)
	}
	if got := scalarString(t, s.store, `SELECT profile->>'bank_reference' FROM party_profile_version WHERE party = $1 AND revision = 1`, holder.Party); got != "bank-ref 12345" {
		t.Fatalf("holder stored bank = %q", got)
	}

	s.addCivilRecord("000000009", "Grace Hopper")
	applicantProfile := individualWith("000000009", "Grace", "Hopper")
	applicantProfile["bank_reference"] = "BANK-REF 12345"
	draft := createDraft(t, s, tokenOwner, "individual", "full", applicantProfile)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || !hasHold(app, HoldPossibleMatch) {
		t.Fatalf("bank-matching application = state %q holds %v, want held possible_match", app.State, app.Holds)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateHeld {
		t.Fatalf("stored state = %q, want held", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND criterion = 'bank_reference_equal' AND resolution = 'open' AND candidate_application = $2`, draft.Reference, holder.Reference); got != 1 {
		t.Fatalf("bank candidate rows = %d, want 1 open for %q", got, holder.Reference)
	}
}

func e12bNormalizedLEISubtest(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	holder := withAddress(validOrganisation(), "1 Main St")
	holder["trading_name"] = "Lei Holder Co"
	holder["lei"] = e12bLEI
	approved := approveNewProfile(t, s, "organisation", holder)
	if _, err := s.store.Exec(t.Context(), `UPDATE taxpayer SET status = 'dormant' WHERE reference = $1`, approved.TaxpayerRef); err != nil {
		t.Fatalf("set dormant: %v", err)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`, approved.TaxpayerRef); got != TaxpayerStatusDormant {
		t.Fatalf("holder status = %q, want dormant", got)
	}
	if _, err := s.store.Exec(t.Context(), `UPDATE party_profile_version SET profile = jsonb_set(profile, '{lei}', to_jsonb('test00synt-hetic aaa22'::text)) WHERE party = $1 AND revision = 1`, approved.Party); err != nil {
		t.Fatalf("set formatted lei: %v", err)
	}
	if got := scalarString(t, s.store, `SELECT profile->>'lei' FROM party_profile_version WHERE party = $1 AND revision = 1`, approved.Party); got != "test00synt-hetic aaa22" {
		t.Fatalf("holder stored lei = %q", got)
	}

	acceptNewCompany(t, s, "00001239", "Other Trading Ltd", "2020-06-01")
	allowBankTokenForProof(t, s, "BANKNEW22334", "COMPANY12345")
	applicantProfile := e12bOrgProfile("00001239", "Other Trading Ltd")
	applicantProfile["trading_name"] = "Other Trade Co"
	applicantProfile["incorporation_date"] = "2020-06-01"
	applicantProfile["bank_reference"] = "BANKNEW22334"
	applicantProfile["lei"] = "TEST00SYNT- HETICAAA22"
	draft := createDraft(t, s, tokenOwner, "organisation", "full", applicantProfile)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || !hasHold(app, HoldPossibleMatch) {
		t.Fatalf("lei-matching application = state %q holds %v, want held possible_match", app.State, app.Holds)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateHeld {
		t.Fatalf("stored state = %q, want held", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND criterion = 'lei_equal' AND resolution = 'open' AND candidate_application = $2`, draft.Reference, approved.Reference); got != 1 {
		t.Fatalf("lei candidate rows = %d, want 1 open for %q", got, approved.Reference)
	}
}

func TestE12bCase3(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	const sharedBank = "BANKCASE0003"
	allowBankTokenForProof(t, s, sharedBank, "PROOF12345")

	firstProfile := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	firstProfile["bank_reference"] = sharedBank
	firstDraft := createDraft(t, s, tokenOwner, "individual", "full", firstProfile)
	assertStatus(t, submitDraft(t, s, tokenOwner, firstDraft.Reference, 1, ""), http.StatusOK)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, firstDraft.Reference); got != StateSubmitted {
		t.Fatalf("first application state = %q, want submitted before holder exists", got)
	}

	s.addCivilRecord("000000009", "Grace Hopper")
	holderProfile := withAddress(individualWith("000000009", "Grace", "Hopper"), "2 Holder Road")
	holderProfile["bank_reference"] = sharedBank
	holderDraft := createDraft(t, s, tokenOther, "individual", "full", holderProfile)
	assertStatus(t, submitDraft(t, s, tokenOther, holderDraft.Reference, 1, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(holderDraft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	holder := decodeApp(t, approveRec)
	if holder.State != StateCompleted || holder.Taxpayer == nil {
		t.Fatalf("holder approval = %+v", holder)
	}

	checkRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(firstDraft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, checkRec, http.StatusConflict)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, firstDraft.Reference); got != StateHeld {
		t.Fatalf("first application state after approval attempt = %q, want held", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND criterion = 'bank_reference_equal' AND resolution = 'open' AND candidate_application = $2`, firstDraft.Reference, holder.Reference); got != 1 {
		t.Fatalf("approval-created bank candidate rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer WHERE party = $1`, holder.Party); got != 1 {
		t.Fatalf("holder taxpayer rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer WHERE tin = $1`, holder.Taxpayer.TIN); got != 1 {
		t.Fatalf("holder TIN rows = %d, want 1", got)
	}

	viewRec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+firstDraft.Reference, "", "")
	assertStatus(t, viewRec, http.StatusOK)
	view := decodeApp(t, viewRec)
	if view.State != StateHeld || len(view.Candidates) != 0 || view.TaxpayerRef != "" {
		t.Fatalf("applicant view = state %q candidates %d taxpayer %q", view.State, len(view.Candidates), view.TaxpayerRef)
	}
	body := viewRec.Body.String()
	for _, forbidden := range []string{holder.Party, holder.Taxpayer.TIN, holder.TaxpayerRef, holder.Owner, "Grace Hopper", "candidate_reference"} {
		if forbidden != "" && strings.Contains(body, forbidden) {
			t.Fatalf("applicant response exposed %q: %s", forbidden, body)
		}
	}
}
