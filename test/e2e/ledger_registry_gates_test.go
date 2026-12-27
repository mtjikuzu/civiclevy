package e2e

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	a1sKindDebit          = "debit"
	a1sKindCredit         = "credit"
	a1sKindNone           = "none"
	a1sPassed             = "passed"
	a1sBalancesGate       = "balances"
	a1sAmount             = "amount"
	a1sKindField          = "kind"
	a1sSourceRevision     = "source_revision"
	a1sPaymentNoticeDate  = "payment_notice_date"
	a1sAvailableCredit    = "available_credit"
	a1sReservedCredit     = "reserved_credit"
	a1sUnpaid             = "unpaid"
	a1sRoute              = "route"
	a1sCollectionRoute    = "collection"
	a1sRefundRoute        = "refund"
	a1sVAT                = "vat"
	a1sIncomeTax          = "income_tax"
	a1sPaye               = "paye"
	a1sCustomsExcise      = "customs_excise"
	a1sDebitAmount        = "1200.00"
	a1sCreditAmount       = "100.00"
	a1sZeroAmount         = "0.00"
	a1sGateReason         = "reason"
	a1sTaxTypeField       = "tax_type"
	a1sEntriesField       = "entries"
	a1sRevisionField      = "revision"
	a1sCheckerToken       = "checker-a2"
	a1sApprovePath        = "/approve"
	a1sTaxpayersPath      = "/api/v1/taxpayers/"
	a1sSuspensionCases    = "/api/v1/suspension-cases/"
	a1sBalancesIncomplete = "balance_incomplete"
	a1sBalanceUnavailable = "balance_unavailable"
	a1sCleared            = "cleared"
	a1sBlocked            = "blocked"
	a1sSuspended          = "suspended"
)

// a1sStartApp starts the production build with the registry answering its
// balance question from the real Accounting journal.
func a1sStartApp(t *testing.T, label string, at time.Time) *app {
	t.Helper()
	env := map[string]string{wiring.BalanceSourceEnv: string(wiring.BalanceSourceAccounting)}
	return startAppWithClock(t, newTestDatabase(t, label).url, nil, deliveryStepped, env, newMutableClock(at))
}

type a1sParty struct {
	t           *testing.T
	a           *app
	owner       string
	tin         string
	taxpayerRef string
	vat         *a1sRegistration
}

type a1sRegistration struct {
	party      *a1sParty
	taxType    string
	returnType string
	reference  string
}

func a1sNewParty(t *testing.T, a *app, fx approvedTaxpayer, owner string) *a1sParty {
	t.Helper()
	p := &a1sParty{
		t: t, a: a, owner: owner, tin: fx.TIN,
		taxpayerRef: readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN),
	}
	p.vat = &a1sRegistration{party: p, taxType: a1sVAT, returnType: "vat_monthly", reference: fx.VAT.Reference}
	return p
}

func a1sRegisterIndividual(t *testing.T, a *app) *a1sParty {
	t.Helper()
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	return a1sNewParty(t, a, fx, testTokenApplicant1)
}

func a1sRegisterOrganisation(t *testing.T, a *app) *a1sParty {
	t.Helper()
	profile := validOrganisationProfile()
	profile["contact"] = map[string]any{"email": "org@example.test", "phone": "+19876543"}
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "3 North Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{
		Kind: "organisation", Applicant: testTokenApplicant2, Profile: profile,
	})
	return a1sNewParty(t, a, fx, testTokenApplicant2)
}

