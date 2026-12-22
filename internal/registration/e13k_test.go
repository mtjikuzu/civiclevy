package registration

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func submitDigital(t *testing.T, s *testServer, role string) string {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "organisation", digitalPurpose, digitalProfile(role))
	uploadProof(t, s, tokenOwner, draft.Reference, 1, "PROOF12345", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	return draft.Reference
}

func TestE13kIndependentReviewIssuesOneScopedTINAt47ActiveHours(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"supplier", "deemed_marketplace"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			mc := useMutableClock(t, s)
			ref := submitDigital(t, s, role)
			assertReviewClaim(t, s, "")
			mc.Set(fixedInstant.Add(47 * time.Hour))
			approve := func() Application {
				rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), "digital-approval")
				assertStatus(t, rec, http.StatusOK)
				return decodeApp(t, rec)
			}
			app := approve()
			if app.Taxpayer == nil || app.Taxpayer.TIN == "" || !app.Taxpayer.SimplifiedVATOnly {
				t.Fatal("missing scoped TIN")
			}
			if approve().Taxpayer.TIN != app.Taxpayer.TIN || scalarInt(t, s.store, "SELECT count(*) FROM taxpayer") != 1 {
				t.Fatal("expected single TIN on replay")
			}
			c := digitalClock(t, s, ref)
			if c.State != ProcessingStateStopped || c.ActiveHours != 47 || c.DigitalVATRemainingSeconds != 3600 {
				t.Fatal(c)
			}
			assertDigitalObligations(t, s, app.Taxpayer.TIN)
		})
	}
}

func digitalClock(t *testing.T, s *testServer, ref string) *ProcessingClock {
	t.Helper()
	rec := s.request(t, tokenSupervisor, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec).ProcessingClock
}

func assertDigitalObligations(t *testing.T, s *testServer, tin string) {
	t.Helper()
	if scalarInt(t, s.store, "SELECT count(*) FROM type_registration WHERE type='vat' AND state='active'") != 1 || scalarInt(t, s.store, "SELECT count(*) FROM type_registration") != 1 {
		t.Fatal("expected only active simplified VAT")
	}
	view := decodeView(t, s.request(t, tokenAuditorA, http.MethodGet, "/api/v1/taxpayers/"+tin, "", ""))
	if !view.Taxpayer.SimplifiedVATOnly {
		t.Fatal("scope missing from dossier")
	}
	signals := map[string]string{}
	for _, signal := range view.FilingSignals {
		signals[signal.TaxType] = signal.State
	}
	rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin)+"/evaluate", "{}", "")
	assertStatus(t, rec, http.StatusOK)
	var evaluation TaxChoiceEvaluation
	if err := decodeJSONBody(t, rec, &evaluation); err != nil {
		t.Fatal(err)
	}
	for _, decision := range evaluation.Eligibility {
		if decision.Type == countrypack.TaxTypeVAT {
			if decision.Outcome != countrypack.TaxOutcomeDirectlyEligible || signals[decision.Type] != FilingSignalActive {
				t.Fatal(decision, signals)
			}
			continue
		}
		if decision.Outcome != countrypack.TaxOutcomeRefused || signals[decision.Type] != FilingSignalSuppressed {
			t.Fatal(decision, signals)
		}
		body := requestTaxTypesBody(t, []countrypack.TaxChoice{{Type: decision.Type}})
		assertStatus(t, s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), body, ""), http.StatusUnprocessableEntity)
	}
	if len(evaluation.Eligibility) != len(s.pack.Taxes.Types) {
		t.Fatal(evaluation)
	}
}

func TestE13kEvidenceThenAdvicePreserve46HoursAndEscalateOnce(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	ref := submitDigital(t, s, "supplier")
	mc.Set(fixedInstant.Add(46 * time.Hour))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "confirm settlement"), ""), http.StatusOK)
	mc.Set(fixedInstant.Add(50 * time.Hour))
	body := mustJSON(t, map[string]any{"revision": 1, "profile": digitalProfile("supplier")})
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(ref), body, ""), http.StatusOK)
	uploadProof(t, s, tokenOwner, ref, 2, "PROOF12345", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 2, ""), http.StatusOK)
	referral := openReferralFor(t, s, ref, "Which jurisdiction?")
	mc.Set(fixedInstant.Add(53 * time.Hour))
	opinion := mustJSON(t, map[string]any{"revision": 2, "opinion": "Confirmed", "evidence_references": []string{"PROOF12345"}, "attachment_digests": map[string]string{"PROOF12345": legalDigest}})
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, legalOpinionPath(referral.Reference), opinion, ""), http.StatusOK)
	c := digitalClock(t, s, ref)
	if c.State != ProcessingStateActive || c.ActiveHours != 46 || c.OnHoldHours != 7 || c.DigitalVATRemainingSeconds != 7200 {
		t.Fatal(c)
	}
	for range 2 {
		e3aRunDaily(t, s.svc, "digital-risk")
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM task_notice WHERE case_ref=$1 AND deadline=$2 AND escalation_state='escalated'", ref, fixedInstant.Add(55*time.Hour)) != 1 {
		t.Fatal("missing or repeated risk escalation")
	}
}

func TestE13kPackDeadlineWarnsBeforeBreachWithoutBypassingReview(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.pack.Processing.DigitalVatDeadlineHours = 30
	mc := useMutableClock(t, s)
	ref := submitDigital(t, s, "supplier")
	const action = "digital_vat_review"
	checkEscalations(t, s, ref, action, 0)
	runDeadlineJob(t, s, mc, fixedInstant.Add(13*time.Hour))
	checkEscalations(t, s, ref, action, 1)
	assertNoOverdue(t, s, tokenSupervisor)
	runDeadlineJob(t, s, mc, fixedInstant.Add(37*time.Hour))
	checkEscalations(t, s, ref, reviewAction, 1)
	rec := s.request(t, tokenSupervisor, http.MethodGet, overduePath, "", "")
	assertStatus(t, rec, http.StatusOK)
	if apps := decodeQueue(t, rec); len(apps) != 1 || apps[0].Reference != ref || apps[0].Taxpayer != nil {
		t.Fatal("expected outstanding review")
	}
}

func TestE13kOverlappingHoldsResumeOnlyAfterLastResponse(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	ref := submitDigital(t, s, "supplier")
	mc.Set(fixedInstant.Add(46 * time.Hour))
	referral := openReferralFor(t, s, ref, "Which jurisdiction?")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "confirm settlement"), ""), http.StatusOK)
	mc.Set(fixedInstant.Add(49 * time.Hour))
	e12dRecordLegalOpinion(t, s, referral.Reference)
	runDeadlineJob(t, s, mc, fixedInstant.Add(50*time.Hour))
	if c := digitalClock(t, s, ref); c.State != ProcessingStatePaused || c.OnHoldHours != 4 || c.ActiveHours != 46 {
		t.Fatal(c)
	}
	checkEscalations(t, s, ref, "digital_vat_review", 0)
	body := mustJSON(t, map[string]any{"revision": 1, "profile": digitalProfile("supplier")})
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(ref), body, ""), http.StatusOK)
	uploadProof(t, s, tokenOwner, ref, 2, "PROOF12345", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 2, ""), http.StatusOK)
	mc.Set(fixedInstant.Add(51 * time.Hour))
	if c := digitalClock(t, s, ref); c.State != ProcessingStateActive || c.ActiveHours != 47 || c.OnHoldHours != 4 {
		t.Fatal(c)
	}
	checkEscalations(t, s, ref, "digital_vat_review", 1)
}
