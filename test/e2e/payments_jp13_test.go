package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp13Label              = "paymentsjp13"
	jp13VAT                = "vat"
	jp13IncomeTax          = "income_tax"
	jp13C1Amount           = "12500.00"
	jp13C2Amount           = "300.50"
	jp13C3Amount           = "900.00"
	jp13TotalAmount        = "13700.50"
	jp13Day                = "2026-12-15"
	jp13ReturnDay          = "2026-12-25"
	jp13BankReason         = "AC04"
	jp13UnknownOutcome     = "mystery"
	jp13Evidence           = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	jp13Rationale          = "Evidence supports this refund."
	jp13ApprovedNote       = "The claim and destination are verified."
	jp13PayoutAccount      = "refunds"
	jp13StatusSettle3      = "STATUS-JP13-SETTLE-C3"
	jp13StatusStep1        = "STATUS-JP13-STEP-ONE"
	jp13StatusRepeat       = "STATUS-JP13-REPEAT-REJECT"
	jp13StepOpenClaim      = "open refund claim"
	jp13StepReadClaim      = "read refund claim"
	jp13StepVerify         = "record verification outcome"
	jp13StepRecommend      = "recommend refund claim"
	jp13StepDecide         = "approve refund claim"
	jp13StepStatus         = "load payout status file"
	jp13StepReadBatch      = "read payout batch"
	jp13StepPrepare        = "prepare payout batch"
	jp13StepRelease        = "release payout batch"
	jp13StepFunding        = "record refund funding"
	jp13StepOutcome        = "record payout outcome"
	jp13StepLift           = "lift payout account suspension"
	jp13StepBalance        = "read ledger balance"
	jp13StepInstructions   = "read payment instructions"
	jp13StatusSettled      = "ACSC"
	jp13StatusRejected     = "RJCT"
	jp13KindOrganisation   = "organisation"
	jp13KindIndividual     = "individual"
	jp13FieldAmount        = "amount"
	jp13FieldRationale     = "rationale"
	jp13FieldPayoutAccount = "payout_account_reference"
	jp13PathAccount        = "account"
	jp13PathClaim          = "claim"
	jp13RefundRecalled     = "refund_recalled"
	jp13RefundFailed       = "refund_failed"
	jp13SubmitStep         = "submit registration"
	jp13RegistrationsPath  = "/api/v1/registrations/"
	jp13ResolveStep        = "resolve name comparison"
)

type jp13Taxpayer struct {
	token      string
	taxpayer   string
	vatAccount string
	payoutRef  string
	claimRef   string
}

type jp13Fixture struct {
	a     *app
	t1    jp13Taxpayer
	t2    jp13Taxpayer
	t3    jp13Taxpayer
	batch string
}

func TestJP13RejectedAndRecalledPayoutsReturnToCredit(t *testing.T) {
	t.Parallel()
	f := jp13Setup(t)
	jp13StepOne(t, f)
	jp13StepTwo(t, f)
	jp13StepThree(t, f)
	jp13ReplayAlreadyReturned(t, f)
	jp13StepFour(t, f)
}

func jp13Setup(t *testing.T) *jp13Fixture {
	t.Helper()
	a := startSimulatedPayments(t, jp13Label, nil)
	f := &jp13Fixture{a: a}
	f.t1 = jp13RegisterTaxpayer(t, a, cast.Taxpayer.Token, jp13KindOrganisation, jp13C1Amount, "jp13-claim-1", true)
	f.t2 = jp13RegisterTaxpayer(t, a, testTokenApplicant2, jp13KindIndividual, jp13C2Amount, "jp13-claim-2", false)
	f.t3 = jp13RegisterTaxpayer(t, a, testTokenApplicant3, jp13KindIndividual, jp13C3Amount, "jp13-claim-3", false)
	jp13ReleaseBatch(t, f)
	jp13LoadStatus(t, f, jp13StatusSettle3, "2026-12-15T12:01:00Z", []paymentFileLine{
		{Reference: f.t3.claimRef, AmountMinor: 90000, Status: jp13StatusSettled, ValueOn: jp13Day},
	})
	drainPaymentsDelivery(t, a)
	jp13AssertInstruction(t, f, f.t3.claimRef, "settled")
	jp13AssertClaimState(t, f, f.t3.claimRef, paymentsmodule.RefundClaimStatePaid)
	return f
}

