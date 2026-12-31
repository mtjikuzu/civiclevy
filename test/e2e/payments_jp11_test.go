package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp11ClaimAmount        = "1000.00"
	jp11ReducedAmount      = "600.00"
	jp11AvailableAmount    = "400.00"
	jp11AdjustmentMinor    = 100000
	jp11Rationale          = "Evidence supports only part of the claim."
	jp11RecommendationWhy  = "Credit and destination are verified."
	jp11EvidenceSHA256     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	jp11AmountPointer      = "/amount"
	jp11RefusedPointer     = "/taxpayer_reference"
	jp11CreditKey          = "jp11-credit"
	jp11ClaimKey           = "jp11-claim"
	jp11SimulatedApprove   = "jp11-simulated-approve"
	jp11AnswerDestination  = "payments"
	jp11ClaimPathParam     = "claim"
	jp11AccountPathParam   = "account"
	jp11PaymentsDelivery   = "payments.event_delivery"
	jp11AccountingDelivery = "accounting.event_delivery"
	jp11ReducedMessage     = "refund_reservation_reduced"
	jp11ApprovedMessage    = "refund_approved"
	jp11ReducedOutcome     = "reduced"
	jp11ZeroAmount         = "0.00"
	jp11ActiveState        = "active"
	jp11FieldAmount        = "amount"
	jp11FieldRationale     = "rationale"
	jp11FieldDecision      = "decision"
	jp11StepVerification   = "record verification outcome"
	jp11StepReduceByMaker  = "reduce by maker"
	jp11StepReduceClaim    = "reduce refund claim"

	jp11AccountingPrefix = "io.civiclevy.accounting."
	jp11ReducedType      = paymentcontract.TypePrefix + jp11ReducedMessage
	jp11ApprovedType     = paymentcontract.TypePrefix + jp11ApprovedMessage
	jp11ReservedType     = jp11AccountingPrefix + paymentsmodule.RefundReservedAction
	jp11RefusedType      = jp11AccountingPrefix + accountingcontract.ActionInstructionRefused
)

type jp11Fixture struct {
	taxpayerRef     string
	vatRegistration string
	vatAccount      string
	payoutRef       string
	creditRef       string
	claimRef        string
	lockRequest     string
	reductionEvent  string
}

func TestJP11ReduceClaimUnderLock(t *testing.T) {
	t.Parallel()
	a := startPaymentsApp(t, "paymentsjp11", nil)
	f := jp11Setup(t, a)
	f = jp11StepReduce(t, a, f)
	jp11StepAdjustmentRefused(t, a, f)
	jp11StepApproveAndReplay(t, a, f)
}

func jp11Setup(t *testing.T, a *app) jp11Fixture {
	t.Helper()
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: cast.Taxpayer.Token,
	})
	vat := activateVAT(t, a, fx, cast.Taxpayer.Token, testTokenCheckerA)
	activateSuspensionJourneyType(t, a, fx, "income_tax", false)
	drainPaymentsDelivery(t, a)
	taxpayer := fx.Application.TaxpayerRef
	verifyClosurePayout(t, a, taxpayer)
	payoutRef := jp11ListedPayout(t, a, taxpayer)
	vatAccount := jp11AccountRef(t, a, vat.Reference)
	jp11GrantCredit(t, a, vat.Reference)
	creditRef := jp11SoleCredit(t, a, vatAccount)
	claim := jp11OpenClaim(t, a, vatAccount, payoutRef)
	drainPaymentsDelivery(t, a)
	claim = jp11ReadClaim(t, a, claim.Reference)
	if claim.State != "verifying" {
		t.Fatalf("reserved claim state = %q, want verifying", claim.State)
	}
	claim = jp11VerificationOutcome(t, a, claim.Reference)
	if claim.State != "pending_approval" || claim.NextRole != paymentsmodule.RoleRefundApprover ||
		claim.Remaining != 1 || claim.Amount != jp11ClaimAmount {
		t.Fatalf("claim before reduction = %+v, want pending_approval at %s", claim, jp11ClaimAmount)
	}
	f := jp11Fixture{
		taxpayerRef: taxpayer, vatRegistration: vat.Reference,
		vatAccount: vatAccount, payoutRef: payoutRef,
		creditRef: creditRef, claimRef: claim.Reference,
	}
	balance, _ := jp11LedgerAccount(t, a, f)
	if !balance.JournalLockHeld || balance.JournalLockRequest == "" {
		t.Fatalf("setup journal lock = %+v, want held", balance)
	}
	f.lockRequest = balance.JournalLockRequest
	jp11AssertLockedLedger(t, a, f, jp11ClaimAmount, jp11ZeroAmount)
	jp11AssertRefundReservation(t, a, f, jp11ActiveState, jp11ClaimAmount)
	return f
}

