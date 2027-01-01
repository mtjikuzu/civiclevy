package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

type j10eIncomeObligation struct {
	reference, start, end, opens, state, cancelReason string
	revision                                          int
}

func j10eActivateTypes(t *testing.T, a *app, fx approvedTaxpayer, day string) map[string]typeRegistration {
	t.Helper()
	requested := journeyCall(t, a, "request income tax and VAT", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types", testTokenApplicant1,
		journeyBody(t, "request income tax and VAT", map[string]any{"selections": []any{
			map[string]any{"type": "income_tax", "requested_start": day},
			map[string]any{"type": "vat", "requested_start": day},
		}}))
	journeyStatus(t, "request income tax and VAT", requested, http.StatusOK)
	var batch typeRegistrationBatch
	journeyDecode(t, "request income tax and VAT", requested, &batch)
	if len(batch.Registrations) != 2 {
		t.Fatalf("requested tax types = %+v, want income_tax and vat", batch)
	}
	out := map[string]typeRegistration{}
	for _, registration := range batch.Registrations {
		approved := journeyCall(t, a, "approve "+registration.Type, http.MethodPost,
			"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+registration.Reference+"/approve",
			testTokenCheckerA, mustApprove(1))
		journeyStatus(t, "approve "+registration.Type, approved, http.StatusOK)
		var active typeRegistration
		journeyDecode(t, "approve "+registration.Type, approved, &active)
		if active.State != "active" || active.EffectiveStart != day || active.Type != registration.Type {
			t.Fatalf("approved %s = %+v, want active from %s", registration.Type, active, day)
		}
		out[active.Type] = active
	}
	return out
}