func a1sActivateType(p *a1sParty, taxType, returnType string) *a1sRegistration {
	t := p.t
	t.Helper()
	selection := map[string]any{"type": taxType, "requested_start": p.a.clock.Now().UTC().Format(time.DateOnly)}
	if taxType == a1sVAT {
		selection["voluntary"] = true
	}
	base := a1sTaxpayersPath + p.tin + "/tax-types"
	requestStep, approveStep := "request "+taxType, "approve "+taxType
	requested := journeyCall(t, p.a, requestStep, http.MethodPost, base, p.owner,
		journeyBody(t, requestStep, map[string]any{"selections": []any{selection}}))
	journeyStatus(t, requestStep, requested, http.StatusOK)
	var batch typeRegistrationBatch
	journeyDecode(t, requestStep, requested, &batch)
	if len(batch.Registrations) != 1 || batch.Registrations[0].State != "pending" {
		t.Fatalf("%s = %+v, want one pending registration", requestStep, batch)
	}
	pending := batch.Registrations[0]
	approved := journeyCall(t, p.a, approveStep, http.MethodPost,
		base+"/"+pending.Reference+a1sApprovePath, testTokenCheckerA, mustApprove(1))
	journeyStatus(t, approveStep, approved, http.StatusOK)
	var reg typeRegistration
	journeyDecode(t, approveStep, approved, &reg)
	if reg.Reference != pending.Reference || reg.Type != taxType || reg.State != "active" {
		t.Fatalf("%s = %+v, want active", approveStep, reg)
	}
	return &a1sRegistration{party: p, taxType: taxType, returnType: returnType, reference: reg.Reference}
}

func (r *a1sRegistration) accountRef() string {
	t := r.party.t
	t.Helper()
	resp := journeyCall(t, r.party.a, "taxpayer accounts", http.MethodGet,
		"/api/v1/registrations/"+r.reference+"/taxpayer-accounts", r.party.owner, "")
	accounts := journeyDecodeResponse[[]struct {
		Reference string `json:"account_reference"`
	}](t, "taxpayer accounts", resp, http.StatusOK)
	if len(accounts) != 1 || accounts[0].Reference == "" {
		t.Fatalf("%s taxpayer accounts = %+v, want one account", r.taxType, accounts)
	}
	return accounts[0].Reference
}

type a1sAccountView struct {
	Revision   int
	Components []struct {
		Component string `json:"component"`
		Debit     string `json:"debit"`
		Credit    string `json:"credit"`
		Balance   string `json:"balance"`
	} `json:"components"`
}

func (r *a1sRegistration) accountView() a1sAccountView {
	t := r.party.t
	t.Helper()
	resp := journeyCall(t, r.party.a, r.taxType+" account read", http.MethodGet,
		"/api/v1/taxpayer-accounts/"+r.accountRef(), r.party.owner, "")
	return journeyDecodeResponse[a1sAccountView](t, r.taxType+" account read", resp, http.StatusOK)
}

func (r *a1sRegistration) debitAccount() (int, string) {
	t := r.party.t
	t.Helper()
	account := r.accountView()
	if len(account.Components) != 1 || account.Components[0].Component != "TAXLB" {
		t.Fatalf("%s account read = %+v, want one TAXLB component", r.taxType, account)
	}
	return account.Revision, account.Components[0].Balance
}

func a1sReturnRef(r *a1sRegistration, label string) string {
	return "A1S-" + label + "-" + r.party.tin + "-" + r.taxType
}

func (r *a1sRegistration) handoffFixture() acctest.Fixtures {
	f := acctest.New(r.party.t)
	f.Registration, f.Taxpayer = r.reference, r.party.taxpayerRef
	return f
}

func (r *a1sRegistration) firstPosting(label string, minor int64, dueDay string) acctest.Payload {
	t := r.party.t
	t.Helper()
	f := r.handoffFixture()
	payload := f.Handoff(a1sReturnRef(r, label), minor)
	payload[a1sTaxTypeField], payload["return_type"] = r.taxType, r.returnType
	if dueDay != "" {
		payload["due_date"], payload["statutory_due_date"] = dueDay, dueDay
	}
	return payload
}