func jp13RegisterTaxpayer(t *testing.T, a *app, token, kind, amount, claimKey string,
	withIncome bool,
) jp13Taxpayer {
	t.Helper()
	setup := registrationSetup{Kind: kind, Applicant: token}
	if kind == jp13KindIndividual {
		setup.Profile = jp13IndividualProfile(token)
	}
	fx := jp13RegisteredWithVAT(t, a, setup, jp13Suffix(token) == "3")
	drainPaymentsDelivery(t, a)
	party := a1sNewParty(t, a, fx, token)
	if withIncome {
		income := a1sActivateType(party, a1sIncomeTax, "income_annual")
		drainPaymentsDelivery(t, a)
		if income.accountRef() == "" || income.accountRef() == party.vat.accountRef() {
			t.Fatalf("T1 accounts = vat %s income %s, want two accounts",
				party.vat.accountRef(), income.accountRef())
		}
	}
	recordClosurePayoutBy(t, a, party.taxpayerRef, "PAYOUT00000"+jp13Suffix(token),
		paymentsmodule.PayoutAccountStateVerified, token)
	payoutRef := jp13VerifiedPayout(t, a, party.taxpayerRef, token)
	jp13GrantCredit(t, a, party.vat.reference, amount, token)
	claimRef := jp13ApproveClaim(t, a, party.vat.accountRef(), payoutRef, amount, token, claimKey)
	return jp13Taxpayer{
		token: token, taxpayer: party.taxpayerRef,
		vatAccount: party.vat.accountRef(), payoutRef: payoutRef, claimRef: claimRef,
	}
}

func jp13RegisteredWithVAT(t *testing.T, a *app, setup registrationSetup,
	resolveDuplicate bool,
) approvedTaxpayer {
	t.Helper()
	if !resolveDuplicate {
		return registerTaxpayerWithVAT(t, a, setup)
	}
	setup = setupDefaults(setup)
	body, err := draftBody(setup.Kind, "full", setup.Profile)
	if err != nil {
		t.Fatalf("encode registration draft: %v", err)
	}
	created := journeyCall(t, a, "create registration draft", http.MethodPost,
		"/api/v1/parties/drafts", setup.Applicant, body)
	draft := journeyDecodeResponse[draftResponse](t, "create registration draft",
		created, http.StatusCreated)
	attachTurnoverProof(t, a, setup, draft.Reference)
	submitted := journeyCall(t, a, jp13SubmitStep, http.MethodPost,
		jp13RegistrationsPath+draft.Reference+"/submit", setup.Applicant,
		journeyBody(t, jp13SubmitStep, map[string]any{"revision": draft.Revision}))
	journeyStatus(t, jp13SubmitStep, submitted, http.StatusOK)
	pending := journeyDecodeResponse[applicationResponse](t, jp13SubmitStep,
		submitted, http.StatusOK)
	if pending.State == "held" {
		view := journeyDecodeResponse[journeyApplication](t, "read held registration",
			journeyCall(t, a, "read held registration", http.MethodGet,
				jp13RegistrationsPath+draft.Reference, testTokenCheckerA, ""),
			http.StatusOK)
		candidate := journeyFindCandidate(t, view.Candidates, "name_equal")
		resolved := journeyCall(t, a, jp13ResolveStep, http.MethodPost,
			jp13RegistrationsPath+draft.Reference+"/candidates/"+
				candidate.CandidateReference+"/resolve", testTokenCheckerA2,
			journeyBody(t, jp13ResolveStep, map[string]any{
				"revision": view.Revision, "resolution": "distinct",
				"reason": "Different person with a different identity document.",
			}))
		journeyStatus(t, jp13ResolveStep, resolved, http.StatusOK)
		pending.State = "submitted"
	}
	if pending.State != "submitted" {
		t.Fatalf("submitted registration = %+v, want submitted", pending)
	}
	approved := journeyCall(t, a, "approve registration", http.MethodPost,
		jp13RegistrationsPath+draft.Reference+"/approve", setup.Checker,
		mustApprove(pending.Revision))
	completed := journeyDecodeResponse[applicationResponse](t, "approve registration",
		approved, http.StatusOK)
	if completed.State != "completed" || completed.Taxpayer == nil {
		t.Fatalf("approved registration = %+v", completed)
	}
	fx := approvedTaxpayer{
		Application: completed, Reference: completed.Reference,
		Party: completed.Party, TIN: completed.Taxpayer.TIN,
	}
	fx.VAT = activateVAT(t, a, fx, setup.Applicant, setup.Checker)
	return fx
}