func j10eReadIncomeObligations(t *testing.T, a *app, registration string) []j10eIncomeObligation {
	t.Helper()
	rows, err := a.filingStore.Query(t.Context(),
		`SELECT reference, period_start, period_end, opens_on, state, cancel_reason, revision
		 FROM obligation WHERE registration_reference = $1 AND return_type = 'income_annual'
		 ORDER BY period_start`, registration)
	if err != nil {
		t.Fatalf("read income obligations: %v", err)
	}
	defer rows.Close()
	var out []j10eIncomeObligation
	for rows.Next() {
		var o j10eIncomeObligation
		if err := rows.Scan(&o.reference, &o.start, &o.end, &o.opens, &o.state,
			&o.cancelReason, &o.revision); err != nil {
			t.Fatalf("scan income obligation: %v", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate income obligations: %v", err)
	}
	return out
}

func j10eVATObligations(t *testing.T, a *app, registration string) string {
	t.Helper()
	value := readJSONString(t, a.filingStore,
		`SELECT COALESCE(string_agg(concat_ws(':', reference, period_start, period_end,
		            opens_on, state, cancel_reason, revision), ',' ORDER BY period_start), '')
		 FROM obligation WHERE registration_reference = $1 AND return_type = 'vat_monthly'`, registration)
	if value == "" {
		t.Fatal("VAT obligations are empty")
	}
	return value
}

func j10eYearEndSnapshot(t *testing.T, a *app, income, vat string) string {
	t.Helper()
	return j10eVATObligations(t, a, vat) + "|" + j10eReadIncomeObligationsString(t, a, income) +
		"|history=" + readJSONString(t, a.filingStore, `SELECT count(*)::text FROM obligation_history`) +
		"|outbox=" + readJSONString(t, a.filingStore, `SELECT count(*)::text FROM outbox`) +
		"|inbox=" + readJSONString(t, a.filingStore, `SELECT count(*)::text FROM inbox_event`) +
		"|comparisons=" + readJSONString(t, a.filingStore, `SELECT count(*)::text FROM derivation_comparison`) +
		"|year_end_events=" + readJSONString(t, a.store,
		`SELECT count(*)::text FROM domain_events_outbox WHERE event_type = 'io.civiclevy.registry.year_end_change'`)
}

func j10eReadIncomeObligationsString(t *testing.T, a *app, registration string) string {
	t.Helper()
	return readJSONString(t, a.filingStore,
		`SELECT COALESCE(string_agg(concat_ws(':', reference, period_start, period_end,
		            opens_on, state, cancel_reason, revision), ',' ORDER BY period_start), '')
		 FROM obligation WHERE registration_reference = $1 AND return_type = 'income_annual'`, registration)
}

func j10eProfileAmendment(t *testing.T, a *app, profile map[string]any) httpResult {
	t.Helper()
	created := journeyCall(t, a, "create year end amendment", http.MethodPost,
		"/api/v1/parties/drafts", testTokenApplicant1,
		journeyBody(t, "create year end amendment", map[string]any{
			"kind": "organisation", "purpose": "profile_amendment", "profile": profile,
		}))
	journeyStatus(t, "create year end amendment", created, http.StatusCreated)
	var draft draftResponse
	journeyDecode(t, "create year end amendment", created, &draft)
	submitted := journeyCall(t, a, "submit year end amendment", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", testTokenApplicant1,
		journeyBody(t, "submit year end amendment", map[string]any{
			"revision": 1, "step_up_proof": "step-up-proof-123",
			"evidence_references": []string{"COMPANY12345"},
		}))
	if submitted.Status != http.StatusOK {
		return submitted
	}
	approved := journeyCall(t, a, "approve year end amendment", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/approve", testTokenCheckerA,
		journeyBody(t, "approve year end amendment", map[string]any{"revision": 1}))
	journeyStatus(t, "approve year end amendment", approved, http.StatusOK)
	return approved
}

func j10eStartJourney(t *testing.T) (*app, map[string]any, typeRegistration, typeRegistration) {
	t.Helper()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj10e").url)
	a.clock.Set(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	profile := validOrganisationProfile()
	profile["primary_sector"] = "6201"
	profile["financial_year_end"] = "12-31"
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Profile: profile,
	})
	types := j10eActivateTypes(t, a, fx, "2026-01-01")
	a.dispatchPass(t)
	c := newFilingClock(t, a)
	c.toDay("2026-12-15")
	a.dispatchPass(t)
	return a, profile, types["income_tax"], types["vat"]
}

func j10eAmendedProfile(base map[string]any, yearEnd string) map[string]any {
	amended := make(map[string]any, len(base))
	for key, value := range base {
		amended[key] = value
	}
	amended["financial_year_end"] = yearEnd
	return amended
}

func j10eAssertInitialIncome(t *testing.T, a *app, registration string) []j10eIncomeObligation {
	t.Helper()
	beforeIncome := j10eReadIncomeObligations(t, a, registration)
	if len(beforeIncome) != 2 ||
		beforeIncome[0].start != "2026-01-01" || beforeIncome[0].end != "2027-01-01" ||
		beforeIncome[0].state != filing.ObligationScheduled ||
		beforeIncome[1].start != "2027-01-01" || beforeIncome[1].end != "2028-01-01" ||
		beforeIncome[1].state != filing.ObligationScheduled {
		t.Fatalf("initial income obligations = %+v, want scheduled calendar years 2026 and 2027", beforeIncome)
	}
	return beforeIncome
}

func j10eApproveYearEnd(t *testing.T, a *app, profile map[string]any) {
	t.Helper()
	approved := j10eProfileAmendment(t, a, profile)
	if approved.Status != http.StatusOK {
		t.Fatalf("approve year end amendment status = %d body=%s", approved.Status, approved.Body)
	}
}

func j10eAssertTransitional(t *testing.T, got, beforeIncome []j10eIncomeObligation) {
	t.Helper()
	if len(got) != 3 {
		t.Fatalf("income obligations after year end = %+v, want transitional, cancelled and normal", got)
	}
	transitional := got[0]
	if transitional.reference != beforeIncome[0].reference ||
		transitional.start != "2026-01-01" || transitional.end != "2027-04-01" ||
		transitional.opens != "2027-04-01" || transitional.state != filing.ObligationScheduled {
		t.Fatalf("transitional obligation = %+v, want 2026-01-01 to 2027-04-01", transitional)
	}
}

func j10eAssertCancelledAndNormal(t *testing.T, got, beforeIncome []j10eIncomeObligation) {
	t.Helper()
	cancelled, normal := got[1], got[2]
	if cancelled.reference != beforeIncome[1].reference ||
		cancelled.start != "2027-01-01" || cancelled.end != "2028-01-01" ||
		cancelled.state != filing.ObligationCancelled || cancelled.cancelReason != "year_end" {
		t.Fatalf("cancelled old obligation = %+v, want 2027 row cancelled for year_end", cancelled)
	}
	if normal.start != "2027-04-01" || normal.end != "2028-04-01" ||
		normal.state != filing.ObligationScheduled {
		t.Fatalf("normal year after transition = %+v, want 2027-04-01 to 2028-04-01", normal)
	}
}

func j10eAssertComparisons(t *testing.T, a *app, income, expectedEvent string) {
	t.Helper()
	if got := readJSONString(t, a.store,
		`SELECT COALESCE(data->>'registration_reference', '') || ':' || COALESCE(data->>'effective_date', '')
		 FROM domain_events_outbox WHERE event_type = 'io.civiclevy.registry.year_end_change'
		 ORDER BY id DESC LIMIT 1`); got != expectedEvent {
		t.Fatalf("registry year end event registration/effective = %q, want %s", got, expectedEvent)
	}
	if got := readJSONString(t, a.filingStore,
		`SELECT count(*)::text FROM derivation_comparison
		 WHERE instruction_kind IN ('year_end', 'stub') AND result = 'agree'`); got != "2" {
		t.Fatalf("agreeing year-end comparisons = %s, want 2 (year_end and stub)", got)
	}
	if got := readJSONString(t, a.filingStore,
		`SELECT COALESCE(string_agg(instruction_kind || ':' || result, ',' ORDER BY instruction_kind), '')
		 FROM derivation_comparison WHERE instruction_kind IN ('year_end', 'stub')`); got != "stub:agree,year_end:agree" {
		t.Fatalf("year-end comparisons = %q, want stub and year_end agree", got)
	}
	if got := readJSONString(t, a.filingStore,
		`SELECT count(*)::text FROM derivation_comparison
		 WHERE instruction_kind IN ('year_end', 'stub')
		   AND result = 'agree' AND instruction_periods = derived_periods`); got != "2" {
		t.Fatalf("year-end comparison periods matching derivation = %s, want 2", got)
	}
	j10AssertNoDifferComparisons(t, a)
	if got := readJSONString(t, a.filingStore,
		`SELECT fiscal_year_end || ':' || view_state FROM registration_view WHERE registration_reference = $1`,
		income); got != "03-31:"+filing.ViewReady {
		t.Fatalf("income view after year end = %q, want 03-31 ready", got)
	}
}

func j10eAssertOverCapRefused(t *testing.T, a *app, amended map[string]any, income, vat string) {
	t.Helper()
	beforeRefusal := j10eYearEndSnapshot(t, a, income, vat)
	tooLong := j10eAmendedProfile(amended, "10-31")
	refused := j10eProfileAmendment(t, a, tooLong)
	problem := journeyProblemResponse(t, "refuse year end over cap", refused, http.StatusUnprocessableEntity)
	if len(problem.Errors) != 1 || problem.Errors[0].Pointer != "/profile/financial_year_end" ||
		problem.Errors[0].Reason != "year_end_period_too_long" ||
		strings.TrimSpace(problem.Errors[0].Detail) == "" {
		t.Fatalf("year end over cap problem = %+v, want /profile/financial_year_end year_end_period_too_long", problem)
	}
	a.dispatchPass(t)
	if after := j10eYearEndSnapshot(t, a, income, vat); after != beforeRefusal {
		t.Fatalf("refused year end changed Filing:\nbefore=%s\nafter=%s", beforeRefusal, after)
	}
}

// TestFilingJ10eYearEndChangeThroughHTTP walks the production build through a
// year-end change from 31 December to 31 March. The obsolete unfiled year is
// cancelled, one fifteen-month transitional obligation replaces the old year
// start through the new year end, normal years follow, VAT is untouched, the
// stub comparison agrees, and the registry refuses a period above the cap
// without changing Filing.
func TestFilingJ10eYearEndChangeThroughHTTP(t *testing.T) {
	t.Parallel()
	a, profile, income, vat := j10eStartJourney(t)
	beforeIncome := j10eAssertInitialIncome(t, a, income.Reference)
	vatBefore := j10eVATObligations(t, a, vat.Reference)
	amended := j10eAmendedProfile(profile, "03-31")
	j10eApproveYearEnd(t, a, amended)
	a.dispatchPass(t)
	got := j10eReadIncomeObligations(t, a, income.Reference)
	j10eAssertTransitional(t, got, beforeIncome)
	j10eAssertCancelledAndNormal(t, got, beforeIncome)
	if after := j10eVATObligations(t, a, vat.Reference); after != vatBefore {
		t.Fatalf("VAT obligations changed by year end:\nbefore=%s\nafter=%s", vatBefore, after)
	}
	j10eAssertComparisons(t, a, income.Reference, income.Reference+":2026-12-15")
	j10eAssertOverCapRefused(t, a, amended, income.Reference, vat.Reference)
}

type j10bObligation struct {
	periodEnd, statutoryDue, effectiveDue string
	state                                 string
	finalPeriod                           bool
	originalEnd                           string
}

func j10bReadObligations(t *testing.T, a *app, registration string) map[string]j10bObligation {
	t.Helper()
	resp := journeyCall(t, a, "list J10b obligations", http.MethodGet,
		"/api/v1/registrations/"+registration+"/obligations", testTokenApplicant1, "")
	page := journeyDecodeResponse[filing.ObligationPage](t, "list J10b obligations", resp, http.StatusOK)
	out := make(map[string]j10bObligation, len(page.Obligations))
	for _, item := range page.Obligations {
		out[item.PeriodStart] = j10bObligation{
			periodEnd: item.PeriodEnd, statutoryDue: item.StatutoryDueDate,
			effectiveDue: item.EffectiveDueDate, state: item.State,
			finalPeriod: item.FinalPeriod,
			originalEnd: item.OriginalPeriodEnd,
		}
	}
	return out
}

func j10AssertNoDifferComparisons(t *testing.T, a *app) {
	t.Helper()
	if got := readJSONString(t, a.filingStore,
		`SELECT count(*)::text FROM derivation_comparison WHERE result = 'differ'`); got != "0" {
		t.Fatalf("comparison rows saying differ = %s, want 0", got)
	}
}

func j10bAssertComparisons(t *testing.T, a *app) {
	t.Helper()
	if got := readJSONString(t, a.filingStore,
		`SELECT count(*)::text FROM derivation_comparison
		 WHERE instruction_kind IN ('truncate', 'restore')
		   AND result = 'agree' AND instruction_periods = derived_periods`); got != "2" {
		t.Fatalf("truncate and restore comparisons matching derivation = %s, want 2", got)
	}
	j10AssertNoDifferComparisons(t, a)
}

func j10bEventCount(t *testing.T, a *app, eventType, cause string) int64 {
	t.Helper()
	var count int64
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM outbox WHERE event_type = $1 AND data->>'cause' = $2`,
		eventType, cause).Scan(&count); err != nil {
		t.Fatalf("count %s events cause %s: %v", eventType, cause, err)
	}
	return count
}

func j10bAssertTruncated(t *testing.T, before, clipped map[string]j10bObligation) int64 {
	t.Helper()
	january, ok := clipped["2027-01-01"]
	if !ok || january != before["2027-01-01"] {
		t.Fatalf("January after truncation = %+v, want unchanged %+v", january, before["2027-01-01"])
	}
	february := clipped["2027-02-01"]
	if february.periodEnd != "2027-02-11" || !february.finalPeriod ||
		february.originalEnd != "2027-03-01" || february.state == filing.ObligationCancelled {
		t.Fatalf("February after truncation = %+v, want clipped final period ending 11 February", february)
	}
	var cancelled int64
	for start := range before {
		if start <= "2027-02-01" {
			continue
		}
		period := clipped[start]
		if period.state != filing.ObligationCancelled {
			t.Fatalf("later period %s after truncation = %+v, want cancelled for cessation", start, period)
		}
		cancelled++
	}
	return cancelled
}

func j10bAssertRestored(t *testing.T, before, restored map[string]j10bObligation) {
	t.Helper()
	for start, want := range before {
		got := restored[start]
		if got != want || got.finalPeriod ||
			got.originalEnd != "" || got.state == filing.ObligationCancelled {
			t.Fatalf("restored period %s = %+v, want %+v", start, got, want)
		}
	}
}

// TestFilingJ10bDeregistrationAndReversalThroughHTTP opens an owner
// deregistration case over the production routes, lets the status fact clip
// February and cancel later VAT periods, then withdraws the case and proves
// the original periods, due dates and clock states return together with the
// restoration events.
func TestFilingJ10bDeregistrationAndReversalThroughHTTP(t *testing.T) {
	t.Parallel()
	a, registration, before, cancelled := j10bWithdrawClosure(t)
	a.dispatchPass(t)
	j10bAssertRestored(t, before, j10bReadObligations(t, a, registration))
	j10bAssertComparisons(t, a)

	restored := j10bEventCount(t, a, "io.civiclevy.filing.obligation_restored", "restoration")
	if restored != cancelled || restored == 0 {
		t.Fatalf("restored events = %d, want cancelled periods %d", restored, cancelled)
	}
	if got := j10bEventCount(t, a, "io.civiclevy.filing.obligation_due_date_changed", "restoration"); got != 1 {
		t.Fatalf("restoration due date events = %d, want 1", got)
	}
	a.finishDelivery(t)
}

func j10bWithdrawClosure(t *testing.T) (*app, string, map[string]j10bObligation, int64) {
	t.Helper()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj10b").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	verifyClosurePayout(t, a, fx.Application.TaxpayerRef)
	a.dispatchPass(t)
	c := newFilingClock(t, a)
	c.toDay("2027-02-10")
	before := j10bReadObligations(t, a, fx.VAT.Reference)
	if _, ok := before["2027-02-01"]; !ok {
		t.Fatalf("VAT obligations before deregistration = %+v, want February", before)
	}
	proposed := journeyCall(t, a, "propose J10b deregistration", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/closure-requests", testTokenApplicant1,
		journeyBody(t, "propose J10b deregistration", map[string]any{
			"ground": "closure", "event_date": "2027-02-10",
		}))
	journeyStatus(t, "propose J10b deregistration", proposed, http.StatusOK)
	proposal := journeyDecodeResponse[ownerClosureView](t, "propose J10b deregistration",
		proposed, http.StatusOK)
	a.dispatchPass(t)
	cancelled := j10bAssertTruncated(t, before, j10bReadObligations(t, a, fx.VAT.Reference))

	withdrawn := journeyCall(t, a, "withdraw J10b deregistration", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/closure-requests/"+proposal.Reference+"/withdraw",
		testTokenApplicant1, journeyBody(t, "withdraw J10b deregistration", map[string]any{
			"revision": 1, "reason": "continuing",
		}))
	journeyStatus(t, "withdraw J10b deregistration", withdrawn, http.StatusOK)
	return a, fx.VAT.Reference, before, cancelled
}

func TestFilingRestoreComparisonRecoversAfterWithdrawal(t *testing.T) {
	t.Parallel()
	a, registration, before, _ := j10bWithdrawClosure(t)
	ref := readJSONString(t, a.store, `SELECT reference FROM deregistration_filing_instruction
		WHERE instruction='restore' AND delivered_at IS NULL`)
	execAsOwner(t, a, `ALTER TABLE filing.derivation_comparison ADD CONSTRAINT reject_restore CHECK (instruction_kind <> 'restore')`)
	result, err := a.services.DispatchPass(t.Context())
	execAsOwner(t, a, `ALTER TABLE filing.derivation_comparison DROP CONSTRAINT reject_restore`)
	if err == nil || !strings.Contains(err.Error(), "reject_restore") || !strings.Contains(err.Error(), ref) ||
		result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("expected only comparison write for %s to fail, got %+v, %v", ref, result, err)
	}
	j10bAssertRestored(t, before, j10bReadObligations(t, a, registration))
	const pending = `SELECT count(*) FROM deregistration_filing_instruction WHERE reference=$1 AND delivered_at IS NULL`
	if readJSONCount(t, a.store, pending, ref) != 1 || readJSONCount(t, a.filingStore, `SELECT count(*) FROM derivation_comparison WHERE instruction_kind='restore'`) != 0 {
		t.Fatalf("restore %s must remain pending without a comparison", ref)
	}
	a.dispatchPass(t)
	j10bAssertComparisons(t, a)
	if readJSONCount(t, a.store, pending, ref) != 0 {
		t.Fatalf("restore %s still pending after recovery", ref)
	}
	// Replay the same reference as if the acknowledgement had been lost.
	execAsOwner(t, a, `UPDATE registry.deregistration_filing_instruction SET delivered_at=NULL WHERE reference=$1`, ref)
	a.dispatchPass(t)
	if readJSONCount(t, a.filingStore, `SELECT count(*) FROM derivation_comparison
		WHERE instruction_kind='restore' AND instruction_reference=$1 AND source_event=$1`, ref) != 1 {
		t.Fatalf("want one comparison with original restore reference %s", ref)
	}
}