func jp11ListedPayout(t *testing.T, a *app, taxpayer string) string {
	t.Helper()
	path := jp11Replace(paymentsmodule.TaxpayerPayoutAccountsPath, "taxpayer_reference", taxpayer)
	const step = "list payout accounts"
	accounts := journeyDecodeResponse[[]paymentsmodule.PayoutAccount](t, step,
		journeyCall(t, a, step, http.MethodGet, path, cast.Taxpayer.Token, ""),
		http.StatusOK)
	for _, account := range accounts {
		if account.State == paymentsmodule.PayoutAccountStateVerified {
			return account.Reference
		}
	}
	t.Fatalf("verified payout accounts = %+v, want one", accounts)
	return ""
}

func jp11AccountRef(t *testing.T, a *app, registration string) string {
	t.Helper()
	path := jp11Replace(accounting.RegistrationAccountsPath, "registration_reference", registration)
	accounts := journeyDecodeResponse[[]struct {
		Reference string `json:"account_reference"`
	}](t, "taxpayer accounts", journeyCall(t, a, "taxpayer accounts", http.MethodGet, path,
		cast.Taxpayer.Token, ""), http.StatusOK)
	if len(accounts) != 1 || accounts[0].Reference == "" {
		t.Fatalf("taxpayer accounts = %+v, want one", accounts)
	}
	return accounts[0].Reference
}

func jp11GrantCredit(t *testing.T, a *app, registration string) {
	t.Helper()
	sendPaymentsMessage(t, a, jp11CreditKey, paymentMessage("payment_cleared", map[string]any{
		"payment_reference": "PAY-JP11-CREDIT", jp11FieldAmount: jp11ClaimAmount,
		"currency": a.pack.Currency, "value_date": testInstant.Format(time.DateOnly),
		"channel": "bank_transfer", "bank_account": "collections",
		"target": map[string]any{"registration_reference": registration, "tax_type": "vat"},
	}))
	drainPaymentsDelivery(t, a)
}

func jp11SoleCredit(t *testing.T, a *app, account string) string {
	t.Helper()
	path := jp11Replace(accounting.AccountCreditsPath, jp11AccountPathParam, account)
	credits := journeyDecodeResponse[[]accounting.CreditSummary](t, "account credits",
		journeyCall(t, a, "account credits", http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	if len(credits) != 1 || credits[0].CreditReference == "" || credits[0].Unspent != jp11ClaimAmount {
		t.Fatalf("account credits = %+v, want one credit of %s", credits, jp11ClaimAmount)
	}
	return credits[0].CreditReference
}

func jp11OpenClaim(t *testing.T, a *app, account, payout string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp11Replace(paymentsmodule.RefundClaimsPath, jp11AccountPathParam, account)
	body := journeyBody(t, "open refund claim", map[string]any{
		jp11FieldAmount: jp11ClaimAmount, "payout_account_reference": payout,
	})
	resp, err := a.do(t.Context(), http.MethodPost, path, cast.Taxpayer.Token, body, jp11ClaimKey)
	if err != nil {
		t.Fatalf("open refund claim: %v", err)
	}
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "open refund claim",
		resp, http.StatusCreated)
}

func jp11ReadClaim(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp11Replace(paymentsmodule.RefundClaimPath, jp11ClaimPathParam, reference)
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read refund claim",
		journeyCall(t, a, "read refund claim", http.MethodGet, path, cast.RefundOfficer.Token, ""),
		http.StatusOK)
}