func jp13IndividualProfile(token string) map[string]any {
	profile := validIndividualProfile()
	if jp13Suffix(token) == "3" {
		profile["identity"] = map[string]any{
			"document_kind": "passport", "issuing_country": "AWAY",
			"document_number": "AB123456", "document_expiry": "2028-01-01",
		}
		profile["bank_reference"] = "BANKU0000012"
		profile["contact"] = map[string]any{
			"email": "third@example.test", "phone": "+19876543",
		}
		profile["addresses"] = []any{map[string]any{
			"use": "physical", "first_line": "2 Other Road", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}}
		return profile
	}
	profile["contact"] = map[string]any{
		"email": "second@example.test", "phone": "+12345679",
	}
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "3 North Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	return profile
}

func jp13Suffix(token string) string {
	return token[strings.LastIndex(token, "-")+1:]
}

func jp13VerifiedPayout(t *testing.T, a *app, taxpayer, token string) string {
	t.Helper()
	path := jp13Replace(paymentsmodule.TaxpayerPayoutAccountsPath, "taxpayer_reference", taxpayer)
	accounts := journeyDecodeResponse[[]paymentsmodule.PayoutAccount](t, "list payout accounts",
		journeyCall(t, a, "list payout accounts", http.MethodGet, path, token, ""),
		http.StatusOK)
	for _, account := range accounts {
		if account.State == paymentsmodule.PayoutAccountStateVerified {
			return account.Reference
		}
	}
	t.Fatalf("verified payout accounts = %+v, want one", accounts)
	return ""
}

func jp13GrantCredit(t *testing.T, a *app, registration, amount, token string) {
	t.Helper()
	sendPaymentsMessage(t, a, "jp13-credit-"+token, paymentMessage("payment_cleared", map[string]any{
		"payment_reference": "PAY-JP13-" + token, jp13FieldAmount: amount,
		"currency": a.pack.Currency, "value_date": jp13Day,
		"channel": "bank_transfer", "bank_account": "collections",
		"target": map[string]any{"registration_reference": registration, "tax_type": jp13VAT},
	}))
	drainPaymentsDelivery(t, a)
}

func jp13ApproveClaim(t *testing.T, a *app, account, payout, amount, token, key string) string {
	t.Helper()
	step := jp13StepOpenClaim + " " + token
	path := jp13Replace(paymentsmodule.RefundClaimsPath, jp13PathAccount, account)
	body := journeyBody(t, step, map[string]any{
		jp13FieldAmount: amount, jp13FieldPayoutAccount: payout,
	})
	resp, err := a.do(t.Context(), http.MethodPost, path, token, body, key)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	opened := journeyDecodeResponse[paymentsmodule.RefundClaim](t, step, resp, http.StatusCreated)
	if opened.Reference == "" || opened.Amount != amount || opened.PayoutAccountReference != payout {
		t.Fatalf("opened claim = %+v, want %s to %s", opened, amount, payout)
	}
	drainPaymentsDelivery(t, a)
	claim := jp13ReadClaim(t, a, opened.Reference)
	needRecommend := true
	switch claim.State {
	case "verifying":
		claim = jp13VerifyClaim(t, a, claim.Reference)
		needRecommend = false
	case "approved":
		needRecommend = false
	case "awaiting_funding":
		return claim.Reference
	case "reserved", "pending_approval":
	default:
		t.Fatalf("claim %s after reservation = %+v", opened.Reference, claim)
	}
	if needRecommend {
		claim = jp13RecommendClaim(t, a, claim.Reference)
	}
	if claim.State == "pending_approval" {
		claim = jp13DecideClaim(t, a, claim.Reference)
	}
	if claim.State != "approved" {
		t.Fatalf("claim %s before funding = %+v, want approved", claim.Reference, claim)
	}
	drainPaymentsDelivery(t, a)
	claim = jp13ReadClaim(t, a, claim.Reference)
	if claim.State != "awaiting_funding" {
		t.Fatalf("claim %s after ledger answer = %+v, want awaiting_funding", claim.Reference, claim)
	}
	return claim.Reference
}

func jp13ReadClaim(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp13Replace(paymentsmodule.RefundClaimPath, jp13PathClaim, reference)
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp13StepReadClaim,
		journeyCall(t, a, jp13StepReadClaim, http.MethodGet, path, cast.RefundOfficer.Token, ""),
		http.StatusOK)
}

func jp13VerifyClaim(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp13Replace(paymentsmodule.RefundClaimVerificationOutcomePath, jp13PathClaim, reference)
	body := journeyBody(t, jp13StepVerify, map[string]any{
		"recommendation":  paymentsmodule.RefundRecommendationApprove,
		"evidence_sha256": jp13Evidence, jp13FieldRationale: jp13Rationale,
	})
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp13StepVerify,
		journeyCall(t, a, jp13StepVerify, http.MethodPost, path, cast.RefundOfficer.Token, body),
		http.StatusOK)
}

