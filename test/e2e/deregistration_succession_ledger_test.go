package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// a1tApp starts the production build with the Accounting balance source
// selected and the dispatcher stopped so a test can deliver one pass at a time.
func a1tApp(t *testing.T, label string) *app {
	t.Helper()
	return startAppWithDelivery(t, newTestDatabase(t, label).url, nil, deliveryStepped,
		map[string]string{"CIVICLEVY_BALANCE_SOURCE": "accounting"})
}

func a1tProposeDeregistration(t *testing.T, a *app, tin, support string) (string, registration.DeregistrationClearance) {
	t.Helper()
	day := a.clock.Now().UTC().Format(time.DateOnly)
	body := journeyBody(t, "deregistration proposal", map[string]any{
		"revision": 1, "proposed_state": "deregistered", "reason": "cessation confirmed",
		"supporting_reference": support, "event_date": day,
		"verification": map[string]any{
			"source": "documentary_evidence", "evidence_items": []string{"closure_evidence"},
			"evidence_references": []string{support}, "event_date": day,
		},
	})
	proposed := journeyCall(t, a, "propose deregistration", http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/status-requests", testTokenMakerA, body)
	journeyStatus(t, "propose deregistration", proposed, http.StatusOK)
	var view struct{ Reference string }
	if err := json.Unmarshal(proposed.Body, &view); err != nil || view.Reference == "" {
		t.Fatalf("decode deregistration proposal = %q, %v", proposed.Body, err)
	}
	clearance, err := a.services.Registration.GetDeregistrationClearance(t.Context(), view.Reference)
	if err != nil {
		t.Fatalf("read deregistration clearance: %v", err)
	}
	return view.Reference, clearance
}

func a1tBalanceGate(t *testing.T, clearance registration.DeregistrationClearance) registration.DeregistrationGate {
	t.Helper()
	for _, gate := range clearance.Gates {
		if gate.Kind == registration.SuspensionCheckBalances {
			return gate
		}
	}
	t.Fatalf("clearance has no balance gate: %+v", clearance)
	return registration.DeregistrationGate{}
}

func a1tBalanceEntry(t *testing.T, gate registration.DeregistrationGate, taxType string) map[string]any {
	t.Helper()
	entries, ok := gate.Detail["balances"].([]any)
	if !ok {
		t.Fatalf("balance gate detail has no balances: %+v", gate.Detail)
	}
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("balance entry = %#v", raw)
		}
		if entry["tax_type"] == taxType {
			return entry
		}
	}
	t.Fatalf("balance gate detail names no %s: %+v", taxType, entries)
	return nil
}

type a1tAssessment struct {
	Registration, Taxpayer, TaxType, ReturnType, ReturnRef, Amount, DueDay string
}