func jp11VerificationOutcome(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp11Replace(paymentsmodule.RefundClaimVerificationOutcomePath, jp11ClaimPathParam, reference)
	body := journeyBody(t, jp11StepVerification, map[string]any{
		"recommendation":  paymentsmodule.RefundRecommendationApprove,
		"evidence_sha256": jp11EvidenceSHA256, jp11FieldRationale: jp11RecommendationWhy,
	})
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp11StepVerification,
		journeyCall(t, a, jp11StepVerification, http.MethodPost, path,
			cast.RefundOfficer.Token, body), http.StatusOK)
}

func jp11StepReduce(t *testing.T, a *app, f jp11Fixture) jp11Fixture {
	t.Helper()
	path := jp11Replace(paymentsmodule.RefundClaimDecisionPath, jp11ClaimPathParam, f.claimRef)
	self := journeyCall(t, a, jp11StepReduceByMaker, http.MethodPost, path, cast.RefundOfficer.Token,
		journeyBody(t, jp11StepReduceByMaker, map[string]any{
			jp11FieldDecision: paymentsmodule.RefundDecisionReduce, jp11FieldAmount: jp11ReducedAmount,
			jp11FieldRationale: jp11Rationale,
		}))
	jp11RequireForbidden(t, jp11StepReduceByMaker, self, string(domain.ReasonMakerIsApprover))
	for _, amount := range []string{"1200.00", "0.00"} {
		resp := journeyCall(t, a, "invalid reduction "+amount, http.MethodPost, path,
			cast.RefundApprover.Token, journeyBody(t, "invalid reduction", map[string]any{
				jp11FieldDecision: paymentsmodule.RefundDecisionReduce, jp11FieldAmount: amount,
				jp11FieldRationale: jp11Rationale,
			}))
		journeyAssertIssue(t, "invalid reduction "+amount, resp, jp11AmountPointer,
			string(domain.ReasonReducedAmountInvalid), "")
	}
	decided := journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp11StepReduceClaim,
		journeyCall(t, a, jp11StepReduceClaim, http.MethodPost, path, cast.RefundApprover.Token,
			journeyBody(t, jp11StepReduceClaim, map[string]any{
				jp11FieldDecision: paymentsmodule.RefundDecisionReduce, jp11FieldAmount: jp11ReducedAmount,
				jp11FieldRationale: jp11Rationale,
			})), http.StatusOK)
	if decided.Reference != f.claimRef || decided.State != paymentsmodule.RefundClaimStateReducing ||
		decided.Amount != jp11ClaimAmount {
		t.Fatalf("reducing claim = %+v, want reducing at previous %s", decided, jp11ClaimAmount)
	}
	if got := readJSONCount(t, a.services.PaymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, jp11ReducedType, f.claimRef); got != 1 {
		t.Fatalf("refund_reservation_reduced events = %d, want 1", got)
	}
	amount := readJSONString(t, a.services.PaymentsStore, `SELECT data->>'amount' FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, jp11ReducedType, f.claimRef)
	if amount != jp11ReducedAmount {
		t.Fatalf("refund_reservation_reduced amount = %q, want %s", amount, jp11ReducedAmount)
	}
	f.reductionEvent = readJSONString(t, a.services.PaymentsStore,
		`SELECT event_id FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		jp11ReducedType, f.claimRef)
	return f
}

func jp11StepAdjustmentRefused(t *testing.T, a *app, f jp11Fixture) {
	t.Helper()
	payload := acctest.New(t).OfficerRequest("", jp11AdjustmentMinor)
	creditRef := "CRED-" + strings.TrimPrefix(f.creditRef, "CR-")
	payload["lines"].([]acctest.Payload)[0]["credit_reference"] = creditRef
	path := jp11Replace(accounting.AdjustmentsPath, jp11AccountPathParam, f.vatAccount)
	const step = "adjustment draft"
	draft := journeyDecodeResponse[accounting.Request](t, step,
		journeyCall(t, a, step, http.MethodPost, path, cast.LedgerMaker.Token,
			journeyBody(t, step, payload)), http.StatusOK)
	submitPath := accounting.RequestsPath + draft.Reference + "/submission"
	submit := journeyCall(t, a, "submit adjustment", http.MethodPost, submitPath,
		cast.LedgerMaker.Token, `{"revision":1}`)
	journeyConflict(t, "adjustment under refund lock", submit,
		jp11RefusedPointer, string(domain.ReasonJournalLockActive))
	jp11AssertLockedLedger(t, a, f, jp11ClaimAmount, jp11ZeroAmount)
}