func jp13RecommendClaim(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp13Replace(paymentsmodule.RefundClaimRecommendationPath, jp13PathClaim, reference)
	body := journeyBody(t, jp13StepRecommend, map[string]any{jp13FieldRationale: jp13ApprovedNote})
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp13StepRecommend,
		journeyCall(t, a, jp13StepRecommend, http.MethodPost, path, cast.RefundOfficer.Token, body),
		http.StatusOK)
}

func jp13DecideClaim(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp13Replace(paymentsmodule.RefundClaimDecisionPath, jp13PathClaim, reference)
	body := journeyBody(t, jp13StepDecide, map[string]any{
		"decision": paymentsmodule.RefundDecisionApprove, jp13FieldRationale: jp13ApprovedNote,
	})
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp13StepDecide,
		journeyCall(t, a, jp13StepDecide, http.MethodPost, path, cast.RefundApprover.Token, body),
		http.StatusOK)
}

func jp13ReleaseBatch(t *testing.T, f *jp13Fixture) {
	t.Helper()
	claims := []string{f.t1.claimRef, f.t2.claimRef, f.t3.claimRef}
	f.batch = jp13ReleaseClaims(t, f.a, claims, jp13TotalAmount)
}

// jp13ReleaseClaims funds the claims with the treasury officer, prepares one
// payout batch for them and has the second treasury officer sign it, after the
// first refuses to sign their own batch. It returns the batch reference.
func jp13ReleaseClaims(t *testing.T, a *app, claims []string, total string) string {
	t.Helper()
	funding := journeyDecodeResponse[paymentsmodule.RefundFunding](t, jp13StepFunding,
		journeyCall(t, a, jp13StepFunding, http.MethodPost, paymentsmodule.RefundFundingsPath,
			cast.TreasuryOfficer.Token, journeyBody(t, jp13StepFunding, map[string]any{
				"claims": claims, "total": total,
			})), http.StatusCreated)
	if funding.Total != total || len(funding.Claims) != len(claims) {
		t.Fatalf("refund funding = %+v, want %d claims totalling %s", funding, len(claims), total)
	}
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp13StepPrepare,
		journeyCall(t, a, jp13StepPrepare, http.MethodPost, paymentsmodule.PayoutBatchesPath,
			cast.TreasuryOfficer.Token, journeyBody(t, jp13StepPrepare, map[string]any{
				"claims": claims,
			})), http.StatusCreated)
	if batch.State != paymentsmodule.PayoutBatchStatePrepared || batch.InstructionCount != len(claims) ||
		batch.Total != total || batch.ControlSum != total {
		t.Fatalf("prepared batch = %+v, want %d instructions totalling %s", batch, len(claims), total)
	}
	if len(batch.Instructions) != len(claims) {
		t.Fatalf("prepared instructions = %+v, want %d", batch.Instructions, len(claims))
	}
	for _, instruction := range batch.Instructions {
		if instruction.State != paymentsmodule.PayoutInstructionStateQueued ||
			instruction.EndToEndID != instruction.ClaimReference {
			t.Fatalf("prepared instruction = %+v", instruction)
		}
	}
	signature := jp13Replace(paymentsmodule.PayoutBatchSignaturePath, "batch", batch.Reference)
	self := journeyCall(t, a, jp13StepRelease, http.MethodPost, signature,
		cast.TreasuryOfficer.Token, "")
	problem := journeyProblemResponse(t, jp13StepRelease, self, http.StatusForbidden)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != "preparer_is_releaser" ||
		problem.Errors[0].Pointer != "/released_by" {
		t.Fatalf("self release problem = %+v, want preparer_is_releaser at /released_by", problem.Errors)
	}
	released := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp13StepRelease,
		journeyCall(t, a, jp13StepRelease, http.MethodPost, signature,
			cast.TreasuryOfficer2.Token, ""), http.StatusOK)
	if released.State != paymentsmodule.PayoutBatchStateReleased ||
		string(released.ReleasedBy) != "principal-"+cast.TreasuryOfficer2.Token {
		t.Fatalf("released batch = %+v, want released by the second treasury officer", released)
	}
	return batch.Reference
}

func jp13LoadStatus(t *testing.T, f *jp13Fixture, messageID, createdOn string,
	lines []paymentFileLine,
) paymentsmodule.PayoutStatusFile {
	t.Helper()
	status := pain002Status(f.a.pack, pain002Spec{
		MessageID: messageID, CreatedOn: createdOn,
		OriginalMessageID: f.batch, Lines: lines,
	})
	return journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, jp13StepStatus,
		journeyCall(t, f.a, jp13StepStatus, http.MethodPost,
			paymentsmodule.PayoutStatusFilesPath, cast.TreasuryOfficer.Token, string(status)),
		http.StatusCreated)
}