// a1tPostFilingAssessment delivers a Filing liability handoff for one tax type
// through the real Accounting receiver and returns the entry business reference.
func a1tPostFilingAssessment(t *testing.T, a *app, in a1tAssessment) string {
	t.Helper()
	now := a.clock.Now().UTC()
	filed := now.Format(time.DateOnly)
	payload, err := filing.BuildLiabilityHandoffRequested(filing.HandoffRequestInput{
		HandoffReference:      "HO-" + in.ReturnRef,
		RegistrationReference: in.Registration,
		TaxpayerReference:     in.Taxpayer,
		TaxType:               in.TaxType,
		ReturnReference:       in.ReturnRef,
		ReturnType:            in.ReturnType,
		PeriodStart:           "2026-01-01",
		PeriodEnd:             "2026-11-01",
		Cause:                 filing.HandoffCauseFirstPosting,
		Entries: []filing.HandoffEntryInput{{
			Kind: filing.HandoffEntryPost, VersionNo: 1, Sequence: 1,
			Amount: in.Amount, Currency: a.pack.Currency,
		}},
		DueDate:          in.DueDay,
		StatutoryDueDate: in.DueDay,
		FiledAt:          now,
		FiledOn:          filed,
		FirstFiledOn:     filed,
	})
	if err != nil {
		t.Fatalf("build liability handoff: %v", err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode liability handoff: %v", err)
	}
	service, err := accounting.NewService(
		func(kind string) bool { return kind == "assessment" },
		accounting.AssessmentHandler(a.pack, a.clock))
	if err != nil {
		t.Fatalf("build Accounting service: %v", err)
	}
	receiver := accounting.HandoffReceiver{
		Store: a.accountingStore, Service: service,
		Intake: accounting.HandoffIntake{Pack: a.pack, Clock: a.clock},
	}
	event := delivery.Event{
		Source: filing.Source,
		Type:   filing.EventType(filing.ActionLiabilityHandoffRequested),
		Data:   raw,
	}
	if err := receiver.SendEvent(t.Context(), "accounting", event); err != nil {
		t.Fatalf("deliver Filing assessment: %v", err)
	}
	return payload.Entries[0].BusinessReference
}

func a1tJournalLines(t *testing.T, a *app, businessReference string) (string, string) {
	t.Helper()
	var journal, lines string
	err := a.accountingStore.QueryRow(t.Context(), `
		SELECT j.journal_reference,
		       string_agg(l.side || ':' || l.amount_minor, ',' ORDER BY l.line_no)
		FROM ledger_journal j
		JOIN ledger_entry e ON e.journal_id = j.id
		JOIN ledger_line l ON l.entry_id = e.id
		WHERE e.source = $1 AND e.kind = 'assessment' AND e.business_reference = $2
		GROUP BY j.journal_reference`, filing.Source, businessReference).Scan(&journal, &lines)
	if err != nil {
		t.Fatalf("read posted journal for %s: %v", businessReference, err)
	}
	return journal, lines
}

type a1tAccountBalance struct {
	RegistrationReference string `json:"registration_reference"`
	TaxType               string `json:"tax_type"`
	Debit                 string `json:"debit"`
	Kind                  string `json:"kind"`
	Amount                string `json:"amount"`
}

func a1tBalanceAnswer(t *testing.T, a *app, taxpayerRef, taxType string) a1tAccountBalance {
	t.Helper()
	resp := journeyCall(t, a, "account balance", http.MethodGet,
		"/api/v1/taxpayers/"+taxpayerRef+"/account-balance", "accounting-a", "")
	journeyStatus(t, "account balance", resp, http.StatusOK)
	var view struct {
		Accounts []a1tAccountBalance `json:"accounts"`
	}
	if err := json.Unmarshal(resp.Body, &view); err != nil {
		t.Fatalf("decode account balance: %v", err)
	}
	for _, account := range view.Accounts {
		if account.TaxType == taxType {
			return account
		}
	}
	t.Fatalf("account balance names no %s account: %+v", taxType, view.Accounts)
	return a1tAccountBalance{}
}

// TestA1tDeregistrationDebitOnOneOfTwoTaxTypes proves a deregistration with a
// debit in one of two tax type accounts does not pass and names that tax type.
func TestA1tDeregistrationDebitOnOneOfTwoTaxTypes(t *testing.T) {
	t.Parallel()
	a := a1tApp(t, "a1t_debit")
	individual := registerAndApproveTaxpayer(t, a, registrationSetup{Applicant: testTokenApplicant1})
	income := activateSuspensionJourneyType(t, a, individual, "income_tax", false)
	activateSuspensionJourneyType(t, a, individual, "paye", false)
	a.dispatchPass(t)
	tpRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, individual.TIN)

	a1tPostFilingAssessment(t, a, a1tAssessment{
		Registration: income.Reference, Taxpayer: tpRef, TaxType: "income_tax",
		ReturnType: "income_annual", ReturnRef: "RET-A1T-DEBIT", Amount: "123.45", DueDay: "2026-12-10",
	})
	_, clearance := a1tProposeDeregistration(t, a, individual.TIN, "CESS-A1T-DEBIT")
	gate := a1tBalanceGate(t, clearance)
	if gate.Outcome != registration.SuspensionCheckFailed ||
		gate.Reason != registration.DeregistrationReasonDebitAboveTolerance {
		t.Fatalf("balance gate = %+v, want failed debit_above_tolerance", gate)
	}
	debit := a1tBalanceEntry(t, gate, "income_tax")
	if debit["kind"] != registration.BalanceKindDebit || debit["amount"] != "123.45" ||
		debit["unpaid"] != true || debit["registration"] != income.Reference {
		t.Fatalf("income_tax balance entry = %+v", debit)
	}
	zero := a1tBalanceEntry(t, gate, "paye")
	if zero["kind"] != registration.BalanceKindNone || zero["amount"] != "0.00" {
		t.Fatalf("paye balance entry = %+v", zero)
	}
	if got := clearance.BlockingReasons; len(got) != 1 ||
		got[0] != registration.SuspensionCheckBalances+":"+registration.DeregistrationReasonDebitAboveTolerance {
		t.Fatalf("blocking reasons = %v", got)
	}
}