func jp11StepApproveAndReplay(t *testing.T, a *app, f jp11Fixture) {
	t.Helper()
	jp11Dispatch(t, a)
	jp11AssertLockedLedger(t, a, f, jp11ReducedAmount, jp11AvailableAmount)
	jp11AssertRefundReservation(t, a, f, jp11ActiveState, jp11ReducedAmount)
	answerEvent := jp11ReducedAnswerEvent(t, a, f)
	jp11ReplayAndRefuse(t, a, f, answerEvent)
	jp11ReleaseAndApprove(t, a, f, answerEvent)
	jp11ReplayAnswerAndSettle(t, a, f, answerEvent)
}

func jp11ReducedAnswerEvent(t *testing.T, a *app, f jp11Fixture) string {
	t.Helper()
	eventID := readJSONString(t, a.accountingStore, `SELECT event_id FROM accounting.outbox
		WHERE event_type=$1 AND subject=$2 AND data->>'amount'=$3 ORDER BY id DESC LIMIT 1`,
		jp11ReservedType, f.claimRef, jp11ReducedAmount)
	if eventID == "" {
		t.Fatalf("no refund_reserved event for %s at %s", f.claimRef, jp11ReducedAmount)
	}
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.outbox
		WHERE event_type=$1 AND subject=$2 AND data->>'amount'=$3`,
		jp11ReservedType, f.claimRef, jp11ReducedAmount); got != 1 {
		t.Fatalf("refund_reserved events at %s = %d, want 1", jp11ReducedAmount, got)
	}
	return eventID
}

func jp11ReplayAndRefuse(t *testing.T, a *app, f jp11Fixture, answerEvent string) {
	t.Helper()
	redeliverOutboxEvent(t, a, a.services.PaymentsStore, jp11PaymentsDelivery, f.reductionEvent)
	jp11HoldAccountingReply(t, a, answerEvent)
	sendPaymentsMessage(t, a, jp11SimulatedApprove, paymentMessage(jp11ApprovedMessage,
		map[string]any{"refund_reference": f.claimRef, jp11FieldAmount: jp11ClaimAmount}))
	jp11Dispatch(t, a)
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.outbox
		WHERE event_type=$1 AND subject=$2 AND data->>'reason'=$3 AND data->>'message'=$4`,
		jp11RefusedType, f.claimRef,
		"refund_amount_mismatch", jp11ApprovedMessage); got != 1 {
		t.Fatalf("refund_amount_mismatch refusals = %d, want 1", got)
	}
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.outbox
		WHERE event_type=$1 AND subject=$2 AND data->>'amount'=$3`,
		jp11ReservedType, f.claimRef, jp11ReducedAmount); got != 1 {
		t.Fatalf("replayed reduction answered %d times, want 1", got)
	}
	jp11Dispatch(t, a)
	if claim := jp11ReadClaim(t, a, f.claimRef); claim.State != paymentsmodule.RefundClaimStateReducing {
		t.Fatalf("claim after ignored refusal = %+v, want reducing", claim)
	}
	jp11AssertLockedLedger(t, a, f, jp11ReducedAmount, jp11AvailableAmount)
}

func jp11ReleaseAndApprove(t *testing.T, a *app, f jp11Fixture, answerEvent string) {
	t.Helper()
	redeliverOutboxEvent(t, a, a.accountingStore, jp11AccountingDelivery, answerEvent)
	jp11Dispatch(t, a)
	claim := jp11ReadClaim(t, a, f.claimRef)
	if claim.State != "approved" ||
		claim.Amount != jp11ReducedAmount {
		t.Fatalf("approved claim = %+v, want approved at %s", claim, jp11ReducedAmount)
	}
	jp11AssertReducedDecisionEvent(t, a, f)
	jp11AssertApprovedInstruction(t, a, f)
	jp11AssertLockedLedger(t, a, f, jp11ReducedAmount, jp11AvailableAmount)
}

func jp11AssertReducedDecisionEvent(t *testing.T, a *app, f jp11Fixture) {
	t.Helper()
	count := readJSONCount(t, a.services.PaymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2 AND data->>'outcome'=$3 AND data->>'rationale'=$4`,
		paymentsmodule.RefundClaimDecidedType, f.claimRef, jp11ReducedOutcome, jp11Rationale)
	if count != 1 {
		t.Fatalf("reduced refund_claim_decided events = %d, want 1", count)
	}
}

