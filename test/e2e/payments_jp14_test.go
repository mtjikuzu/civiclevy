package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp14Label           = "paymentsjp14"
	jp14ReturnsPath     = "/api/v1/returns/"
	jp14PathClaim       = "claim"
	jp14DecisionApprove = "approve"
	jp14StateActive     = "active"
	jp14Morning         = "09:00:00"
	jp14StepStartAmend  = "start amendment"
	jp14StepCancel      = "propose cancellation"
	jp14StepOpenInfo    = "open information request"
	jp14StepAnswerInfo  = "answer information request"
	jp14DayJan          = "2027-01-05"
	jp14DayAccept       = "2027-03-01"
	jp14DayRequest      = "2027-03-05"
	jp14DayResponse     = "2027-03-15"
	jp14DayRead         = "2027-03-20"
	jp14DayDue          = "2027-03-31"
	jp14PausedDue       = "2027-04-10"
	jp14Zero            = "0.00"
	jp14Amount100       = "100.00"
	jp14Amount150       = "150.00"
	jp14Amount250       = "250.00"
	jp14Amount600       = "600.00"
	jp14Evidence        = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	jp14NoEvidence      = "{}"
	jp14Description     = "Supply the bank statement for the assessed period."
	jp14ReturnHeld100   = `{"box_01_std_sales":"1000.00","box_02_output_vat":"100.00","box_03_input_vat":"0.00","box_04_import_vat":"200.00","box_05_net_tax_due":"-100.00"}`
	jp14ReturnCredit    = `{"box_01_std_sales":"100000.00","box_02_output_vat":"10000.00","box_03_input_vat":"0.00","box_04_import_vat":"70000.00","box_05_net_tax_due":"-60000.00"}`
	jp14ReturnDebitB    = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00","box_03_input_vat":"12000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"12000.00"}`
	jp14EventDecided    = paymentsmodule.RefundClaimDecidedAction
	jp14EventCancelled  = "refund_cancelled"
	jp14InstructionKey  = "refund_reservation_requested"
	jp14HoldReleaseKey  = "refund_hold_released"
	jp14ReasonPending   = "The claim is waiting for credit verification."
	jp14ReasonInfo      = "information_request"
	jp14ReasonHold      = "filing_hold"
	jp14StateReserved   = "reserved"
	jp14StateVerify     = "verifying"
	jp14StateRejected   = "rejected"
	jp14StateDeclined   = "declined"
	jp14StateOpen       = "open"
	jp14StateAwait      = "awaiting_credit"
	jp14StateReleased   = "released"
	jp14ReasonOutcome   = "information_requested"
	jp14ReasonEvidence  = "evidence_required"
	jp14ReasonHoldAct   = "refund_hold_active"
	jp14ReasonOutstand  = "information_outstanding"
	jp14ReasonMaker     = "maker_is_approver"
	jp14ReasonCredit    = "credit_not_posted"
	jp14PointerState    = "/state"
	jp14PointerCredit   = "/credit_reference"
	jp14PointerEvid     = "/evidence_sha256"
	jp14FilingDelivery  = "filing.event_delivery"
)

type jp14Verification struct {
	Reference       string     `json:"reference"`
	CreditReference string     `json:"credit_reference,omitempty"`
	ReturnReference string     `json:"return_reference,omitempty"`
	Version         int        `json:"version,omitempty"`
	ClaimReference  string     `json:"claim_reference,omitempty"`
	State           string     `json:"state"`
	Revision        int        `json:"revision"`
	Decision        string     `json:"decision,omitempty"`
	Maker           string     `json:"maker,omitempty"`
	ApprovedBy      string     `json:"approved_by,omitempty"`
	OpenedAt        time.Time  `json:"opened_at"`
	PausedAt        *time.Time `json:"paused_at,omitempty"`
	ResumedAt       *time.Time `json:"resumed_at,omitempty"`
	ReleasedAt      *time.Time `json:"released_at,omitempty"`
}

type jp14Taxpayer struct {
	owner     string
	party     *a1sParty
	fx        approvedTaxpayer
	account   string
	incomeAc  string
	income    *a1sRegistration
	payout    string
	returnRef string
}

type jp14Journey struct {
	t               *testing.T
	a               *app
	eidDir          string
	t1              *jp14Taxpayer
	t2              *jp14Taxpayer
	t3              *jp14Taxpayer
	t6              *jp14Taxpayer
	t1Claim         string
	t2Claim         string
	t3Claim         string
	t6Claim         string
	t3RestoredClaim string
	t2Flag          string
	t2Cred          string
	t6Free          string
	t6Held          string
	t3RestoredCred  string
	t9Verif         string
	t9Return        string
}

func jp14PackAdjust(pack *countrypack.Pack) {
	// A lower verification threshold holds a 100.00 credit. No risk rules
	// keep green scoring green, and an unanswered enrichment check keeps a
	// reserved claim waiting so the clock and hold steps can act on it.
	pack.Filing.Refunds.VerifyAbove = "50.00"
	pack.Payments.Risk.Rules = map[string]countrypack.PaymentsRiskRule{}
	pack.Payments.Refunds.Enrichment = countrypack.EnrichmentPolicy{
		TaxTypes: []string{countrypack.TaxTypeVAT}, AnswerHours: 24,
		OnTimeout: countrypack.EnrichmentTimeoutHold,
	}
}

func TestJP14StartPauseAndResumeRefundClock(t *testing.T) {
	t.Parallel()
	j := jp14Start(t)
	j.assertClockStart(t)
	j.openInformationRequest(t)
	j.answerInformationRequest(t)
	j.assertElapsedClock(t)
	j.claimHeldAndFreeCredit(t)
	j.releaseVerificationHold(t)
	j.declineThirdVerification(t)
	j.claimRestoredReturnHold(t)
	j.flagBeforeCreditPosting(t)
	j.replayRefundClockJob(t)
}

func jp14Start(t *testing.T) *jp14Journey {
	t.Helper()
	eidDir := t.TempDir()
	a := startSimulatedPaymentsWithEnv(t, jp14Label, jp14PackAdjust,
		map[string]string{"CIVICLEVY_EID_DIR": eidDir})
	j := &jp14Journey{t: t, a: a, eidDir: eidDir}
	j.t1 = j.register(t, 1, true)
	drainPaymentsDelivery(t, a)
	j.t2 = j.register(t, 2, false)
	drainPaymentsDelivery(t, a)
	j.t3 = j.register(t, 3, false)
	drainPaymentsDelivery(t, a)
	j.t6 = j.register(t, 6, false)
	drainPaymentsDelivery(t, a)
	for _, tp := range j.taxpayers() {
		tp.account = tp.party.vat.accountRef()
	}
	j.t1.incomeAc = j.t1.income.accountRef()
	j.setupAccounts(t)
	j.setupReturns(t)
	return j
}

func (j *jp14Journey) taxpayers() []*jp14Taxpayer {
	return []*jp14Taxpayer{j.t1, j.t2, j.t3, j.t6}
}

func (j *jp14Journey) register(t *testing.T, index int, organisation bool) *jp14Taxpayer {
	t.Helper()
	if organisation {
		fx := registerTaxpayerWithVAT(t, j.a, registrationSetup{
			Kind: "organisation", Applicant: cast.Taxpayer.Token, Checker: testTokenCheckerA,
			Profile: validOrganisationProfile(),
		})
		party := a1sNewParty(t, j.a, fx, cast.Taxpayer.Token)
		income := a1sActivateType(party, a1sIncomeTax, "income_annual")
		return &jp14Taxpayer{owner: cast.Taxpayer.Token, party: party, fx: fx,
			returnRef: party.vat.reference, income: income}
	}
	document := fmt.Sprintf("%09d", 140000000+index)
	names := []string{"Ada", "Bea", "Cai", "Dee", "Eve", "Fay", "Gus", "Hal", "Ivo"}
	claims := eidClaims(document, names[index%len(names)], "Example", "1990-01-01")
	claims["principal"] = "principal-" + testTokenApplicant2
	handle := fmt.Sprintf("jp14-person-%d", index)
	writeEIDAssertion(t, j.eidDir, handle, claims)
	streets := []string{"3 North Road", "1 Subsidiary Road", "1 Group Road", "1 Default Date Road"}
	profile := eidIndividualProfile(claims, map[string]any{
		"contact": map[string]any{
			"email": fmt.Sprintf("jp14.%d@example.test", index),
			"phone": "+12345679",
		},
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": streets[index%len(streets)], "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
		"bank_reference": fmt.Sprintf("BANKU%07d", index),
	})
	fx := filingRegisterEIDTaxpayer(t, j.a, testTokenApplicant2, handle, profile)
	fx.VAT = activateVAT(t, j.a, fx, testTokenApplicant2, testTokenCheckerA)
	party := a1sNewParty(t, j.a, fx, testTokenApplicant2)
	return &jp14Taxpayer{owner: testTokenApplicant2, party: party, fx: fx, returnRef: party.vat.reference}
}

func (j *jp14Journey) setupAccounts(t *testing.T) {
	t.Helper()
	for index, tp := range j.taxpayers() {
		identifier := fmt.Sprintf("PAYOUT14%04d", index+1)
		recordClosurePayoutBy(t, j.a, tp.party.taxpayerRef, identifier, "verified", tp.owner)
		tp.payout = j.lookupPayout(t, tp)
	}
	if j.t1.incomeAc == "" || j.t1.incomeAc == j.t1.account {
		t.Fatalf("T1 accounts = VAT %q income %q, want distinct accounts", j.t1.account, j.t1.incomeAc)
	}
}

func (j *jp14Journey) lookupPayout(t *testing.T, tp *jp14Taxpayer) string {
	t.Helper()
	path := strings.Replace(paymentsmodule.TaxpayerPayoutAccountsPath, "{taxpayer_reference}", tp.party.taxpayerRef, 1)
	accounts := journeyDecodeResponse[[]paymentsmodule.PayoutAccount](t, "list payout accounts",
		journeyCall(t, j.a, "list payout accounts", http.MethodGet, path, tp.owner, ""), http.StatusOK)
	for _, account := range accounts {
		if account.State == paymentsmodule.PayoutAccountStateVerified {
			return account.Reference
		}
	}
	t.Fatalf("taxpayer %s has no verified payout account", tp.party.taxpayerRef)
	return ""
}

func (j *jp14Journey) setupReturns(t *testing.T) {
	t.Helper()
	clock := newFilingClock(t, j.a)
	clock.atLocal(jp14DayJan, jp14Morning)
	clock.runDailyWork()
	j.t2.returnRef = j.fileReturn(t, j.t2, jp14ReturnCredit, "jp14-t2-credit")
	j.t3.returnRef = j.fileReturn(t, j.t3, jp14ReturnCredit, "jp14-t3-credit")
	j.fileReturn(t, j.t6, jp14ReturnHeld100, "jp14-t6-held")
	drainPaymentsDelivery(t, j.a)
	j.resolveHolds(t)
	sendSimulatedCredit(t, j.a, "T1", "PAY-JP14-T1", j.t1.returnRef, jp14Amount600, "2026-12-15")
	sendSimulatedCredit(t, j.a, "T6", "PAY-JP14-T6", j.t6.returnRef, jp14Amount250, jp14DayJan)
	drainPaymentsDelivery(t, j.a)
	j.t2Flag = j.flagEventID(t, j.t2.returnRef)
	j.t2Cred = j.returnCredit(t, j.t2.returnRef).CreditReference
	credit := j.reservable(t, j.t6.account)
	if credit.Free != jp14Amount250 || credit.Held != jp14Amount100 || len(credit.Credits) != 2 {
		t.Fatalf("T6 reservable credit = %+v, want 250.00 free and 100.00 held", credit)
	}
	j.t6Free, j.t6Held = jp14Lots(t, credit)
}

func (j *jp14Journey) resolveHolds(t *testing.T) {
	t.Helper()
	if err := j.a.services.PaymentsJobs.RunHourly(t.Context(),
		paymentsmodule.JobRefundHoldResolution, j.a.clock.Now()); err != nil {
		t.Fatalf("run refund_hold_resolution: %v", err)
	}
}

func (j *jp14Journey) fileReturn(t *testing.T, tp *jp14Taxpayer, fields, key string) string {
	t.Helper()
	return submitVAT(t, tp.party, fields, key)
}

func submitVAT(t *testing.T, p *a1sParty, fields, key string) string {
	t.Helper()
	a, owner := p.a, p.owner
	obligation := filingOpenObligation(t, a, owner, p.vat.reference)
	opened := filingOpenReturn(t, a, owner, obligation.Reference)
	saveVATDraft(t, a, owner, opened.Reference, fields)
	submitted := a.filingSubmitCall(t, "submit return "+key, http.MethodPost,
		jp14ReturnsPath+opened.Reference+"/submission", owner, `{"acknowledged_warnings":[]}`, key)
	journeyStatus(t, "submit return "+key, submitted, http.StatusCreated)
	return opened.Reference
}

func saveVATDraft(t *testing.T, a *app, owner, returnRef, fields string) {
	t.Helper()
	resp := journeyCall(t, a, "save return draft", http.MethodPut,
		jp14ReturnsPath+returnRef+"/draft", owner,
		`{"revision":1,"fields":`+fields+`}`)
	journeyStatus(t, "save return draft", resp, http.StatusOK)
}

func (j *jp14Journey) amendReturn(t *testing.T, tp *jp14Taxpayer, fields, key string) {
	t.Helper()
	owner := tp.owner
	started := journeyCall(t, j.a, jp14StepStartAmend, http.MethodPost,
		jp14ReturnsPath+tp.returnRef+"/amendments", owner,
		journeyBody(t, jp14StepStartAmend, map[string]any{"reason": "JP14 amendment"}))
	journeyStatus(t, jp14StepStartAmend, started, http.StatusCreated)
	saveVATDraft(t, j.a, owner, tp.returnRef, fields)
	resp := j.a.filingSubmitCall(t, "submit amendment "+key, http.MethodPost,
		jp14ReturnsPath+tp.returnRef+"/submission", owner,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, key)
	journeyStatus(t, "submit amendment "+key, resp, http.StatusCreated)
}

func (j *jp14Journey) cancelStandingReturn(t *testing.T, returnRef string) {
	t.Helper()
	proposed := journeyCall(t, j.a, jp14StepCancel, http.MethodPost,
		jp14ReturnsPath+returnRef+"/cancellation-requests", testTokenMakerA,
		journeyBody(t, jp14StepCancel, map[string]any{"reason": "JP14 cancel"}))
	request := journeyDecodeResponse[filing.RequestView](t, jp14StepCancel,
		proposed, http.StatusCreated)
	decided := journeyCall(t, j.a, "approve cancellation", http.MethodPost,
		"/api/v1/filing-requests/"+request.Reference+"/decision", testTokenCheckerA,
		`{"decision":"approve","revision":1}`)
	view := journeyDecodeResponse[filing.RequestView](t, "approve cancellation",
		decided, http.StatusOK)
	if view.State != filing.RequestStateApproved {
		t.Fatalf("cancellation state = %q, want approved", view.State)
	}
}

func sendSimulatedCredit(t *testing.T, a *app, label, reference, registration, amount, day string) {
	t.Helper()
	sendPaymentsMessage(t, a, "credit-"+label, paymentMessage("payment_cleared", map[string]any{
		"payment_reference": reference, "amount": amount, "currency": a.pack.Currency,
		"value_date": day, "channel": "bank_transfer", "bank_account": "collections",
		"target": map[string]any{"registration_reference": registration, "tax_type": "vat"},
	}))
}

func (j *jp14Journey) flagEventID(t *testing.T, returnRef string) string {
	t.Helper()
	return readJSONString(t, j.a.filingStore,
		`SELECT event_id FROM filing.outbox WHERE event_type=$1 AND data->>'return'=$2 ORDER BY id LIMIT 1`,
		filing.EventType(filing.ActionRefundClaimFlagged), returnRef)
}

func (j *jp14Journey) reservable(t *testing.T, account string) accounting.ReservableCredit {
	t.Helper()
	credit, err := (accounting.ReservableCreditQuery{Store: j.a.accountingStore, Pack: j.a.pack}).
		ReservableCredit(t.Context(), account)
	if err != nil {
		t.Fatalf("read reservable credit %s: %v", account, err)
	}
	return credit
}

func (j *jp14Journey) returnCredit(t *testing.T, returnRef string) accounting.ReturnCredit {
	t.Helper()
	credit, err := (accounting.ReturnCreditQuery{Store: j.a.accountingStore, Pack: j.a.pack}).
		ReturnCredit(t.Context(), returnRef, 1)
	if err != nil {
		t.Fatalf("read return credit %s: %v", returnRef, err)
	}
	return credit
}

func jp14Lots(t *testing.T, credit accounting.ReservableCredit) (free, held string) {
	t.Helper()
	for _, lot := range credit.Credits {
		if lot.Held {
			held = lot.CreditReference
		} else {
			free = lot.CreditReference
		}
	}
	if free == "" || held == "" || free == held {
		t.Fatalf("reservable lots = %+v, want distinct free and held lots", credit.Credits)
	}
	return free, held
}

func (j *jp14Journey) at(t *testing.T, day, wallClock string) time.Time {
	t.Helper()
	return newFilingClock(t, j.a).atLocal(day, wallClock)
}

func (j *jp14Journey) assertClockStart(t *testing.T) {
	t.Helper()
	j.at(t, jp14DayAccept, "12:00:00")
	claim := j.openClaim(t, j.t1, jp14Amount600, "jp14-t1-claim")
	j.t1Claim = claim.Reference
	drainPaymentsDelivery(t, j.a)
	claim = j.readClaim(t, j.t1Claim)
	if claim.State != jp14StateReserved || claim.DueDay != jp14DayDue ||
		claim.NetAgeDays != 0 || len(claim.Pauses) != 0 {
		t.Fatalf("T1 claim on acceptance day = state %q due %q net %d pauses %+v",
			claim.State, claim.DueDay, claim.NetAgeDays, claim.Pauses)
	}
	if got := j.localDay(claim.CreatedAt); got != jp14DayAccept {
		t.Fatalf("T1 claim acceptance day = %q, want %s", got, jp14DayAccept)
	}
}

func (j *jp14Journey) localDay(at time.Time) string {
	t := j.t
	t.Helper()
	day, err := j.a.pack.LocalDay(at)
	if err != nil {
		t.Fatalf("local day of %v: %v", at, err)
	}
	return day
}

func (j *jp14Journey) openInformationRequest(t *testing.T) {
	t.Helper()
	openedAt := j.at(t, jp14DayRequest, jp14Morning)
	path := jp14Replace(paymentsmodule.RefundClaimInformationRequestsPath, jp14PathClaim, j.t1Claim)
	body := journeyBody(t, jp14StepOpenInfo, map[string]any{"description": jp14Description})
	request := journeyDecodeResponse[paymentsmodule.RefundInformationRequest](t, jp14StepOpenInfo,
		journeyCall(t, j.a, jp14StepOpenInfo, http.MethodPost, path,
			cast.RefundOfficer.Token, body), http.StatusCreated)
	if request.Number != 1 || request.State != paymentsmodule.RefundInformationRequestStateOpen ||
		!request.RequestedAt.Equal(openedAt) || request.Description != jp14Description {
		t.Fatalf("information request = %+v", request)
	}
	drainPaymentsDelivery(t, j.a)
	j.assertDecidedEvent(t, j.t1Claim, jp14ReasonOutcome)
	claim := j.readClaim(t, j.t1Claim)
	if len(claim.Pauses) != 1 || claim.Pauses[0].Reason != jp14ReasonInfo ||
		claim.Pauses[0].ClosedAt != nil || !claim.Pauses[0].OpenedAt.Equal(openedAt) {
		t.Fatalf("T1 pause after request = %+v", claim.Pauses)
	}
	second := journeyCall(t, j.a, "second information request", http.MethodPost, path,
		cast.RefundOfficer.Token, body)
	journeyConflict(t, "second information request", second, jp14PointerState, jp14ReasonOutstand)
}

func (j *jp14Journey) assertDecidedEvent(t *testing.T, claimRef, outcome string) {
	t.Helper()
	if got := readJSONCount(t, j.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1 AND subject=$2 AND data->>'outcome'=$3`,
		paymentsmodule.RefundClaimDecidedType, claimRef, outcome); got != 1 {
		t.Fatalf("refund_claim_decided events for %s outcome %s = %d, want 1", claimRef, outcome, got)
	}
}