// nilReplacement reverses the first posting and posts a nil version in the
// same handoff, replacing the liability with an explicit zero.
func (r *a1sRegistration) nilReplacement(label string, priorMinor int64) acctest.Payload {
	t := r.party.t
	t.Helper()
	f := r.handoffFixture()
	ret := a1sReturnRef(r, label)
	payload := f.Handoff(ret, 0)
	post := payload[a1sEntriesField].([]acctest.Payload)[0]
	post["business_reference"], post["version_no"] = ret+"/v2/post/1", 2
	reverse := f.Handoff(ret, priorMinor)[a1sEntriesField].([]acctest.Payload)[0]
	reverse["kind"] = "reverse"
	reverse["business_reference"] = ret + "/v1/reverse/1"
	reverse["reverses"] = ret + "/v1/post/1"
	payload["handoff_reference"], payload["cause"] = "HO-"+ret+"-2", "supersede"
	payload[a1sTaxTypeField], payload["return_type"] = r.taxType, r.returnType
	payload[a1sEntriesField] = []acctest.Payload{reverse, post}
	return payload
}

func a1sHandoffService(t *testing.T, a *app) *accounting.Service {
	t.Helper()
	hasRule := func(kind string) bool {
		return kind == "assessment" || kind == "assessment_reversal" || kind == "allocation"
	}
	handlers := append(accounting.AssessmentHandlers(a.pack, a.clock), accounting.AllocationHandler())
	svc, err := accounting.NewService(hasRule, handlers...)
	if err != nil {
		t.Fatalf("build accounting service: %v", err)
	}
	return svc
}

func a1sApplyHandoff(t *testing.T, a *app, payload acctest.Payload) {
	t.Helper()
	raw := []byte(journeyBody(t, "handoff", payload))
	intake := accounting.HandoffIntake{Pack: a.pack, Clock: a.clock}
	svc := a1sHandoffService(t, a)
	var result accounting.HandoffResult
	err := a.accountingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var applyErr error
		result, applyErr = intake.Apply(ctx, tx, raw, svc.PostAssessment)
		return applyErr
	})
	if err != nil {
		t.Fatalf("apply handoff: %v", err)
	}
	if result.Refusal != "" {
		t.Fatalf("handoff refused: %s", result.Refusal)
	}
}

func a1sReserveCredit(t *testing.T, a *app, accountRef string, minor int64) {
	t.Helper()
	err := a.accountingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO credit_reservation
			(credit_id, purpose, reference, amount_minor, reserved_at)
			SELECT c.id, 'refund', 'a1s-reserved', $2, $3
			FROM credit c JOIN taxpayer_account a ON a.id = c.account_id
			WHERE a.account_reference = $1 ORDER BY c.id LIMIT 1`,
			accountRef, minor, a.clock.Now())
		return err
	})
	if err != nil {
		t.Fatalf("reserve credit: %v", err)
	}
}

func a1sOwnerExec(t *testing.T, a *app, query string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), a.dbURL)
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("owner statement: %v", err)
	}
}

func a1sRemoveAccount(t *testing.T, a *app, registration string) {
	t.Helper()
	a1sOwnerExec(t, a, `DELETE FROM accounting.taxpayer_account WHERE registration_reference = $1`, registration)
}

func a1sMarkImportUnfinished(t *testing.T, a *app) {
	t.Helper()
	err := a.accountingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO handoff_acknowledgement
			(handoff_reference, source, request_digest, business_references, journal_reference, acknowledged_at)
			VALUES ('HO-A1S-IMPORT', 'urn:civiclevy:filing', repeat('a', 64), '["x"]'::jsonb, 'JRN-A1S', $1)`,
			a.clock.Now())
		return err
	})
	if err != nil {
		t.Fatalf("mark import unfinished: %v", err)
	}
}

func a1sOpenSuspensionCase(r *a1sRegistration) string {
	return a1sOpenSuspensionCaseOn(r, r.party.a.clock.Now().UTC().Format(time.DateOnly))
}