func jp11AssertApprovedInstruction(t *testing.T, a *app, f jp11Fixture) {
	t.Helper()
	eventID := "instruction:" + jp11ApprovedMessage + ":" + f.claimRef
	count := readJSONCount(t, a.services.PaymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE event_id=$1 AND event_type=$2 AND data->>'amount'=$3 AND data->>'refund_reference'=$4`,
		eventID, jp11ApprovedType, jp11ReducedAmount, f.claimRef)
	if count != 1 {
		t.Fatalf("refund_approved instruction at %s = %d, want 1", jp11ReducedAmount, count)
	}
}

func jp11ReplayAnswerAndSettle(t *testing.T, a *app, f jp11Fixture, answerEvent string) {
	t.Helper()
	redeliverOutboxEvent(t, a, a.accountingStore, jp11AccountingDelivery, answerEvent)
	drainPaymentsDelivery(t, a)
	claim := jp11ReadClaim(t, a, f.claimRef)
	if claim.State != paymentsmodule.RefundClaimStateAwaitingFunding ||
		claim.Amount != jp11ReducedAmount || claim.NetResidual != jp11ReducedAmount {
		t.Fatalf("funded claim = %+v, want awaiting_funding with residual %s", claim, jp11ReducedAmount)
	}
	ledger := jp11AssertRefundReservation(t, a, f, "consumed", jp11ReducedAmount)
	if ledger.Payable == nil || ledger.Payable.State != "raised" ||
		ledger.Payable.Amount != jp11ReducedAmount || ledger.VoucherNumber == "" ||
		ledger.VoucherNumber != claim.VoucherNumber {
		t.Fatalf("approved refund ledger = %+v, want raised payable %s matching claim %s",
			ledger, jp11ReducedAmount, claim.VoucherNumber)
	}
	jp11AssertLockedLedger(t, a, f, jp11ZeroAmount, jp11AvailableAmount)
	jp11AssertReducedDecisionEvent(t, a, f)
	jp11AssertApprovedInstruction(t, a, f)
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.outbox
		WHERE event_type=$1 AND subject=$2 AND data->>'amount'=$3`,
		jp11ReservedType, f.claimRef, jp11ReducedAmount); got != 1 {
		t.Fatalf("refund_reserved events after replay = %d, want 1", got)
	}
	jp11AssertAnsweredInstructions(t, a, f)
}

func jp11AssertAnsweredInstructions(t *testing.T, a *app, f jp11Fixture) {
	t.Helper()
	instructions := journeyDecodeResponse[[]paymentsmodule.Instruction](t, "answered instructions",
		journeyCall(t, a, "answered instructions", http.MethodGet,
			paymentsmodule.InstructionsPath+"?state="+paymentsmodule.InstructionStateAnswered,
			cast.RefundOfficer.Token, ""), http.StatusOK)
	var reduced, approved int
	for _, instruction := range instructions {
		if instruction.State != paymentsmodule.InstructionStateAnswered {
			t.Fatalf("answered instruction = %+v", instruction)
		}
		if instruction.Message == jp11ReducedMessage &&
			strings.HasPrefix(instruction.Reference, f.claimRef+":") {
			reduced++
		}
		if instruction.Message == jp11ApprovedMessage && instruction.Reference == f.claimRef {
			approved++
		}
	}
	if reduced != 1 || approved != 1 {
		t.Fatalf("answered instructions reduced=%d approved=%d, want 1 each", reduced, approved)
	}
}