func (j *jp14Journey) answerInformationRequest(t *testing.T) {
	t.Helper()
	respondedAt := j.at(t, jp14DayResponse, jp14Morning)
	path := jp14Replace(paymentsmodule.RefundClaimInformationRequestResponsePath, jp14PathClaim, j.t1Claim)
	path = strings.Replace(path, "{number}", "1", 1)
	missing := journeyCall(t, j.a, "answer without evidence", http.MethodPost, path,
		cast.Taxpayer.Token, jp14NoEvidence)
	journeyAssertIssue(t, "answer without evidence", missing, jp14PointerEvid, jp14ReasonEvidence, "")
	body := journeyBody(t, jp14StepAnswerInfo, map[string]any{"evidence_sha256": jp14Evidence})
	answer := journeyDecodeResponse[paymentsmodule.RefundInformationRequest](t, jp14StepAnswerInfo,
		journeyCall(t, j.a, jp14StepAnswerInfo, http.MethodPost, path,
			cast.Taxpayer.Token, body), http.StatusOK)
	if answer.State != paymentsmodule.RefundInformationRequestStateResponded ||
		answer.RespondedAt == nil || !answer.RespondedAt.Equal(respondedAt) ||
		answer.EvidenceSHA256 != jp14Evidence {
		t.Fatalf("answered information request = %+v", answer)
	}
	claim := j.readClaim(t, j.t1Claim)
	if len(claim.Pauses) != 1 || claim.Pauses[0].ClosedAt == nil ||
		!claim.Pauses[0].ClosedAt.Equal(respondedAt) {
		t.Fatalf("T1 pause after response = %+v", claim.Pauses)
	}
}