func a1sOpenSuspensionCaseOn(r *a1sRegistration, eventDay string) string {
	t := r.party.t
	t.Helper()
	step := "request suspension " + r.taxType
	base := a1sTaxpayersPath + r.party.tin + "/tax-types/" + r.reference + "/status-requests"
	requested := journeyCall(t, r.party.a, step, http.MethodPost, base, r.party.owner,
		journeyBody(t, step, map[string]any{
			a1sRevisionField: 1, "proposed_state": a1sSuspended,
			a1sGateReason: "clearance review", "event_date": eventDay,
		}))
	journeyStatus(t, step, requested, http.StatusOK)
	request := journeyDecodeResponse[journeyTypeStatusRequest](t, step, requested, http.StatusOK)
	if request.Reference == "" {
		t.Fatalf("%s request = %+v, want a reference", step, request)
	}
	openStep := "open clearance case " + r.taxType
	opened := journeyCall(t, r.party.a, openStep, http.MethodPost,
		base+"/"+request.Reference+a1sApprovePath, testTokenCheckerA,
		journeyBody(t, openStep, map[string]any{a1sRevisionField: 1, a1sGateReason: "clearance opened"}))
	journeyStatus(t, openStep, opened, http.StatusOK)
	reg := journeyDecodeResponse[journeyTaxType](t, openStep, opened, http.StatusOK)
	if reg.Suspension == nil || reg.Suspension.CaseReference == "" {
		t.Fatalf("approved suspension = %+v, want an opened clearance case", reg)
	}
	return reg.Suspension.CaseReference
}

func a1sRecordGate(t *testing.T, a *app, caseRef, kind string) journeySuspensionCheck {
	t.Helper()
	step := "record " + kind + " gate"
	rec := journeyCall(t, a, step, http.MethodPost,
		a1sSuspensionCases+caseRef+"/checks/"+kind, a1sCheckerToken,
		journeyBody(t, step, map[string]any{"outcome": a1sPassed}))
	caseRecord := journeyDecodeResponse[journeySuspensionCase](t, step, rec, http.StatusOK)
	for _, check := range caseRecord.Checks {
		if check.Kind == kind {
			return check
		}
	}
	t.Fatalf("%s: checks = %+v, want %s", step, caseRecord.Checks, kind)
	return journeySuspensionCheck{}
}

func a1sPassOtherGates(t *testing.T, a *app, caseRef string) {
	t.Helper()
	for _, kind := range []string{"open_cases", "unposted_returns"} {
		if got := a1sRecordGate(t, a, caseRef, kind); got.Outcome != a1sPassed {
			t.Fatalf("%s gate = %+v, want passed", kind, got)
		}
	}
}

func a1sSuspensionCheck(t *testing.T, a *app, caseRef string) journeySuspensionCaseCheck {
	t.Helper()
	rec := journeyCall(t, a, "read suspension case", http.MethodGet,
		a1sSuspensionCases+caseRef, a1sCheckerToken, "")
	return journeyDecodeResponse[journeySuspensionCaseCheck](t, "read suspension case", rec, http.StatusOK)
}

func a1sAssertGateDetail(t *testing.T, check journeySuspensionCheck, want map[string]any) {
	t.Helper()
	for field, expected := range want {
		if got := check.Detail[field]; got != expected {
			t.Fatalf("%s detail %s = %v, want %v (detail %v)", check.Kind, field, got, expected, check.Detail)
		}
	}
}

func a1sAssertCutoff(t *testing.T, check journeySuspensionCheck, at time.Time) {
	t.Helper()
	text, ok := check.Detail["cutoff"].(string)
	if !ok {
		t.Fatalf("gate cutoff = %v, want a timestamp string", check.Detail["cutoff"])
	}
	got, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || !got.Equal(at) {
		t.Fatalf("gate cutoff = %q (%v), want %s", text, err, at.Format(time.RFC3339Nano))
	}
}