// TestA1tDeregistrationPassesExplicitZerosAndLatePosting proves that every
// account at zero passes on explicit zeros and that a late Filing assessment
// after deregistration is still posted and shown in the balance answer.
func TestA1tDeregistrationPassesExplicitZerosAndLatePosting(t *testing.T) {
	t.Parallel()
	a := a1tApp(t, "a1t_zero")
	individual := registerAndApproveTaxpayer(t, a, registrationSetup{Applicant: testTokenApplicant1})
	income := activateSuspensionJourneyType(t, a, individual, "income_tax", false)
	activateSuspensionJourneyType(t, a, individual, "paye", false)
	a.dispatchPass(t)

	caseRef, clearance := a1tProposeDeregistration(t, a, individual.TIN, "CESS-A1T-ZERO")
	gate := a1tBalanceGate(t, clearance)
	if gate.Outcome != registration.SuspensionCheckPassed ||
		gate.Reason != registration.DeregistrationReasonZeroBalance {
		t.Fatalf("zero balance gate = %+v, want passed explicit zeros", gate)
	}
	for _, taxType := range []string{"income_tax", "paye"} {
		entry := a1tBalanceEntry(t, gate, taxType)
		if entry["kind"] != registration.BalanceKindNone || entry["amount"] != "0.00" ||
			entry["source_revision"] != "0" {
			t.Fatalf("%s zero balance entry = %+v", taxType, entry)
		}
	}
	approved := journeyCall(t, a, "approve deregistration", http.MethodPost,
		"/api/v1/taxpayers/"+individual.TIN+"/status-requests/"+caseRef+"/approve",
		testTokenCheckerA, `{"revision":1,"reason":"clearance passed"}`)
	journeyStatus(t, "approve deregistration", approved, http.StatusOK)
	tpRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, individual.TIN)
	if got := readJSONString(t, a.store, `SELECT status FROM taxpayer WHERE reference = $1`, tpRef); got != "deregistered" {
		t.Fatalf("taxpayer status = %q, want deregistered", got)
	}

	businessRef := a1tPostFilingAssessment(t, a, a1tAssessment{
		Registration: income.Reference, Taxpayer: tpRef, TaxType: "income_tax",
		ReturnType: "income_annual", ReturnRef: "RET-A1T-LATE", Amount: "50.00", DueDay: "2026-12-10",
	})
	journal, lines := a1tJournalLines(t, a, businessRef)
	if journal == "" || lines != "debit:5000,credit:5000" {
		t.Fatalf("late assessment journal = %q lines = %q, want balanced 50.00", journal, lines)
	}
	balance := a1tBalanceAnswer(t, a, tpRef, "income_tax")
	if balance.Kind != registration.BalanceKindDebit || balance.Debit != "50.00" || balance.Amount != "50.00" {
		t.Fatalf("late assessment balance = %+v, want debit 50.00", balance)
	}
}

// TestA1tDeregistrationDoesNotPassOnMissingAccount proves a deregistration with
// an active tax type that Accounting does not know fails on balance_unavailable.
func TestA1tDeregistrationDoesNotPassOnMissingAccount(t *testing.T) {
	t.Parallel()
	a := a1tApp(t, "a1t_missing")
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{Applicant: testTokenApplicant1})
	activateSuspensionJourneyType(t, a, fx, "income_tax", false)
	activateSuspensionJourneyType(t, a, fx, "paye", false)
	a.dispatchPass(t)
	// A third active type whose activation was not delivered leaves Accounting
	// with no account; deregistration must not pass on that unknown.
	activateSuspensionJourneyType(t, a, fx, "customs_excise", false)

	_, clearance := a1tProposeDeregistration(t, a, fx.TIN, "CESS-A1T-MISSING")
	gate := a1tBalanceGate(t, clearance)
	if gate.Outcome != registration.SuspensionCheckFailed ||
		gate.Reason != registration.ErrBalanceUnavailable.Error() {
		t.Fatalf("missing account balance gate = %+v, want failed balance_unavailable", gate)
	}
	missing := a1tBalanceEntry(t, gate, "customs_excise")
	if missing["reason"] != registration.ErrBalanceUnavailable.Error() {
		t.Fatalf("missing account entry = %+v", missing)
	}
	if got := clearance.BlockingReasons; len(got) != 1 ||
		got[0] != registration.SuspensionCheckBalances+":"+registration.ErrBalanceUnavailable.Error() {
		t.Fatalf("blocking reasons = %v", got)
	}
}