func (j *jp14Journey) assertElapsedClock(t *testing.T) {
	t.Helper()
	now := j.at(t, jp14DayRead, "12:00:00")
	claim := j.readClaim(t, j.t1Claim)
	if claim.NetAgeDays != 9 || claim.DueDay != jp14PausedDue || len(claim.Pauses) != 1 {
		t.Fatalf("T1 claim on 20 March = net %d due %q pauses %+v",
			claim.NetAgeDays, claim.DueDay, claim.Pauses)
	}
	pause := claim.Pauses[0]
	elapsed := jp14DateDiff(claim.CreatedAt, now)
	paused := jp14DateDiff(pause.OpenedAt, *pause.ClosedAt)
	if elapsed != 19 || paused != 10 || elapsed-paused != claim.NetAgeDays {
		t.Fatalf("T1 clock elapsed=%d paused=%d net=%d, want 19 10 9",
			elapsed, paused, claim.NetAgeDays)
	}
}

func jp14DateDiff(from, to time.Time) int {
	day := func(at time.Time) time.Time {
		utc := at.UTC()
		return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	}
	return int(day(to).Sub(day(from)) / (24 * time.Hour))
}

func (j *jp14Journey) openClaim(t *testing.T, tp *jp14Taxpayer, amount, key string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp14Replace(paymentsmodule.RefundClaimsPath, "account", tp.account)
	body := journeyBody(t, "open refund claim "+key, map[string]any{
		"amount": amount, "payout_account_reference": tp.payout,
	})
	resp, err := j.a.do(t.Context(), http.MethodPost, path, tp.owner, body, key)
	if err != nil {
		t.Fatalf("open refund claim %s: %v", key, err)
	}
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "open refund claim "+key,
		resp, http.StatusCreated)
}