func jp11AssertLockedLedger(t *testing.T, a *app, f jp11Fixture,
	reserved, available string,
) {
	t.Helper()
	balance, account := jp11LedgerAccount(t, a, f)
	if !balance.JournalLockHeld || balance.JournalLockRequest != f.lockRequest ||
		account.ReservedCredit != reserved || account.AvailableCredit != available {
		t.Fatalf("ledger balance = %+v account=%+v lock=%q, want reserved %s available %s lock %s",
			balance, account, balance.JournalLockRequest, reserved, available, f.lockRequest)
	}
	ledger := refundLedger(t, a, f.claimRef)
	if !ledger.JournalLock.Held || ledger.JournalLock.Request != f.lockRequest {
		t.Fatalf("refund ledger lock = %+v, want %s", ledger.JournalLock, f.lockRequest)
	}
}

func jp11LedgerAccount(t *testing.T, a *app, f jp11Fixture) (
	accounting.ConsolidatedBalance, accounting.BalanceSnapshot,
) {
	t.Helper()
	path := jp11Replace(accounting.AccountBalancePath, "taxpayer_reference", f.taxpayerRef)
	balance := journeyDecodeResponse[accounting.ConsolidatedBalance](t, "ledger balance",
		journeyCall(t, a, "ledger balance", http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	for _, account := range balance.Accounts {
		if account.Reference == f.vatAccount {
			return balance, account
		}
	}
	t.Fatalf("balance names no account %s: %+v", f.vatAccount, balance.Accounts)
	return accounting.ConsolidatedBalance{}, accounting.BalanceSnapshot{}
}

func jp11AssertRefundReservation(t *testing.T, a *app, f jp11Fixture,
	state, amount string,
) accounting.RefundLedger {
	t.Helper()
	ledger := refundLedger(t, a, f.claimRef)
	if ledger.RefundReference != f.claimRef || ledger.TaxpayerReference != f.taxpayerRef ||
		ledger.AccountReference != f.vatAccount || ledger.Reservation == nil ||
		ledger.Reservation.State != state || ledger.Reservation.Amount != amount ||
		len(ledger.Reservation.Credits) != 1 ||
		ledger.Reservation.Credits[0].Amount != amount {
		t.Fatalf("refund ledger = %+v, want %s reservation of %s with one credit",
			ledger, state, amount)
	}
	if !ledger.JournalLock.Held || ledger.JournalLock.Request != f.lockRequest {
		t.Fatalf("refund ledger lock = %+v, want %s", ledger.JournalLock, f.lockRequest)
	}
	if state == jp11ActiveState && ledger.Payable != nil {
		t.Fatalf("active refund ledger raised payable = %+v", ledger.Payable)
	}
	return ledger
}

// jp11HoldAccountingReply records the reply as acknowledged before the
// dispatcher materializes it, so the harness controls when the reply is seen.
func jp11HoldAccountingReply(t *testing.T, a *app, eventID string) {
	t.Helper()
	now := a.clock.Now().UTC()
	_, err := a.accountingStore.Exec(t.Context(), `INSERT INTO accounting.event_delivery
		(destination,event_id,subject,revision,sequence,outbox_id,state,attempts,
		 acknowledged_at,created_at,updated_at)
		SELECT $2,event_id,subject,revision,sequence,id,'acknowledged',1,$3,$3,$3
		FROM accounting.outbox WHERE event_id=$1`, eventID, jp11AnswerDestination, now)
	if err != nil {
		t.Fatalf("hold accounting reply %s: %v", eventID, err)
	}
}

func jp11Dispatch(t *testing.T, a *app) {
	t.Helper()
	result, err := a.services.DispatchPass(t.Context())
	if err != nil {
		t.Fatalf("delivery pass: %v", err)
	}
	if result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("delivery result = %+v", result)
	}
}

func jp11RequireForbidden(t *testing.T, step string, resp httpResult, reason string) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, http.StatusForbidden)
	for _, issue := range problem.Errors {
		if issue.Reason == reason {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want reason %s", step, problem.Errors, reason)
}

func jp11Replace(template, name, value string) string {
	return strings.Replace(template, "{"+name+"}", value, 1)
}