func jp13StepOne(t *testing.T, f *jp13Fixture) {
	t.Helper()
	loaded := jp13LoadStatus(t, f, jp13StatusStep1, "2026-12-15T12:05:00Z", []paymentFileLine{
		{Reference: f.t1.claimRef, AmountMinor: 1250000, Status: jp13StatusRejected,
			Reason: jp13BankReason, ValueOn: jp13Day},
		{Reference: f.t2.claimRef, AmountMinor: 30050, Status: jp13StatusSettled, ValueOn: jp13Day},
	})
	if !loaded.Applied || loaded.BatchReference != f.batch {
		t.Fatalf("step one status file = %+v", loaded)
	}
	drainPaymentsDelivery(t, f.a)
	jp13AssertInstruction(t, f, f.t1.claimRef, "failed")
	jp13AssertClaimState(t, f, f.t1.claimRef, paymentsmodule.RefundClaimStateReturned)
	jp13AssertClaimState(t, f, f.t2.claimRef, paymentsmodule.RefundClaimStatePaid)
	jp13AssertSuspended(t, f, f.t1, jp13BankReason)
	jp13AssertReturnedNotice(t, f, f.t1, f.t1.claimRef, jp13C1Amount, jp13BankReason)
	jp13AssertInstructionCount(t, f, jp13RefundFailed, f.t1.claimRef)
	jp13AssertReturnedLedger(t, f, f.t1, jp13C1Amount, jp13C1Amount)
	jp13ReplayRejection(t, f)
	jp13AssertStepOneRefusals(t, f)
}

func jp13AssertInstruction(t *testing.T, f *jp13Fixture, claim, want string) {
	t.Helper()
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp13StepReadBatch,
		journeyCall(t, f.a, jp13StepReadBatch, http.MethodGet,
			jp13Replace(paymentsmodule.PayoutBatchPath, "batch", f.batch),
			cast.TreasuryOfficer.Token, ""), http.StatusOK)
	for _, instruction := range batch.Instructions {
		if instruction.ClaimReference == claim {
			if instruction.State != want {
				t.Fatalf("payout instruction for %s = %+v, want %s", claim, instruction, want)
			}
			return
		}
	}
	t.Fatalf("payout batch has no instruction for %s: %+v", claim, batch.Instructions)
}

func jp13AssertClaimState(t *testing.T, f *jp13Fixture, claim, want string) {
	t.Helper()
	read := jp13ReadClaim(t, f.a, claim)
	if read.State != want {
		t.Fatalf("claim %s state = %q, want %q: %+v", claim, read.State, want, read)
	}
}

func jp13AssertSuspended(t *testing.T, f *jp13Fixture, who jp13Taxpayer, reason string) {
	t.Helper()
	account := journeyDecodeResponse[paymentsmodule.PayoutAccount](t, "read payout account",
		journeyCall(t, f.a, "read payout account", http.MethodGet,
			jp13Replace(paymentsmodule.PayoutAccountPath, jp13PathAccount, who.payoutRef),
			who.token, ""), http.StatusOK)
	if account.State != paymentsmodule.PayoutAccountStateSuspended {
		t.Fatalf("payout account = %+v, want suspended", account)
	}
	historyReason := readJSONString(t, f.a.services.PaymentsStore,
		`SELECT reason FROM core.history_record WHERE target=$1 AND action=$2
		 ORDER BY id DESC LIMIT 1`, who.payoutRef, paymentsmodule.PayoutAccountSuspendedAction)
	if historyReason != reason {
		t.Fatalf("suspension reason = %q, want %q", historyReason, reason)
	}
}

func jp13AssertReturnedNotice(t *testing.T, f *jp13Fixture, who jp13Taxpayer,
	claim, amount, reason string,
) {
	t.Helper()
	raw := readJSONString(t, f.a.services.PaymentsStore,
		`SELECT data::text FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentsmodule.RefundReturnedNotifiedType, claim)
	if raw == "" {
		t.Fatalf("no refund_returned_notified for %s", claim)
	}
	count := readJSONCount(t, f.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentsmodule.RefundReturnedNotifiedType, claim)
	if count != 1 {
		t.Fatalf("refund_returned_notified count for %s = %d, want 1", claim, count)
	}
	var notice paymentsmodule.RefundReturnedNotified
	journeyDecode(t, "returned notice", httpResult{Status: http.StatusOK, Body: []byte(raw)}, &notice)
	if notice.ClaimReference != claim || notice.RefundReference != claim ||
		notice.PayoutAccountReference != who.payoutRef || notice.Amount != amount ||
		notice.Reason != reason || notice.TaxpayerReference != who.taxpayer ||
		notice.SchemaID != paymentsmodule.SchemaRefundReturnedNotified || notice.SchemaVersion != 1 {
		t.Fatalf("returned notice = %+v", notice)
	}
}

func jp13AssertInstructionCount(t *testing.T, f *jp13Fixture, message, reference string) {
	t.Helper()
	got := readJSONCount(t, f.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.instruction WHERE message=$1 AND reference=$2`,
		message, reference)
	if got != 1 {
		t.Fatalf("%s instructions for %s = %d, want 1", message, reference, got)
	}
}