func (j *jp14Journey) readClaim(t *testing.T, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp14Replace(paymentsmodule.RefundClaimPath, jp14PathClaim, reference)
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read refund claim",
		journeyCall(t, j.a, "read refund claim", http.MethodGet, path, cast.RefundOfficer.Token, ""),
		http.StatusOK)
}

func (j *jp14Journey) readVerification(t *testing.T, reference string) jp14Verification {
	t.Helper()
	path := jp14Replace(paymentsmodule.RefundVerificationPath, "verification", reference)
	return journeyDecodeResponse[jp14Verification](t, "read refund verification",
		journeyCall(t, j.a, "read refund verification", http.MethodGet, path,
			cast.RefundOfficer.Token, ""), http.StatusOK)
}

func (j *jp14Journey) verificationDecision(t *testing.T, reference string, revision int,
	decision, token string,
) httpResult {
	t.Helper()
	path := jp14Replace(paymentsmodule.RefundVerificationDecisionPath, "verification", reference)
	body := journeyBody(t, "verification decision", map[string]any{
		"revision": revision, "decision": decision, "evidence_sha256": jp14Evidence,
	})
	return journeyCall(t, j.a, "verification decision", http.MethodPost, path, token, body)
}

func jp14Replace(template, name, value string) string {
	return strings.Replace(template, "{"+name+"}", value, 1)
}