func a1sAssertDebitEscalated(t *testing.T, a *app, caseRef string, check journeySuspensionCheck, at time.Time) {
	t.Helper()
	if check.Outcome != "escalated" {
		t.Fatalf("unpaid debit gate = %+v, want escalated", check)
	}
	a1sAssertGateDetail(t, check, map[string]any{
		a1sKindField: a1sKindDebit, a1sAmount: a1sDebitAmount, a1sKindDebit: a1sDebitAmount,
		a1sKindCredit: a1sZeroAmount, a1sAvailableCredit: a1sZeroAmount, a1sUnpaid: true, a1sSourceRevision: "1",
		a1sPaymentNoticeDate: "2026-12-15", a1sRoute: a1sCollectionRoute, "enforcement": true,
	})
	a1sAssertCutoff(t, check, at)
	view := a1sSuspensionCheck(t, a, caseRef)
	if view.State != a1sBlocked || view.SuspensionPermitted {
		t.Fatalf("case after unpaid debit = %+v, want blocked and not permitted", view)
	}
}

func a1sAssertZeroGatePasses(t *testing.T, a *app, caseRef string, check journeySuspensionCheck) {
	t.Helper()
	if check.Outcome != a1sPassed {
		t.Fatalf("nil replacement gate = %+v, want passed", check)
	}
	a1sAssertGateDetail(t, check, map[string]any{
		a1sKindField: a1sKindNone, a1sAmount: a1sZeroAmount, a1sKindDebit: a1sDebitAmount,
		a1sKindCredit: a1sDebitAmount, a1sAvailableCredit: a1sZeroAmount, a1sUnpaid: false,
		a1sPaymentNoticeDate: "", a1sSourceRevision: "2",
	})
	if view := a1sSuspensionCheck(t, a, caseRef); view.State != a1sCleared {
		t.Fatalf("case after explicit zero = %+v, want cleared", view)
	}
}

func a1sAssertReservedCreditGate(t *testing.T, a *app, caseRef string, check journeySuspensionCheck) {
	t.Helper()
	if check.Outcome != a1sPassed {
		t.Fatalf("reserved credit gate = %+v, want passed", check)
	}
	a1sAssertGateDetail(t, check, map[string]any{
		a1sKindField: a1sKindCredit, a1sAmount: a1sCreditAmount, a1sKindDebit: a1sZeroAmount,
		a1sKindCredit: a1sCreditAmount, a1sReservedCredit: "30.00", a1sAvailableCredit: "70.00",
		a1sSourceRevision: "1", a1sRoute: a1sRefundRoute, "destination": "accounting",
	})
	if view := a1sSuspensionCheck(t, a, caseRef); view.State != a1sCleared {
		t.Fatalf("case after reserved credit = %+v, want cleared", view)
	}
}

func a1sAssertGateFailure(t *testing.T, a *app, caseRef string, check journeySuspensionCheck, reason string) {
	t.Helper()
	if check.Outcome != "failed" || check.Detail[a1sGateReason] != reason {
		t.Fatalf("balances gate = %+v, want failed with %s", check, reason)
	}
	view := a1sSuspensionCheck(t, a, caseRef)
	if view.State != a1sBlocked || view.SuspensionPermitted {
		t.Fatalf("case after %s = %+v, want blocked and not permitted", reason, view)
	}
}