func jp13AssertReturnedLedger(t *testing.T, f *jp13Fixture, who jp13Taxpayer,
	amount, available string,
) {
	t.Helper()
	ledger := refundLedger(t, f.a, who.claimRef)
	if ledger.RefundReference != who.claimRef || ledger.Reservation == nil ||
		ledger.Reservation.Amount != amount {
		t.Fatalf("refund ledger %s = %+v, want reservation %s", who.claimRef, ledger, amount)
	}
	if ledger.Payable != nil && ledger.Payable.State != "returned" {
		t.Fatalf("refund ledger %s payable = %+v, want returned or none", who.claimRef, ledger.Payable)
	}
	balance, account := jp13LedgerAccount(t, f, who)
	if account.AvailableCredit != available || account.ReservedCredit != "0.00" ||
		balance.JournalLockHeld {
		t.Fatalf("ledger after return of %s = %+v account=%+v, want available %s and no lock",
			who.claimRef, balance, account, available)
	}
}

func jp13LedgerAccount(t *testing.T, f *jp13Fixture, who jp13Taxpayer) (
	accounting.ConsolidatedBalance, accounting.BalanceSnapshot,
) {
	t.Helper()
	path := jp13Replace(accounting.AccountBalancePath, "taxpayer_reference", who.taxpayer)
	balance := journeyDecodeResponse[accounting.ConsolidatedBalance](t, jp13StepBalance,
		journeyCall(t, f.a, jp13StepBalance, http.MethodGet, path,
			cast.LedgerMaker.Token, ""), http.StatusOK)
	for _, account := range balance.Accounts {
		if account.Reference == who.vatAccount {
			return balance, account
		}
	}
	t.Fatalf("balance names no account %s: %+v", who.vatAccount, balance.Accounts)
	return accounting.ConsolidatedBalance{}, accounting.BalanceSnapshot{}
}

func jp13ReplayRejection(t *testing.T, f *jp13Fixture) {
	t.Helper()
	repeat := jp13LoadStatus(t, f, jp13StatusRepeat, "2026-12-15T12:06:00Z", []paymentFileLine{
		{Reference: f.t1.claimRef, AmountMinor: 1250000, Status: jp13StatusRejected,
			Reason: jp13BankReason, ValueOn: jp13Day},
	})
	if repeat.Applied {
		t.Fatalf("repeated rejection status = %+v, want ignored", repeat)
	}
	eventID := "instruction:refund_failed:" + f.t1.claimRef
	redeliverOutboxEvent(t, f.a, f.a.services.PaymentsStore,
		"payments.event_delivery", eventID)
	drainPaymentsDelivery(t, f.a)
	jp13AssertInstructionCount(t, f, jp13RefundFailed, f.t1.claimRef)
	jp13AssertReturnedNotice(t, f, f.t1, f.t1.claimRef, jp13C1Amount, jp13BankReason)
}

func jp13AssertStepOneRefusals(t *testing.T, f *jp13Fixture) {
	t.Helper()
	path := jp13Replace(paymentsmodule.RefundClaimsPath, jp13PathAccount, f.t1.vatAccount)
	body := journeyBody(t, "suspended claim", map[string]any{
		jp13FieldAmount: jp13C1Amount, jp13FieldPayoutAccount: f.t1.payoutRef,
	})
	resp, err := f.a.do(t.Context(), http.MethodPost, path, f.t1.token,
		body, "jp13-claim-suspended")
	if err != nil {
		t.Fatalf("claim to suspended account: %v", err)
	}
	journeyConflict(t, "claim to suspended account", resp,
		"/payout_account_reference", "account_suspended")
	jp13RefuseOutcome(t, f, f.t2.claimRef, "failed", http.StatusConflict,
		"/state", "payout_already_settled")
	jp13AssertUnknownOutcome(t, f, f.t3.claimRef)
}