func (j *jp14Journey) claimHeldAndFreeCredit(t *testing.T) {
	t.Helper()
	j.replayFlagOnce(t)
	t2Credit := j.reservable(t, j.t2.account)
	if t2Credit.Held != "60000.00" || t2Credit.Free != jp14Zero {
		t.Fatalf("T2 reservable credit = %+v, want all held", t2Credit)
	}
	j.t2Claim = j.heldClaim(t, j.t2, "jp14-t2-claim").Reference
	j.assertHeldClaim(t, j.t2Claim, j.t2Cred)
	decision := j.claimDecision(t, j.t2Claim, jp14DecisionApprove)
	journeyConflict(t, "decision while credit held", decision, jp14PointerCredit, jp14ReasonHoldAct)

	j.t6Claim = j.openClaim(t, j.t6, jp14Amount150, "jp14-t6-claim").Reference
	drainPaymentsDelivery(t, j.a)
	claim := j.readClaim(t, j.t6Claim)
	if claim.State != jp14StateReserved || claim.PauseReason != "" || len(claim.Pauses) != 0 {
		t.Fatalf("T6 claim = state %q pause %q pauses %+v, want reserved", claim.State, claim.PauseReason, claim.Pauses)
	}
	ledger := refundLedger(t, j.a, j.t6Claim)
	if ledger.Reservation == nil || ledger.Reservation.State != jp14StateActive ||
		ledger.Reservation.Amount != jp14Amount150 || len(ledger.Reservation.Credits) != 1 ||
		ledger.Reservation.Credits[0].CreditReference != j.t6Free ||
		ledger.Reservation.Credits[0].Amount != jp14Amount150 {
		t.Fatalf("T6 ledger reservation = %+v, want 150.00 from the free lot %s", ledger.Reservation, j.t6Free)
	}
}