// TestA1tSuccessionReadsPredecessorAtItsCutoff proves the succession reads the
// predecessor's balance at its own recording cutoff: a posting recorded after
// that cutoff is not counted.
func TestA1tSuccessionReadsPredecessorAtItsCutoff(t *testing.T) {
	t.Parallel()
	a := a1tApp(t, "a1t_succession")
	soleProfile := validIndividualProfile()
	soleProfile["subtype"] = "sole_proprietor"
	soleProfile["trading_names"] = []any{"Ada Consulting"}
	soleProfile["contact"] = map[string]any{"email": "ada.consulting@example.test", "phone": "+19876543"}
	soleProfile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "2 Other Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	sole := registerAndApproveTaxpayer(t, a, registrationSetup{Applicant: testTokenApplicant1, Profile: soleProfile})
	soleVAT := activateVAT(t, a, sole, testTokenApplicant1, testTokenCheckerA)
	company := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: testTokenApplicant2, Profile: validOrganisationProfile(),
	})
	a.dispatchPass(t)
	soleRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, sole.TIN)
	cutoff := a.clock.Now().UTC()

	body := journeyBody(t, "record succession", map[string]any{
		"kind": "incorporation", "going_concern": true, "successor_tin": company.TIN,
		"type_reference": soleVAT.Reference, "transaction_date": cutoff.Format(time.DateOnly),
		"value": "100.00", "supporting_reference": "SALE-A1T",
	})
	recorded := journeyCall(t, a, "record succession", http.MethodPost,
		"/api/v1/taxpayers/"+sole.TIN+"/successions", testTokenMakerA, body)
	journeyStatus(t, "record succession", recorded, http.StatusOK)
	if got := readJSONString(t, a.store, `SELECT count(*)::text FROM domain_events_outbox
		WHERE data->>'destination' = 'compliance' AND data->>'taxpayer_reference' = $1`, soleRef); got != "0" {
		t.Fatalf("succession alerts before the late posting = %s, want 0", got)
	}

	a.clock.Set(cutoff.Add(2 * time.Hour))
	businessRef := a1tPostFilingAssessment(t, a, a1tAssessment{
		Registration: soleVAT.Reference, Taxpayer: soleRef, TaxType: "vat",
		ReturnType: "vat_monthly", ReturnRef: "RET-A1T-SUCC", Amount: "40.00", DueDay: "2026-12-10",
	})
	journal, lines := a1tJournalLines(t, a, businessRef)
	if journal == "" || lines != "debit:4000,credit:4000" {
		t.Fatalf("late assessment journal = %q lines = %q, want balanced 40.00", journal, lines)
	}
	if got := readJSONString(t, a.store, `SELECT count(*)::text FROM domain_events_outbox
		WHERE data->>'destination' = 'compliance' AND data->>'taxpayer_reference' = $1`, soleRef); got != "0" {
		t.Fatalf("succession alerts after the late posting = %s, want 0", got)
	}
	var recordedAt time.Time
	if err := a.store.QueryRow(t.Context(),
		`SELECT recorded_at FROM business_succession WHERE predecessor = $1`, soleRef).Scan(&recordedAt); err != nil {
		t.Fatalf("read succession cutoff: %v", err)
	}
	if !recordedAt.Equal(cutoff) {
		t.Fatalf("succession cutoff = %v, want %v", recordedAt, cutoff)
	}
	query := accounting.BalanceQuery{Store: a.accountingStore, Pack: a.pack}
	key := accounting.AccountKey{Registration: soleVAT.Reference, TaxType: "vat", Currency: a.pack.Currency}
	atCutoff, err := query.Balance(t.Context(), key, recordedAt)
	if err != nil || atCutoff.Kind != registration.BalanceKindNone || atCutoff.Amount != "0.00" {
		t.Fatalf("balance at succession cutoff = %+v, %v; want none 0.00", atCutoff, err)
	}
	afterCutoff, err := query.Balance(t.Context(), key, a.clock.Now())
	if err != nil || afterCutoff.Kind != registration.BalanceKindDebit || afterCutoff.Amount != "40.00" {
		t.Fatalf("balance after the late posting = %+v, %v; want debit 40.00", afterCutoff, err)
	}
}
