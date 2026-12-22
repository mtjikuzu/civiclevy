package registration

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const turnoverProof = "TURNOVERPROOF"

func TestE13wDirectVATMissingProofRefusesEntireBatch(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	profile["annual_turnover"] = "500000.00"
	app := approveBusinessDraft(t, s, createDraftWithSelections(t, s, profile, []any{}))
	body := requestTaxTypesBody(t, []any{map[string]any{"type": "income_tax"}, map[string]any{"type": "vat"}})
	rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN), body, "")
	assertStatus(t, rec, 422)
	if !strings.Contains(rec.Body.String(), turnoverProof) || scalarInt(t, s.store, "SELECT count(*) FROM type_registration") != 0 {
		t.Fatal(rec.Body)
	}
}

func TestE13wVoluntaryVATMissingProofBlocksSupervisor(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := individualWith("000000001", "Ada", "Lovelace")
	profile["annual_turnover"] = "100000.00"
	d := createDraftWithSelections(t, s, profile, []any{map[string]any{"type": "vat", "voluntary": true}})
	rec := submitDraft(t, s, tokenOwner, d.Reference, 1, "")
	assertStatus(t, rec, 422)
	if !strings.Contains(rec.Body.String(), turnoverProof) {
		t.Fatal(rec.Body)
	}
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, approvePath(d.Reference), approveBody(t, 1), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(d.Reference), approveBody(t, 1), ""), http.StatusConflict)
}

func TestE13wVoluntaryVATRequiresVerificationBeforeJulyStart(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	useMutableClock(t, s).Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	startPolicy(t, s, countrypack.TaxTypeVAT).VATStartMonths = new(1)
	profile := validIndividual()
	profile["annual_turnover"] = "100000.00"
	app := approveBusinessDraft(t, s, createDraftWithSelections(t, s, profile, []any{}))
	tin := app.Taxpayer.TIN
	uploadProof(t, s, tokenOwner, app.Reference, 1, turnoverProof, samplePDF)
	reg := createLaterTypeBatch(t, s, tokenOwner, tin, map[string]any{"type": "vat", "voluntary": true}).Registrations[0]
	approve := func(status int) {
		t.Helper()
		rec := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, reg.Reference, "approve"), approveBody(t, 1), "")
		assertStatus(t, rec, status)
	}
	approve(422)
	evidenceAction(t, s, app.Reference, turnoverProof, "verify", "", 200)
	approve(200)
	if got := loadTypeRegistrationByRef(t, s, tin, reg.Reference); got.EffectiveStart != "2026-07-01" {
		t.Fatal(got)
	}
}

func verifiedTurnoverProof(t *testing.T, s *testServer, id string) {
	t.Helper()
	uploadProof(t, s, tokenOwner, id, 1, turnoverProof, samplePDF)
	evidenceAction(t, s, id, turnoverProof, "verify", "", 200)
}

func TestE13wOnboardingRequiresEveryDocumentReviewed(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	cat := &s.pack.Evidence.Catalogues[0]
	cat.Entries = append(cat.Entries, countrypack.EvidenceRule{Action: countrypack.TypeApplicationAction, PartyKind: "individual", Channel: channelSelfService, TaxType: "paye", Outcome: countrypack.TaxOutcomeDirectlyEligible, Kinds: []string{"PAYROLLPROOF"}, Mandatory: new(true)})
	d := createDraftWithSelections(t, s, validIndividual(), []any{map[string]any{"type": "vat", "voluntary": true}, map[string]any{"type": "paye"}})
	if len(d.Eligibility) != 2 || len(d.Eligibility[1].RequiredEvidence) != 1 || d.Eligibility[1].RequiredEvidence[0][0] != "PAYROLLPROOF" {
		t.Fatal(d.Eligibility)
	}
	verifiedTurnoverProof(t, s, d.Reference)
	uploadProof(t, s, tokenOwner, d.Reference, 1, "PAYROLLPROOF", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOwner, d.Reference, 1, ""), http.StatusOK)
	approve := func(status int) {
		t.Helper()
		rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(d.Reference), reviewApproveBody(t, 1), "")
		assertStatus(t, rec, status)
		if status == 422 && !strings.Contains(rec.Body.String(), "PAYROLLPROOF") {
			t.Fatal(rec.Body)
		}
	}
	approve(422)
	evidenceAction(t, s, d.Reference, "PAYROLLPROOF", "verify", "", 200)
	approve(200)
}

func TestE13wExpiredProofBlocksPendingOnboardingVAT(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clock := useMutableClock(t, s)
	d := createDraftWithSelections(t, s, validIndividual(), []any{map[string]any{"type": "vat", "voluntary": true}})
	expiry := fixedInstant.AddDate(0, 0, 1)
	body := mustJSON(t, map[string]any{"revision": 1, "reference": turnoverProof, "media_type": "application/pdf", "content": []byte(samplePDF), "expires_on": expiry.Format(time.DateOnly)})
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, draftBase+d.Reference+"/evidence", body, ""), http.StatusCreated)
	evidenceAction(t, s, d.Reference, turnoverProof, "verify", "", 200)
	assertStatus(t, submitDraft(t, s, tokenOwner, d.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(d.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	clock.Set(expiry)
	path := typeActionPath(app.Taxpayer.TIN, app.TypeRegistrations[0].Reference, "approve")
	rec = s.request(t, tokenCheckerA, http.MethodPost, path, approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "unverified_evidence") {
		t.Fatal(rec.Body)
	}
}