func (j *jp14Journey) replayFlagOnce(t *testing.T) {
	t.Helper()
	redeliverOutboxEvent(t, j.a, j.a.filingStore, jp14FilingDelivery, j.t2Flag)
	drainPaymentsDelivery(t, j.a)
	if got := readJSONCount(t, j.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.refund_verification WHERE return_reference=$1 AND version=1`,
		j.t2.returnRef); got != 1 {
		t.Fatalf("verifications after replaying Filing flag = %d, want 1", got)
	}
}

func (j *jp14Journey) heldClaim(t *testing.T, tp *jp14Taxpayer, key string) paymentsmodule.RefundClaim {
	t.Helper()
	claim := j.openClaim(t, tp, jp14Amount100, key)
	drainPaymentsDelivery(t, j.a)
	read := j.readClaim(t, claim.Reference)
	if read.State != jp14StateVerify || read.PauseReason != jp14ReasonHold ||
		read.CreditReference == "" || read.VerificationReference == "" || len(read.Pauses) != 1 ||
		read.Pauses[0].Reason != jp14ReasonHold || read.Pauses[0].ClosedAt != nil {
		t.Fatalf("held claim %s = %+v, want verifying paused for filing_hold", read.Reference, read)
	}
	if got := j.instructionCount(t, jp14InstructionKey, read.Reference); got != 0 {
		t.Fatalf("reservation instructions for held claim %s = %d, want 0", read.Reference, got)
	}
	return read
}

func (j *jp14Journey) assertHeldClaim(t *testing.T, claimRef, creditRef string) {
	t.Helper()
	claim := j.readClaim(t, claimRef)
	if claim.CreditReference != creditRef || claim.PauseReason != jp14ReasonHold ||
		len(claim.Pauses) != 1 || claim.Pauses[0].Reason != jp14ReasonHold {
		t.Fatalf("claim %s = %+v, want paused on credit %s", claimRef, claim, creditRef)
	}
}

func (j *jp14Journey) claimDecision(t *testing.T, claimRef, decision string) httpResult {
	t.Helper()
	path := jp14Replace(paymentsmodule.RefundClaimDecisionPath, jp14PathClaim, claimRef)
	body := journeyBody(t, "claim decision", map[string]any{
		"decision": decision, "rationale": "JP14 decision on the claim.",
	})
	return journeyCall(t, j.a, "claim decision", http.MethodPost, path, cast.RefundApprover.Token, body)
}

func (j *jp14Journey) instructionCount(t *testing.T, message, reference string) int {
	t.Helper()
	items := j.instructions(t)
	count := 0
	for _, item := range items {
		if item.Message == message && item.Reference == reference {
			count++
		}
	}
	return count
}

func (j *jp14Journey) instructions(t *testing.T) []paymentsmodule.Instruction {
	t.Helper()
	return journeyDecodeResponse[[]paymentsmodule.Instruction](t, "payment instructions",
		journeyCall(t, j.a, "payment instructions", http.MethodGet, paymentsmodule.InstructionsPath,
			cast.RefundOfficer.Token, ""), http.StatusOK)
}

func (j *jp14Journey) releaseVerificationHold(t *testing.T) {
	t.Helper()
	claim := j.readClaim(t, j.t2Claim)
	verification := j.readVerification(t, claim.VerificationReference)
	j.approveHoldRelease(t, verification)
	if got := j.instructionCount(t, jp14HoldReleaseKey, j.t2Cred); got != 1 {
		t.Fatalf("refund_hold_released instructions for %s = %d, want 1", j.t2Cred, got)
	}
	stepPaymentsDelivery(t, j.a)
	j.assertHoldAnswerHeld(t, verification.Reference)
	drainPaymentsDelivery(t, j.a)
	j.assertReleasedClaim(t)
}

func (j *jp14Journey) approveHoldRelease(t *testing.T, verification jp14Verification) {
	t.Helper()
	revision := verification.Revision
	proposed := journeyDecodeResponse[jp14Verification](t, "record release outcome",
		j.verificationDecision(t, verification.Reference, revision, "release", cast.RefundOfficer.Token),
		http.StatusOK)
	if proposed.State != "pending_approval" || proposed.Revision != revision+1 {
		t.Fatalf("proposed release = %+v", proposed)
	}
	self := j.verificationDecision(t, verification.Reference, proposed.Revision, jp14DecisionApprove, cast.RefundOfficer.Token)
	jp14RequireForbidden(t, "maker approves own verification", self, jp14ReasonMaker)
	approved := journeyDecodeResponse[jp14Verification](t, "approve release",
		j.verificationDecision(t, verification.Reference, proposed.Revision, jp14DecisionApprove, cast.RefundApprover.Token),
		http.StatusOK)
	if approved.State != "releasing" || approved.Revision != proposed.Revision+1 {
		t.Fatalf("approved release = %+v", approved)
	}
}

func (j *jp14Journey) assertHoldAnswerHeld(t *testing.T, verificationRef string) {
	t.Helper()
	claim := j.readClaim(t, j.t2Claim)
	if claim.State != jp14StateVerify || claim.PauseReason != jp14ReasonHold ||
		len(claim.Pauses) != 1 || claim.Pauses[0].ClosedAt != nil {
		t.Fatalf("claim before ledger answer = %+v, want still verifying and paused", claim)
	}
	if got := j.instructionCount(t, jp14InstructionKey, j.t2Claim); got != 0 {
		t.Fatalf("reservation instructions before ledger answer = %d, want 0", got)
	}
	decision := j.claimDecision(t, j.t2Claim, jp14DecisionApprove)
	journeyConflict(t, "decision before hold release answer", decision, jp14PointerCredit, jp14ReasonHoldAct)
	verification := j.readVerification(t, verificationRef)
	if verification.State != "releasing" {
		t.Fatalf("verification before ledger answer = %+v, want releasing", verification)
	}
}

func (j *jp14Journey) assertReleasedClaim(t *testing.T) {
	t.Helper()
	claim := j.readClaim(t, j.t2Claim)
	if claim.State != jp14StateReserved || claim.PauseReason != "" ||
		len(claim.Pauses) != 1 || claim.Pauses[0].ClosedAt == nil {
		t.Fatalf("claim after hold release = %+v, want reserved with closed pause", claim)
	}
	ledger := refundLedger(t, j.a, j.t2Claim)
	if ledger.Reservation == nil || ledger.Reservation.State != jp14StateActive ||
		ledger.Reservation.Amount != jp14Amount100 {
		t.Fatalf("T2 reservation after release = %+v, want active 100.00", ledger.Reservation)
	}
	returnCredit := j.returnCredit(t, j.t2.returnRef)
	if returnCredit.Held {
		t.Fatalf("T2 return credit %s is still held after release", returnCredit.CreditReference)
	}
	t6 := refundLedger(t, j.a, j.t6Claim)
	if t6.Reservation == nil || t6.Reservation.State != jp14StateActive ||
		t6.Reservation.Amount != jp14Amount150 {
		t.Fatalf("T6 reservation after release = %+v, want active 150.00", t6.Reservation)
	}
}

func (j *jp14Journey) declineThirdVerification(t *testing.T) {
	t.Helper()
	claim := j.heldClaim(t, j.t3, "jp14-t3-claim")
	j.t3Claim = claim.Reference
	verification := j.readVerification(t, claim.VerificationReference)
	proposed := journeyDecodeResponse[jp14Verification](t, "record decline outcome",
		j.verificationDecision(t, verification.Reference, verification.Revision, "decline", cast.RefundOfficer.Token),
		http.StatusOK)
	declined := journeyDecodeResponse[jp14Verification](t, "approve decline",
		j.verificationDecision(t, verification.Reference, proposed.Revision, jp14DecisionApprove, cast.RefundApprover.Token),
		http.StatusOK)
	if declined.State != jp14StateDeclined {
		t.Fatalf("declined verification = %+v, want declined", declined)
	}
	drainPaymentsDelivery(t, j.a)
	rejected := j.readClaim(t, j.t3Claim)
	if rejected.State != jp14StateRejected || rejected.PauseReason != "" ||
		rejected.CreditReference != "" {
		t.Fatalf("declined claim = %+v, want rejected with no hold", rejected)
	}
	if got := j.instructionCount(t, jp14EventCancelled, j.t3Claim); got != 0 {
		t.Fatalf("refund_cancelled instructions for declined claim = %d, want 0", got)
	}
	credit := j.returnCredit(t, j.t3.returnRef)
	if !credit.Held {
		t.Fatalf("T3 credit %s lost its hold on decline", credit.CreditReference)
	}
}

func (j *jp14Journey) claimRestoredReturnHold(t *testing.T) {
	t.Helper()
	j.amendReturn(t, j.t3, jp14ReturnDebitB, "jp14-t3-restore-v2")
	drainPaymentsDelivery(t, j.a)
	j.cancelStandingReturn(t, j.t3.returnRef)
	drainPaymentsDelivery(t, j.a)
	if got := readJSONCount(t, j.a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type=$1 AND data->>'return'=$2`,
		filing.EventType(filing.ActionRefundClaimFlagged), j.t3.returnRef); got != 1 {
		t.Fatalf("restored Filing flag events = %d, want only the original version", got)
	}
	j.t3RestoredCred = j.returnCredit(t, j.t3.returnRef).CreditReference
	credit := j.returnCredit(t, j.t3.returnRef)
	if !credit.Held || credit.CreditReference != j.t3RestoredCred {
		t.Fatalf("restored credit = %+v, want held at %s", credit, j.t3RestoredCred)
	}
	claim := j.heldClaim(t, j.t3, "jp14-restored-claim")
	j.t3RestoredClaim = claim.Reference
	if claim.CreditReference != j.t3RestoredCred {
		t.Fatalf("restored claim credit = %q, want %s", claim.CreditReference, j.t3RestoredCred)
	}
	verification := j.readVerification(t, claim.VerificationReference)
	if verification.State != jp14StateOpen || verification.CreditReference != j.t3RestoredCred ||
		verification.ClaimReference != claim.Reference || verification.Revision != 1 {
		t.Fatalf("restored verification opened from ledger facts = %+v, want open for %s",
			verification, j.t3RestoredCred)
	}
	if standing := j.returnCredit(t, j.t3.returnRef); !standing.Held ||
		standing.CreditReference != j.t3RestoredCred {
		t.Fatalf("restored credit after claim = %+v, want hold standing on %s",
			standing, j.t3RestoredCred)
	}
}