func TestA1sSuspensionClearanceReadsLedger(t *testing.T) {
	t.Parallel()
	at := testInstant
	a := a1sStartApp(t, "a1s-suspension", at)
	party := a1sRegisterIndividual(t, a)
	debit := party.vat
	credit := a1sActivateType(party, a1sIncomeTax, "income_annual")
	unavailable := a1sActivateType(party, a1sCustomsExcise, "customs_excise_period")
	incomplete := a1sActivateType(party, a1sPaye, "paye_annual")
	a.syncFiling(t)

	debitCase := a1sOpenSuspensionCase(debit)
	creditCase := a1sOpenSuspensionCase(credit)
	unavailableCase := a1sOpenSuspensionCase(unavailable)
	incompleteCase := a1sOpenSuspensionCase(incomplete)
	for _, caseRef := range []string{debitCase, creditCase, unavailableCase, incompleteCase} {
		a1sPassOtherGates(t, a, caseRef)
	}

	a1sApplyHandoff(t, a, debit.firstPosting(a1sKindDebit, 120000, ""))
	a1sApplyHandoff(t, a, credit.firstPosting(a1sKindCredit, -10000, ""))
	a1sReserveCredit(t, a, credit.accountRef(), 3000)
	a1sRemoveAccount(t, a, unavailable.reference)

	// The debit was recorded on 2026-12-15, so 31 days later its unpaid notice
	// date is past the pack's 30-day enforcement threshold.
	later := at.AddDate(0, 0, 31)
	a.clock.Set(later)
	a1sAssertDebitEscalated(t, a, debitCase, a1sRecordGate(t, a, debitCase, a1sBalancesGate), later)

	a1sApplyHandoff(t, a, debit.nilReplacement(a1sKindDebit, 120000))
	a1sAssertZeroGatePasses(t, a, debitCase, a1sRecordGate(t, a, debitCase, a1sBalancesGate))
	a1sAssertReservedCreditGate(t, a, creditCase, a1sRecordGate(t, a, creditCase, a1sBalancesGate))
	a1sAssertGateFailure(t, a, unavailableCase, a1sRecordGate(t, a, unavailableCase, a1sBalancesGate), a1sBalanceUnavailable)

	a1sMarkImportUnfinished(t, a)
	a1sAssertGateFailure(t, a, incompleteCase, a1sRecordGate(t, a, incompleteCase, a1sBalancesGate), a1sBalancesIncomplete)
}