func jp13RefuseOutcome(t *testing.T, f *jp13Fixture, instruction, outcome string,
	status int, pointer, reason string,
) {
	t.Helper()
	step := "refused payout outcome " + outcome
	path := jp13Replace(paymentsmodule.PayoutInstructionOutcomePath, "instruction", instruction)
	resp := journeyCall(t, f.a, step, http.MethodPost, path, cast.TreasuryOfficer.Token,
		journeyBody(t, step, map[string]any{"outcome": outcome}))
	if status == http.StatusUnprocessableEntity {
		journeyAssertIssue(t, step, resp, pointer, reason, "")
		return
	}
	journeyConflict(t, step, resp, pointer, reason)
}

func jp13AssertUnknownOutcome(t *testing.T, f *jp13Fixture, instruction string) {
	t.Helper()
	jp13RefuseOutcome(t, f, instruction, jp13UnknownOutcome,
		http.StatusUnprocessableEntity, "/outcome", "outcome_unknown")
}

func jp13StepTwo(t *testing.T, f *jp13Fixture) {
	t.Helper()
	f.a.clock.Set(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	statement := jp13ReturnStatement(f.t2.claimRef, jp13ReturnDay, 30050, jp13BankReason)
	loaded := loadBankFile(t, f.a, cast.TreasuryOfficer.Token, jp13PayoutAccount, statement)
	if len(loaded.Lines) != 1 || loaded.Lines[0].Amount != "-300.50" {
		t.Fatalf("loaded return statement = %+v", loaded)
	}
	drainPaymentsDelivery(t, f.a)
	jp13AssertInstruction(t, f, f.t2.claimRef, "recalled")
	jp13AssertClaimState(t, f, f.t2.claimRef, paymentsmodule.RefundClaimStateReturned)
	jp13AssertInstructionCount(t, f, jp13RefundRecalled, f.t2.claimRef)
	jp13AssertReturnedNotice(t, f, f.t2, f.t2.claimRef, jp13C2Amount, jp13BankReason)
	jp13AssertReturnedLedger(t, f, f.t2, jp13C2Amount, jp13C2Amount)
}

func jp13ReturnStatement(claim, day string, minor int64, reason string) []byte {
	value := jp13MT940Amount(minor)
	opening := jp13MT940Amount(100000)
	closing := jp13MT940Amount(100000 - minor)
	valueDay := strings.ReplaceAll(day, "-", "")[2:]
	info := "/REMI/Returned payout/RTRN/" + reason + "/EREF/" + claim + "/"
	return []byte(":20:JP13-RETURN-C2\n" +
		":25:XX00EXAMPLE0000000000\n" +
		":28C:1/1\n" +
		":60F:C" + valueDay + "EXA" + opening + "\n" +
		":61:" + valueDay + "1225D" + value + "NRTIRET-JP13-1//RET-JP13-1\n" +
		":86:" + info + "\n" +
		":62F:C" + valueDay + "EXA" + closing + "\n-\n")
}

func jp13MT940Amount(minor int64) string {
	return fmt.Sprintf("%d,%02d", minor/100, minor%100)
}

func jp13StepThree(t *testing.T, f *jp13Fixture) {
	t.Helper()
	path := jp13Replace(paymentsmodule.PayoutInstructionOutcomePath, "instruction", f.t3.claimRef)
	resp := journeyCall(t, f.a, jp13StepOutcome, http.MethodPost, path,
		cast.TreasuryOfficer.Token, journeyBody(t, jp13StepOutcome, map[string]any{
			"outcome": paymentsmodule.PayoutOutcomeUnclaimed, "reason": "unclaimed",
		}))
	instruction := journeyDecodeResponse[paymentsmodule.PayoutInstruction](t, jp13StepOutcome,
		resp, http.StatusOK)
	if instruction.State != paymentsmodule.PayoutInstructionStateUnclaimed ||
		instruction.ClaimReference != f.t3.claimRef {
		t.Fatalf("unclaimed outcome = %+v", instruction)
	}
	drainPaymentsDelivery(t, f.a)
	jp13AssertClaimState(t, f, f.t3.claimRef, paymentsmodule.RefundClaimStateReturned)
	jp13AssertInstructionCount(t, f, jp13RefundRecalled, f.t3.claimRef)
	jp13AssertReturnedNotice(t, f, f.t3, f.t3.claimRef, jp13C3Amount, "unclaimed")
	jp13AssertReturnedLedger(t, f, f.t3, jp13C3Amount, jp13C3Amount)
}

func jp13ReplayAlreadyReturned(t *testing.T, f *jp13Fixture) {
	t.Helper()
	sendPaymentsMessage(t, f.a, "jp13-replay-recalled", paymentMessage(jp13RefundRecalled,
		map[string]any{"refund_reference": f.t2.claimRef}))
	drainPaymentsDelivery(t, f.a)
	got := readJSONCount(t, f.a.accountingStore,
		`SELECT count(*) FROM accounting.outbox WHERE data->>'message'='refund_recalled'
		 AND data->>'reference'=$1 AND data->>'reason'='refund_already_returned'`, f.t2.claimRef)
	if got != 1 {
		t.Fatalf("refund_already_returned refusals for %s = %d, want 1", f.t2.claimRef, got)
	}
	instructions := journeyDecodeResponse[[]paymentsmodule.Instruction](t, jp13StepInstructions,
		journeyCall(t, f.a, jp13StepInstructions, http.MethodGet,
			paymentsmodule.InstructionsPath+"?state=answered", cast.RefundOfficer.Token, ""),
		http.StatusOK)
	answered := false
	for _, instruction := range instructions {
		if instruction.Message == jp13RefundRecalled && instruction.Reference == f.t2.claimRef &&
			instruction.State == paymentsmodule.InstructionStateAnswered {
			answered = true
		}
	}
	if !answered {
		t.Fatalf("refund_recalled for %s is not marked answered: %+v", f.t2.claimRef, instructions)
	}
	job := paymentsmodule.InstructionAnswerAlert{Store: f.a.services.PaymentsStore,
		Pack: f.a.pack, Clock: f.a.clock}
	if err := job.RunDaily(t.Context(), "jp13-alert"); err != nil {
		t.Fatalf("run instruction answer alert: %v", err)
	}
	alerts := readJSONCount(t, f.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.instruction WHERE message IN ($1,$2) AND alerted_at IS NOT NULL`,
		jp13RefundFailed, jp13RefundRecalled)
	if alerts != 0 {
		t.Fatalf("alerted return instructions = %d, want none", alerts)
	}
}

func jp13StepFour(t *testing.T, f *jp13Fixture) {
	t.Helper()
	account := jp13LiftSuspension(t, f, cast.PaymentsOfficer.Token)
	if account.State != paymentsmodule.PayoutAccountStateVerified {
		t.Fatalf("payout account after lift = %+v, want verified", account)
	}
	path := jp13Replace(paymentsmodule.RefundClaimsPath, jp13PathAccount, f.t1.vatAccount)
	resp, err := f.a.do(t.Context(), http.MethodPost, path, f.t1.token,
		journeyBody(t, "new claim after lift", map[string]any{
			jp13FieldAmount: jp13C1Amount, jp13FieldPayoutAccount: f.t1.payoutRef,
		}), "jp13-claim-after-lift")
	if err != nil {
		t.Fatalf("open claim after lift: %v", err)
	}
	claim := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "new claim after lift",
		resp, http.StatusCreated)
	if claim.Reference == f.t1.claimRef || claim.Amount != jp13C1Amount ||
		claim.PayoutAccountReference != f.t1.payoutRef {
		t.Fatalf("new claim = %+v, want %s to the lifted account", claim, jp13C1Amount)
	}
	drainPaymentsDelivery(t, f.a)
	credits := journeyDecodeResponse[[]accounting.CreditSummary](t, "account credits",
		journeyCall(t, f.a, "account credits", http.MethodGet,
			jp13Replace(accounting.AccountCreditsPath, jp13PathAccount, f.t1.vatAccount),
			cast.LedgerMaker.Token, ""), http.StatusOK)
	returnedCredit := ""
	for _, credit := range credits {
		if credit.Unspent == jp13C1Amount {
			returnedCredit = credit.CreditReference
		}
	}
	ledger := refundLedger(t, f.a, claim.Reference)
	if ledger.Reservation == nil || ledger.Reservation.Amount != jp13C1Amount ||
		len(ledger.Reservation.Credits) != 1 ||
		ledger.Reservation.Credits[0].CreditReference != returnedCredit || returnedCredit == "" {
		t.Fatalf("new claim ledger = %+v, returned credit %q, want reservation naming C1's credit",
			ledger, returnedCredit)
	}
}

func jp13LiftSuspension(t *testing.T, f *jp13Fixture, token string) paymentsmodule.PayoutAccount {
	t.Helper()
	path := jp13Replace(paymentsmodule.PayoutAccountSuspensionLiftPath, jp13PathAccount, f.t1.payoutRef)
	return journeyDecodeResponse[paymentsmodule.PayoutAccount](t, jp13StepLift,
		journeyCall(t, f.a, jp13StepLift, http.MethodPost, path, token, ""), http.StatusOK)
}

func jp13Replace(template, name, value string) string {
	return strings.Replace(template, "{"+name+"}", value, 1)
}