func (j *jp14Journey) flagBeforeCreditPosting(t *testing.T) {
	t.Helper()
	newFilingClock(t, j.a).runDailyWork()
	j.t9Return = j.fileReturn(t, j.t1, jp14ReturnCredit, "jp14-t1-late-credit")
	handoff := j.latestReturnHandoff(t, j.t9Return)
	holdFilingDelivery(t, j.a, handoff)
	drainPaymentsDelivery(t, j.a)
	j.t9Verif = readJSONString(t, j.a.services.PaymentsStore,
		`SELECT reference FROM payments.refund_verification WHERE return_reference=$1 AND version=1`,
		j.t9Return)
	j.assertAwaitingCredit(t)
	j.finishDeferredHandoff(t, handoff)
}

func (j *jp14Journey) latestReturnHandoff(t *testing.T, returnRef string) string {
	t.Helper()
	return readJSONString(t, j.a.filingStore,
		`SELECT event_id FROM filing.outbox WHERE event_type=$1 AND data->>'return_reference'=$2
		 ORDER BY id DESC LIMIT 1`,
		filing.EventType(filing.ActionLiabilityHandoffRequested), returnRef)
}

func holdFilingDelivery(t *testing.T, a *app, eventID string) {
	t.Helper()
	now := a.clock.Now().UTC()
	_, err := a.filingStore.Exec(t.Context(), `INSERT INTO filing.event_delivery
		(destination,event_id,subject,revision,sequence,outbox_id,state,attempts,
		 acknowledged_at,created_at,updated_at)
		SELECT 'accounting',event_id,subject,revision,sequence,id,'acknowledged',1,$2,$2,$2
		FROM filing.outbox WHERE event_id=$1`, eventID, now)
	if err != nil {
		t.Fatalf("hold filing handoff delivery %s: %v", eventID, err)
	}
}