type a1sTransferWarning struct {
	Source      string `json:"source"`
	TaxType     string `json:"tax_type"`
	Reference   string `json:"reference,omitempty"`
	BalanceKind string `json:"balance_kind,omitempty"`
	Amount      string `json:"amount,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

type a1sTransferCase struct {
	Reference string
	State     string
	Revision  int
	Warnings  []a1sTransferWarning `json:"warnings"`
}

func a1sOpenRelocation(t *testing.T, a *app, p *a1sParty) string {
	t.Helper()
	const step = "open relocation"
	rec := journeyCall(t, a, step, http.MethodPost,
		a1sTaxpayersPath+p.tin+"/transfers/relocation", p.owner,
		journeyBody(t, step, map[string]any{
			"address": map[string]any{
				"use": "physical", "first_line": "9 South Road", "locality": "Town",
				"region": "SOUTH", "postal_code": "54321", "country": "HOME",
			},
			a1sGateReason: "Moved south",
		}))
	opened := journeyDecodeResponse[a1sTransferCase](t, step, rec, http.StatusOK)
	if opened.Reference == "" || opened.State != "pending" || opened.Revision != 1 {
		t.Fatalf("opened transfer = %+v", opened)
	}
	return opened.Reference
}

func a1sApproveTransfer(t *testing.T, a *app, reference string) a1sTransferCase {
	t.Helper()
	const step = "approve transfer"
	rec := journeyCall(t, a, step, http.MethodPost,
		"/api/v1/transfers/"+reference+a1sApprovePath, "supervisor-a",
		journeyBody(t, step, map[string]any{a1sRevisionField: 1}))
	handed := journeyDecodeResponse[a1sTransferCase](t, step, rec, http.StatusOK)
	if handed.Reference != reference || handed.State != "transferred" || handed.Revision != 2 {
		t.Fatalf("approved transfer = %+v", handed)
	}
	return handed
}

func a1sBalanceWarning(warnings []a1sTransferWarning, taxType string) (a1sTransferWarning, bool) {
	for _, warning := range warnings {
		if warning.Source == "balance" && warning.TaxType == taxType {
			return warning, true
		}
	}
	return a1sTransferWarning{}, false
}

func a1sAssertDebitTransfer(t *testing.T, a *app, party *a1sParty, debit *a1sRegistration) {
	t.Helper()
	debitRevision, debitBalance := debit.debitAccount()
	balanceRead := journeyCall(t, a, "balance answer", http.MethodGet,
		a1sTaxpayersPath+party.taxpayerRef+"/account-balance", "accounting-a", "")
	balance := journeyDecodeResponse[accounting.ConsolidatedBalance](t, "balance answer", balanceRead, http.StatusOK)
	answer, ok := a1sFindBalanceAnswer(balance, debit)
	if !ok || answer.Revision != debitRevision || answer.Amount != debitBalance || answer.Kind != a1sKindDebit {
		t.Fatalf("balance answer = %+v, want revision %d debit %s", balance, debitRevision, debitBalance)
	}
}

func a1sFindBalanceAnswer(balance accounting.ConsolidatedBalance,
	debit *a1sRegistration,
) (accounting.BalanceSnapshot, bool) {
	for _, account := range balance.Accounts {
		if account.Registration == debit.reference && account.TaxType == a1sVAT {
			return account, true
		}
	}
	return accounting.BalanceSnapshot{}, false
}

func a1sAssertTransferWarnings(t *testing.T, handed a1sTransferCase, debitBalance string) {
	t.Helper()
	warnings := handed.Warnings
	vatWarning, ok := a1sBalanceWarning(warnings, a1sVAT)
	if !ok || vatWarning.Unavailable || vatWarning.BalanceKind != a1sKindDebit || vatWarning.Amount != debitBalance {
		t.Fatalf("debit handover warnings = %+v, want debit %s", warnings, debitBalance)
	}
	creditWarning, ok := a1sBalanceWarning(warnings, a1sIncomeTax)
	if !ok || creditWarning.Unavailable || creditWarning.BalanceKind != a1sKindCredit || creditWarning.Amount != a1sCreditAmount {
		t.Fatalf("reserved credit handover warnings = %+v, want credit %s", warnings, a1sCreditAmount)
	}
	if warning, ok := a1sBalanceWarning(warnings, a1sPaye); ok {
		t.Fatalf("explicit zero handover warnings = %+v, want no paye balance warning", warning)
	}
	unavailable, ok := a1sBalanceWarning(warnings, a1sCustomsExcise)
	if !ok || !unavailable.Unavailable || unavailable.Amount != "" {
		t.Fatalf("unavailable account handover warnings = %+v, want unavailable customs_excise", warnings)
	}
}

func TestA1sOfficeTransferReadsLedger(t *testing.T) {
	t.Parallel()
	a := a1sStartApp(t, "a1s-transfer", testInstant)
	party := a1sRegisterIndividual(t, a)
	debit := party.vat
	credit := a1sActivateType(party, a1sIncomeTax, "income_annual")
	zero := a1sActivateType(party, a1sPaye, "paye_annual")
	unavailable := a1sActivateType(party, a1sCustomsExcise, "customs_excise_period")
	a.syncFiling(t)

	a1sApplyHandoff(t, a, debit.firstPosting(a1sKindDebit, 120000, ""))
	a1sAssertDebitTransfer(t, a, party, debit)
	_, debitBalance := debit.debitAccount()
	if zeroView := zero.accountView(); zeroView.Revision != 0 || len(zeroView.Components) != 0 {
		t.Fatalf("explicit zero account read = %+v, want revision 0 and no components", zeroView)
	}

	a1sApplyHandoff(t, a, credit.firstPosting(a1sKindCredit, -10000, ""))
	a1sReserveCredit(t, a, credit.accountRef(), 3000)
	a1sRemoveAccount(t, a, unavailable.reference)
	handed := a1sApproveTransfer(t, a, a1sOpenRelocation(t, a, party))
	a1sAssertTransferWarnings(t, handed, debitBalance)
}

func TestA1sOfficeTransferIncompleteLedger(t *testing.T) {
	t.Parallel()
	a := a1sStartApp(t, "a1s-transfer-incomplete", testInstant)
	party := a1sRegisterIndividual(t, a)
	a.syncFiling(t)
	a1sMarkImportUnfinished(t, a)

	handed := a1sApproveTransfer(t, a, a1sOpenRelocation(t, a, party))
	warning, ok := a1sBalanceWarning(handed.Warnings, a1sVAT)
	if !ok || !warning.Unavailable || warning.Amount != "" {
		t.Fatalf("incomplete ledger handover warnings = %+v, want unavailable balance warning", handed.Warnings)
	}
}

func a1sAssertBeforeMidnight(t *testing.T, a *app, caseRef string, at time.Time) {
	t.Helper()
	beforeCheck := a1sRecordGate(t, a, caseRef, a1sBalancesGate)
	if beforeCheck.Outcome != a1sPassed {
		t.Fatalf("23:59 balances gate = %+v, want passed", beforeCheck)
	}
	a1sAssertGateDetail(t, beforeCheck, map[string]any{
		a1sKindField: a1sKindDebit, a1sAmount: a1sDebitAmount, a1sUnpaid: false,
		a1sPaymentNoticeDate: "", a1sSourceRevision: "1", a1sRoute: a1sCollectionRoute,
	})
	a1sAssertCutoff(t, beforeCheck, at)
}

func a1sAssertAfterMidnight(t *testing.T, a *app, caseRef string, at time.Time, dueDay string) {
	t.Helper()
	const step = "approve suspension after midnight"
	rec := journeyCall(t, a, step, http.MethodPost,
		a1sSuspensionCases+caseRef+a1sApprovePath, a1sCheckerToken,
		journeyBody(t, step, map[string]any{a1sGateReason: "gates passed"}))
	executed := journeyDecodeResponse[journeySuspensionCase](t, step, rec, http.StatusOK)
	afterCheck := a1sFindSuspensionCheck(t, executed.Checks, a1sBalancesGate)
	if afterCheck.Outcome != a1sPassed {
		t.Fatalf("00:01 balances gate = %+v, want passed", afterCheck)
	}
	a1sAssertCutoff(t, afterCheck, at)
	a1sAssertGateDetail(t, afterCheck, map[string]any{
		a1sKindField: a1sKindDebit, a1sAmount: a1sDebitAmount, a1sUnpaid: true,
		a1sPaymentNoticeDate: dueDay, a1sSourceRevision: "1", a1sRoute: a1sCollectionRoute,
	})
}

func a1sFindSuspensionCheck(t *testing.T, checks []journeySuspensionCheck, kind string) journeySuspensionCheck {
	t.Helper()
	for _, check := range checks {
		if check.Kind == kind {
			return check
		}
	}
	t.Fatalf("checks = %+v, want %s", checks, kind)
	return journeySuspensionCheck{}
}

func TestA1sBalanceFreshnessAcrossUTCMidnight(t *testing.T) {
	t.Parallel()
	day := time.Date(2027, 1, 20, 23, 59, 0, 0, time.UTC)
	a := a1sStartApp(t, "a1s-midnight", day)
	suspension := a1sRegisterIndividual(t, a).vat
	transferParty := a1sRegisterOrganisation(t, a)
	transfer := transferParty.vat
	a.syncFiling(t)

	dueDay := day.Format(time.DateOnly)
	a1sApplyHandoff(t, a, suspension.firstPosting("boundary", 120000, dueDay))
	a1sApplyHandoff(t, a, transfer.firstPosting("boundary", 120000, dueDay))

	before := a1sOpenSuspensionCaseOn(suspension, day.Add(24*time.Hour).Format(time.DateOnly))
	a1sPassOtherGates(t, a, before)
	a1sAssertBeforeMidnight(t, a, before, day)
	transferCase := a1sOpenRelocation(t, a, transferParty)

	after := day.Add(2 * time.Minute) // 00:01 UTC next day
	a.clock.Set(after)
	a1sAssertAfterMidnight(t, a, before, after, dueDay)
	afterTransfer := a1sApproveTransfer(t, a, transferCase)
	warning, ok := a1sBalanceWarning(afterTransfer.Warnings, a1sVAT)
	if !ok || warning.Unavailable || warning.BalanceKind != a1sKindDebit || warning.Amount != a1sDebitAmount {
		t.Fatalf("00:01 transfer warnings = %+v, want fresh debit", afterTransfer.Warnings)
	}
}