func (j *jp14Journey) assertAwaitingCredit(t *testing.T) {
	t.Helper()
	verification := j.readVerification(t, j.t9Verif)
	if verification.State != jp14StateAwait || verification.CreditReference != "" ||
		verification.ReturnReference != j.t9Return || verification.Version != 1 {
		t.Fatalf("verification before credit posts = %+v", verification)
	}
	release := j.verificationDecision(t, j.t9Verif, verification.Revision, "release", cast.RefundOfficer.Token)
	journeyConflict(t, "release before credit posts", release, jp14PointerCredit, jp14ReasonCredit)
}

func (j *jp14Journey) finishDeferredHandoff(t *testing.T, eventID string) {
	t.Helper()
	redeliverOutboxEvent(t, j.a, j.a.filingStore, jp14FilingDelivery, eventID)
	drainPaymentsDelivery(t, j.a)
	posted := j.returnCredit(t, j.t9Return)
	if posted.CreditReference == "" || !posted.Held {
		t.Fatalf("T9 posted credit = %+v, want a held credit", posted)
	}
	if err := j.a.services.PaymentsJobs.RunHourly(t.Context(),
		paymentsmodule.JobRefundHoldResolution, j.a.clock.Now()); err != nil {
		t.Fatalf("run refund_hold_resolution: %v", err)
	}
	verification := j.readVerification(t, j.t9Verif)
	if verification.State != jp14StateOpen || verification.CreditReference != posted.CreditReference {
		t.Fatalf("verification after refund_hold_resolution = %+v, want open with %s",
			verification, posted.CreditReference)
	}
}

func (j *jp14Journey) replayRefundClockJob(t *testing.T) {
	t.Helper()
	job := paymentsmodule.RefundClock{Store: j.a.services.PaymentsStore, Pack: j.a.pack, Clock: j.a.clock}
	if err := job.RunDaily(t.Context(), "jp14-clock-first"); err != nil {
		t.Fatalf("first refund_clock run: %v", err)
	}
	before := j.claimsSnapshot(t)
	if err := job.RunDaily(t.Context(), "jp14-clock-second"); err != nil {
		t.Fatalf("second refund_clock run: %v", err)
	}
	if after := j.claimsSnapshot(t); after != before {
		t.Fatalf("second refund_clock run changed claims:\nbefore=%s\nafter=%s", before, after)
	}
}

func (j *jp14Journey) claimsSnapshot(t *testing.T) string {
	t.Helper()
	parts := make([]string, 0, 4)
	for _, ref := range []string{j.t1Claim, j.t2Claim, j.t6Claim, j.t3RestoredClaim} {
		path := jp14Replace(paymentsmodule.RefundClaimPath, jp14PathClaim, ref)
		parts = append(parts, snapshotBody(journeyCall(t, j.a, "snapshot refund claim",
			http.MethodGet, path, cast.RefundOfficer.Token, "")))
	}
	return strings.Join(parts, "\n")
}

func jp14RequireForbidden(t *testing.T, step string, resp httpResult, reason string) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, http.StatusForbidden)
	for _, issue := range problem.Errors {
		if issue.Reason == reason {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want reason %s", step, problem.Errors, reason)
}
