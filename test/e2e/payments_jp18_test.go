package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp18Label          = "paymentsjp18"
	jp18VAT            = "vat"
	jp18Income         = "income_tax"
	jp18ClaimDay       = "2027-07-15"
	jp18AmountTwoHund  = "200.00"
	jp18AmountFifty    = "50.00"
	jp18AmountTen      = "10.00"
	jp18AmountThousand = "1000.00"
	jp18AmountBand     = "100.00"
	jp18BaselineClaims = 5
	jp18SurgeAdvance   = 30 * time.Minute

	jp18StateActive        = "active"
	jp18StateLiftRequested = "lift_requested"
	jp18StateLifted        = "lifted"
	jp18StatePending       = "pending_approval"
	jp18StateApproved      = "approved"
	jp18StateAwaitingFund  = "awaiting_funding"
	jp18StateQueued        = "queued"
	jp18StateWithdrawn     = "withdrawn"
	jp18StatePrepared      = "prepared"
	jp18StateReleased      = "released"
	jp18StateSent          = "sent"
	jp18StateRaised        = "raised"

	jp18ScopeTaxType    = "tax_type"
	jp18KindPause       = "pause"
	jp18KindTighten     = "tighten"
	jp18DecisionApprove = "approve"

	jp18RegistrationAccounts = "/api/v1/registrations/{registration_reference}/taxpayer-accounts"
	jp18StepAccounts         = "taxpayer accounts"
	jp18StepCloseEarlier     = "close earlier claim"
	jp18StepFund             = "fund queued refund"
	jp18StepOpenClaim        = "open refund claim"
	jp18StepPrepareBatch     = "prepare held payout batch"
	jp18StepRaiseBreaker     = "raise circuit breaker"
	jp18StepReadClaim        = "read refund claim"
	jp18StepWithdrawClaim    = "withdraw pending claim"
	jp18RaiseVATKey          = "jp18-raise-vat"
	jp18DecisionPointer      = "/lift"
	jp18TargetPointer        = "/target"
	jp18RolesPointer         = "/roles"
	jp18ClaimsPointer        = "/claims"
	jp18SurgeAlertCountSQL   = `SELECT count(*) FROM history_record
		WHERE target_kind='surge_alert' AND action='surge_alert_raised'`
	jp18SurgeTaxCountSQL = jp18SurgeAlertCountSQL + ` AND target LIKE 'surge:' || $1 || ':%'`
)

type jp18Party struct {
	owner              string
	taxpayerRef        string
	vatRegistration    string
	incomeRegistration string
	vatAccount         string
	incomeAccount      string
	payoutRef          string
	seedType           string
	seedClaim          string
}

type jp18PreparedBatch struct {
	claim string
	batch string
}

type jp18PartySpec struct {
	seedType string
	vat      bool
	income   bool
}

var jp18PartySpecs = []jp18PartySpec{
	{seedType: jp18VAT, vat: true, income: true},
	{seedType: jp18VAT, vat: true, income: true},
	{seedType: jp18VAT, vat: true, income: true},
	{seedType: jp18Income, income: true},
}

func jp18PackAdjust(pack *countrypack.Pack) {
	pack.Payments.Refunds.TaxTypes[jp18Income] = pack.Payments.Refunds.TaxTypes[jp18VAT]
	pack.Payments.SurgeWatch.BaselineClaims = jp18BaselineClaims
}

func TestJP18RaiseAndLiftTheCircuitBreaker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	jp18WriteEIDAssertions(t, dir)
	a := startSimulatedPaymentsWithEnv(t, jp18Label, jp18PackAdjust,
		map[string]string{"CIVICLEVY_EID_DIR": dir})
	parties := jp18Setup(t, a)
	prepared := jp18PrepareQueuedBatch(t, a, parties[0])
	vatBreaker := jp18RaiseVATBreaker(t, a, prepared)
	node := startAppWithClock(t, a.dbURL, jp18PackAdjust, deliveryStepped, a.environment, a.clock)
	jp18AssertPausedClaims(t, a, node, parties)
	jp18AssertTightenedIncome(t, a, parties[2], parties[1])
	jp18LiftAndApproveVAT(t, a, parties[2], vatBreaker)
	jp18ReleaseBatch(t, a, prepared)
	jp18RunSurgeWatch(t, a)
}

func jp18Setup(t *testing.T, a *app) []*jp18Party {
	t.Helper()
	parties := jp18RegisterParties(t, a)
	for _, party := range parties {
		if party.vatRegistration != "" {
			party.vatAccount = jp18AccountRef(t, a, party.vatRegistration)
		}
		if party.incomeRegistration != "" {
			party.incomeAccount = jp18AccountRef(t, a, party.incomeRegistration)
		}
		if party.vatAccount == party.incomeAccount &&
			party.vatAccount != "" && party.incomeAccount != "" {
			t.Fatalf("party %s shares account %q", party.taxpayerRef, party.vatAccount)
		}
	}
	a.clock.Set(time.Date(2027, 7, 15, 12, 0, 0, 0, time.UTC))
	jp18GrantCredits(t, a, parties)
	drainPaymentsDelivery(t, a)
	jp18SeedEarlierClaims(t, a, parties)
	return parties
}

func jp18RegisterParties(t *testing.T, a *app) []*jp18Party {
	t.Helper()
	parties := make([]*jp18Party, 0, len(jp18PartySpecs))
	for i, spec := range jp18PartySpecs {
		a.clock.Set(testInstant.Add(time.Duration(i+1) * time.Hour))
		fx := jp18RegisterParty(t, a, i)
		party := &jp18Party{
			owner: cast.Taxpayer.Token, taxpayerRef: fx.Application.TaxpayerRef, seedType: spec.seedType,
		}
		if spec.vat {
			party.vatRegistration = activateVAT(t, a, fx, cast.Taxpayer.Token, testTokenCheckerA).Reference
		}
		if spec.income {
			party.incomeRegistration = activateSuspensionJourneyType(t, a, fx, jp18Income, false).Reference
		}
		party.payoutRef = jp18VerifiedPayout(t, a, party.taxpayerRef, fmt.Sprintf("PAYOUT%06d", i+1))
		drainPaymentsDelivery(t, a)
		parties = append(parties, party)
	}
	return parties
}

func jp18RegisterParty(t *testing.T, a *app, index int) approvedTaxpayer {
	t.Helper()
	if index == 0 {
		return registerAndApproveTaxpayer(t, a, registrationSetup{
			Kind: "organisation", Applicant: cast.Taxpayer.Token,
		})
	}
	handle := fmt.Sprintf("jp18-t%d", index+1)
	if !jp18PartySpecs[index].vat {
		return registerApprovedEIDIndividual(t, a, cast.Taxpayer.Token, handle, jp18EIDProfile(index))
	}
	return filingRegisterEIDTaxpayer(t, a, cast.Taxpayer.Token, handle, jp18EIDProfile(index))
}

func jp18WriteEIDAssertions(t *testing.T, dir string) {
	t.Helper()
	for index := 1; index < len(jp18PartySpecs); index++ {
		writeEIDAssertion(t, dir, fmt.Sprintf("jp18-t%d", index+1), jp18EIDClaims(index))
	}
}

func jp18EIDClaims(index int) map[string]any {
	given := []string{"Blake", "Casey", "Drew"}[index-1]
	family := []string{"Bravo", "Charlie", "Delta"}[index-1]
	claims := eidClaims(fmt.Sprintf("%09d", 700000000+index), given, family, "1990-01-01")
	claims["principal"] = "principal-applicant-1"
	return claims
}

func jp18EIDProfile(index int) map[string]any {
	claims := jp18EIDClaims(index)
	return eidIndividualProfile(claims, map[string]any{
		"contact":        map[string]any{"email": fmt.Sprintf("jp18-%d@example.test", index+1)},
		"bank_reference": fmt.Sprintf("BANKU%07d", index),
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": "3 North Road", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
	})
}

func jp18VerifiedPayout(t *testing.T, a *app, taxpayer, identifier string) string {
	t.Helper()
	holder := readJSONString(t, a.store, `SELECT p.display_name FROM party p
		JOIN taxpayer t ON t.party=p.reference WHERE t.reference=$1`, taxpayer)
	created := j30Post(t, a, cast.Taxpayer.Token, paymentsmodule.PayoutAccountsPath,
		paymentsmodule.CreatePayoutAccountRequest{
			TaxpayerReference: taxpayer, AccountIdentifier: identifier,
			HolderName: holder, StepUpProof: "123456",
		})
	account := journeyDecodeResponse[paymentsmodule.PayoutAccount](t, "create payout account",
		created, http.StatusCreated)
	path := paymentsmodule.PayoutAccountsPath + "/" + account.Reference + "/verification"
	letter := paymentsmodule.PayoutAccountVerificationRequest{
		Method: "bank_letter", EvidenceSHA256: strings.Repeat("a", 64),
	}
	journeyStatus(t, "record bank letter", j30Post(t, a, "payments-maker", path, letter), http.StatusOK)
	letter.Decision = paymentsmodule.PayoutAccountStateVerified
	confirmed := journeyDecodeResponse[paymentsmodule.PayoutAccount](t, "confirm bank letter",
		j30Post(t, a, "payments-checker", path, letter), http.StatusOK)
	if confirmed.Reference != account.Reference || confirmed.State != paymentsmodule.PayoutAccountStateVerified {
		t.Fatalf("verified payout = %+v", confirmed)
	}
	return account.Reference
}

func jp18AccountRef(t *testing.T, a *app, registration string) string {
	t.Helper()
	path := strings.Replace(jp18RegistrationAccounts, "{registration_reference}", registration, 1)
	accounts := journeyDecodeResponse[[]struct {
		Reference string `json:"account_reference"`
	}](t, jp18StepAccounts, journeyCall(t, a, jp18StepAccounts, http.MethodGet,
		path, cast.Taxpayer.Token, ""), http.StatusOK)
	if len(accounts) != 1 || accounts[0].Reference == "" {
		t.Fatalf("registration %s accounts = %+v", registration, accounts)
	}
	return accounts[0].Reference
}

func jp18GrantCredits(t *testing.T, a *app, parties []*jp18Party) {
	t.Helper()
	counter := 0
	for i, party := range parties {
		for taxType, registration := range map[string]string{
			jp18VAT: party.vatRegistration, jp18Income: party.incomeRegistration,
		} {
			if registration == "" || (i == 0 && taxType == jp18Income) {
				continue
			}
			counter++
			sendPaymentsMessage(t, a, fmt.Sprintf("jp18-credit-%d", counter), paymentMessage("payment_cleared",
				map[string]any{
					"payment_reference": fmt.Sprintf("PAY-JP18-CREDIT-%d", counter),
					"amount":            jp18AmountThousand, "currency": a.pack.Currency,
					"value_date": jp18ClaimDay, "channel": "bank_transfer", "bank_account": "collections",
					"target": map[string]any{"registration_reference": registration, "tax_type": taxType},
				}))
		}
	}
}

func jp18SeedEarlierClaims(t *testing.T, a *app, parties []*jp18Party) {
	t.Helper()
	for _, party := range parties {
		party.seedClaim = jp18OpenClaim(t, a, party, party.seedType, jp18AmountTen).Reference
		path := strings.Replace(paymentsmodule.RefundClaimWithdrawalPath, "{claim}", party.seedClaim, 1)
		withdrawn := journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp18StepCloseEarlier,
			journeyCall(t, a, jp18StepCloseEarlier, http.MethodPost, path, party.owner, ""), http.StatusOK)
		if withdrawn.State != jp18StateWithdrawn {
			t.Fatalf("earlier claim after withdrawal = %+v, want withdrawn", withdrawn)
		}
	}
	drainPaymentsDelivery(t, a)
}

func jp18OpenClaim(t *testing.T, a *app, party *jp18Party, taxType, amount string) paymentsmodule.RefundClaim {
	t.Helper()
	account := party.vatAccount
	if taxType == jp18Income {
		account = party.incomeAccount
	}
	path := strings.Replace(paymentsmodule.RefundClaimsPath, "{account}", account, 1)
	body := journeyBody(t, jp18StepOpenClaim, map[string]any{
		"amount": amount, "payout_account_reference": party.payoutRef,
	})
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp18StepOpenClaim,
		journeyCall(t, a, jp18StepOpenClaim, http.MethodPost, path, party.owner, body),
		http.StatusCreated)
}

func jp18ReadClaim(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	path := strings.Replace(paymentsmodule.RefundClaimPath, "{claim}", reference, 1)
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp18StepReadClaim,
		journeyCall(t, a, jp18StepReadClaim, http.MethodGet, path, cast.RefundOfficer.Token, ""),
		http.StatusOK)
}

func jp18WithdrawClaim(t *testing.T, a *app, party *jp18Party, reference string) {
	t.Helper()
	path := strings.Replace(paymentsmodule.RefundClaimWithdrawalPath, "{claim}", reference, 1)
	withdrawn := journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp18StepWithdrawClaim,
		journeyCall(t, a, jp18StepWithdrawClaim, http.MethodPost, path, party.owner, ""), http.StatusOK)
	if withdrawn.State != jp18StateWithdrawn {
		t.Fatalf("pending claim after withdrawal = %+v, want withdrawn", withdrawn)
	}
}

func jp18PrepareQueuedBatch(t *testing.T, a *app, party *jp18Party) jp18PreparedBatch {
	t.Helper()
	opened := jp18OpenClaim(t, a, party, jp18VAT, jp18AmountTwoHund)
	drainPaymentsDelivery(t, a)
	claim := jp18AssertSystemApproved(t, a, opened.Reference)
	funding := journeyDecodeResponse[paymentsmodule.RefundFunding](t, jp18StepFund,
		journeyCall(t, a, jp18StepFund, http.MethodPost, paymentsmodule.RefundFundingsPath,
			cast.TreasuryOfficer.Token, journeyBody(t, jp18StepFund, map[string]any{
				"claims": []string{claim.Reference},
			})), http.StatusCreated)
	if funding.Total != jp18AmountTwoHund || len(funding.Claims) != 1 ||
		funding.Claims[0] != claim.Reference {
		t.Fatalf("funding = %+v", funding)
	}
	if queued := jp18ReadClaim(t, a, claim.Reference); queued.State != jp18StateQueued {
		t.Fatalf("funded claim = %+v, want queued", queued)
	}
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp18StepPrepareBatch,
		journeyCall(t, a, jp18StepPrepareBatch, http.MethodPost, paymentsmodule.PayoutBatchesPath,
			cast.TreasuryOfficer.Token, journeyBody(t, jp18StepPrepareBatch, map[string]any{
				"claims": []string{claim.Reference},
			})), http.StatusCreated)
	if batch.State != jp18StatePrepared || len(batch.Instructions) != 1 ||
		batch.Instructions[0].ClaimReference != claim.Reference ||
		batch.Instructions[0].State != jp18StateQueued {
		t.Fatalf("prepared payout batch = %+v", batch)
	}
	return jp18PreparedBatch{claim: claim.Reference, batch: batch.Reference}
}

func jp18AssertSystemApproved(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	claim := jp18ReadClaim(t, a, reference)
	if !claim.ApprovedBySystem || (claim.State != jp18StateApproved && claim.State != jp18StateAwaitingFund) {
		t.Fatalf("claim = %+v, want approved by system", claim)
	}
	ledger := refundLedger(t, a, reference)
	if ledger.Payable == nil || ledger.Payable.State != jp18StateRaised ||
		ledger.Payable.Amount != claim.Amount {
		t.Fatalf("ledger refund for %s = %+v, want raised payable %s", reference, ledger, claim.Amount)
	}
	return claim
}

func jp18RaiseVATBreaker(t *testing.T, a *app, prepared jp18PreparedBatch) string {
	t.Helper()
	body := paymentsmodule.CircuitBreakerRequest{
		Scope: jp18ScopeTaxType, Target: jp18VAT, Kind: jp18KindPause,
		Reason: "Review unexpected claim volume.",
	}
	first := jp18RaiseBreaker(t, a, cast.Commissioner.Token, jp18RaiseVATKey, body)
	if first.Reference == "" || first.State != jp18StateActive || first.RaisedBy != "principal-commissioner-a" {
		t.Fatalf("raised VAT breaker = %+v", first)
	}
	replay := jp18RaiseBreaker(t, a, cast.Commissioner.Token, jp18RaiseVATKey, body)
	if replay.Reference != first.Reference || replay.State != jp18StateActive {
		t.Fatalf("replayed VAT breaker = %+v, want %s", replay, first.Reference)
	}
	breakers := jp18ListBreakers(t, a)
	if len(breakers) != 1 || breakers[0].Reference != first.Reference {
		t.Fatalf("breakers after replay = %+v, want one", breakers)
	}
	duplicate := journeyCall(t, a, "raise second VAT breaker", http.MethodPost,
		paymentsmodule.RefundCircuitBreakersPath, cast.Commissioner.Token, journeyBody(t, "raise second VAT breaker", body))
	journeyRequireProblemIssue(t, "raise second VAT breaker", duplicate, http.StatusConflict,
		jp18TargetPointer, string(domain.ReasonBreakerActive))
	refused := journeyCall(t, a, "refund officer raises breaker", http.MethodPost,
		paymentsmodule.RefundCircuitBreakersPath, cast.RefundOfficer.Token, journeyBody(t, "refund officer raises breaker", body))
	journeyRequireProblemIssue(t, "refund officer raises breaker", refused, http.StatusForbidden,
		jp18RolesPointer, string(domain.ReasonRoleMissing))
	jp18AssertReleaseHeld(t, a, prepared)
	return first.Reference
}

func jp18RaiseBreaker(t *testing.T, a *app, token, key string,
	body paymentsmodule.CircuitBreakerRequest,
) paymentsmodule.CircuitBreaker {
	t.Helper()
	resp, err := a.do(t.Context(), http.MethodPost, paymentsmodule.RefundCircuitBreakersPath,
		token, journeyBody(t, jp18StepRaiseBreaker, body), key)
	if err != nil {
		t.Fatalf("raise circuit breaker: %v", err)
	}
	return journeyDecodeResponse[paymentsmodule.CircuitBreaker](t, jp18StepRaiseBreaker,
		resp, http.StatusCreated)
}

func jp18ListBreakers(t *testing.T, a *app) []paymentsmodule.CircuitBreaker {
	t.Helper()
	return journeyDecodeResponse[[]paymentsmodule.CircuitBreaker](t, "list circuit breakers",
		journeyCall(t, a, "list circuit breakers", http.MethodGet,
			paymentsmodule.RefundCircuitBreakersPath, cast.Commissioner.Token, ""), http.StatusOK)
}

func jp18AssertReleaseHeld(t *testing.T, a *app, prepared jp18PreparedBatch) {
	t.Helper()
	path := paymentsmodule.PayoutBatchesPath + "/" + prepared.batch + "/signature"
	resp := journeyCall(t, a, "release batch under breaker", http.MethodPost, path,
		cast.TreasuryOfficer2.Token, "")
	problem := journeyRequireProblemIssue(t, "release batch under breaker", resp,
		http.StatusConflict, jp18ClaimsPointer, string(domain.ReasonBreakerActive))
	if !jp18ProblemNames(problem, prepared.claim) {
		t.Fatalf("release refusal = %+v, want detail naming claim %s", problem, prepared.claim)
	}
}

func jp18ProblemNames(problem api.Problem, reference string) bool {
	if strings.Contains(problem.Detail, reference) {
		return true
	}
	for _, issue := range problem.Errors {
		if strings.Contains(issue.Detail, reference) {
			return true
		}
	}
	return false
}

func jp18AssertPausedClaims(t *testing.T, a, node *app, parties []*jp18Party) {
	t.Helper()
	pendingVAT := jp18OpenClaim(t, a, parties[1], jp18VAT, jp18AmountTwoHund)
	income := jp18OpenClaim(t, a, parties[3], jp18Income, jp18AmountTwoHund)
	nodeVAT := jp18OpenClaim(t, node, parties[2], jp18VAT, jp18AmountTwoHund)
	drainPaymentsDelivery(t, a)
	jp18AssertPendingVAT(t, a, pendingVAT.Reference)
	approved := jp18AssertSystemApproved(t, a, income.Reference)
	if approved.TaxType != jp18Income || approved.Amount != jp18AmountTwoHund {
		t.Fatalf("approved income claim = %+v", approved)
	}
	jp18AssertPendingVAT(t, node, nodeVAT.Reference)
	jp18WithdrawClaim(t, a, parties[1], pendingVAT.Reference)
	jp18WithdrawClaim(t, a, parties[2], nodeVAT.Reference)
	drainPaymentsDelivery(t, a)
}

func jp18AssertPendingVAT(t *testing.T, a *app, reference string) {
	t.Helper()
	claim := jp18ReadClaim(t, a, reference)
	if claim.State != jp18StatePending || claim.ApprovedBySystem ||
		claim.Amount != jp18AmountTwoHund || claim.TaxType != jp18VAT {
		t.Fatalf("paused VAT claim = %+v, want pending_approval", claim)
	}
	ledger := refundLedger(t, a, claim.Reference)
	if ledger.Reservation == nil || ledger.Reservation.State != jp18StateActive ||
		ledger.Reservation.Amount != jp18AmountTwoHund || ledger.Payable != nil {
		t.Fatalf("ledger for paused claim %s = %+v, want active reservation with no payable",
			claim.Reference, ledger)
	}
}

func jp18AssertTightenedIncome(t *testing.T, a *app, waitParty, approvedParty *jp18Party) {
	t.Helper()
	breaker := jp18RaiseBreaker(t, a, cast.Commissioner.Token, "jp18-raise-income",
		paymentsmodule.CircuitBreakerRequest{
			Scope: jp18ScopeTaxType, Target: jp18Income, Kind: jp18KindTighten,
			AutomaticBand: jp18AmountBand, Reason: "Lower the automatic band.",
		})
	if breaker.State != jp18StateActive || breaker.AutomaticBand != jp18AmountBand {
		t.Fatalf("tighten breaker = %+v", breaker)
	}
	waitOpened := jp18OpenClaim(t, a, waitParty, jp18Income, jp18AmountTwoHund)
	smallOpened := jp18OpenClaim(t, a, approvedParty, jp18Income, jp18AmountFifty)
	drainPaymentsDelivery(t, a)
	waitClaim := jp18ReadClaim(t, a, waitOpened.Reference)
	if waitClaim.State != jp18StatePending || waitClaim.ApprovedBySystem ||
		waitClaim.TaxType != jp18Income {
		t.Fatalf("tightened claim above band = %+v, want pending_approval", waitClaim)
	}
	if ledger := refundLedger(t, a, waitClaim.Reference); ledger.Payable != nil {
		t.Fatalf("tightened waiting claim ledger = %+v, want no payable", ledger)
	}
	smallClaim := jp18AssertSystemApproved(t, a, smallOpened.Reference)
	if smallClaim.TaxType != jp18Income || smallClaim.Amount != jp18AmountFifty {
		t.Fatalf("approved small claim = %+v", smallClaim)
	}
	jp18WithdrawClaim(t, a, waitParty, waitClaim.Reference)
	drainPaymentsDelivery(t, a)
}

func jp18LiftAndApproveVAT(t *testing.T, a *app, party *jp18Party, breaker string) {
	t.Helper()
	liftPath := strings.Replace(paymentsmodule.RefundCircuitBreakerLiftPath, "{breaker}", breaker, 1)
	requested := journeyDecodeResponse[paymentsmodule.CircuitBreaker](t, "request VAT lift",
		journeyCall(t, a, "request VAT lift", http.MethodPost, liftPath, cast.RefundApprover.Token, ""),
		http.StatusOK)
	if requested.State != jp18StateLiftRequested ||
		requested.LiftRequestedBy != "principal-refund-approver-a" {
		t.Fatalf("lift request = %+v", requested)
	}
	decisionPath := liftPath + "/decision"
	approve := journeyBody(t, "approve own lift", map[string]any{"decision": jp18DecisionApprove})
	self := journeyCall(t, a, "approve own lift", http.MethodPost, decisionPath,
		cast.RefundApprover.Token, approve)
	journeyRequireProblemIssue(t, "approve own lift", self, http.StatusForbidden,
		jp18DecisionPointer, string(domain.ReasonMakerIsApprover))
	lifted := journeyDecodeResponse[paymentsmodule.CircuitBreaker](t, "approve VAT lift",
		journeyCall(t, a, "approve VAT lift", http.MethodPost, decisionPath,
			cast.RefundApprover2.Token, journeyBody(t, "approve VAT lift", map[string]any{
				"decision": jp18DecisionApprove,
			})), http.StatusOK)
	if lifted.State != jp18StateLifted || lifted.LiftDecidedBy != "principal-refund-approver-b" {
		t.Fatalf("lifted VAT breaker = %+v", lifted)
	}
	opened := jp18OpenClaim(t, a, party, jp18VAT, jp18AmountTwoHund)
	drainPaymentsDelivery(t, a)
	claim := jp18AssertSystemApproved(t, a, opened.Reference)
	if claim.TaxType != jp18VAT {
		t.Fatalf("approved after lift tax type = %q, want vat", claim.TaxType)
	}
}

func jp18ReleaseBatch(t *testing.T, a *app, prepared jp18PreparedBatch) {
	t.Helper()
	path := paymentsmodule.PayoutBatchesPath + "/" + prepared.batch + "/signature"
	released := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "release refund batch",
		journeyCall(t, a, "release refund batch", http.MethodPost, path,
			cast.TreasuryOfficer2.Token, ""), http.StatusOK)
	if released.State != jp18StateReleased || len(released.Instructions) != 1 ||
		released.Instructions[0].ClaimReference != prepared.claim ||
		released.Instructions[0].State != jp18StateSent {
		t.Fatalf("released batch = %+v", released)
	}
}

func jp18RunSurgeWatch(t *testing.T, a *app) {
	t.Helper()
	before := jp18ListBreakers(t, a)
	if len(before) != 2 {
		t.Fatalf("breakers before surge watch = %+v, want two", before)
	}
	a.clock.Set(a.clock.Now().Add(jp18SurgeAdvance))
	if err := a.services.PaymentsJobs.RunHourly(t.Context(), paymentsmodule.JobSurgeWatch,
		a.clock.Now()); err != nil {
		t.Fatalf("run surge watch: %v", err)
	}
	if got := readJSONCount(t, a.store, jp18SurgeAlertCountSQL); got != 1 {
		t.Fatalf("surge alerts = %d, want 1", got)
	}
	if got := readJSONCount(t, a.store, jp18SurgeTaxCountSQL, jp18VAT); got != 1 {
		t.Fatalf("VAT surge alerts = %d, want 1", got)
	}
	if got := readJSONCount(t, a.store, jp18SurgeTaxCountSQL, jp18Income); got != 0 {
		t.Fatalf("income tax surge alerts = %d, want 0", got)
	}
	after := jp18ListBreakers(t, a)
	if len(after) != len(before) {
		t.Fatalf("surge watch raised breakers: before=%+v after=%+v", before, after)
	}
	for i := range before {
		if after[i].Reference != before[i].Reference || after[i].State != before[i].State {
			t.Fatalf("surge watch changed breaker %d: before=%+v after=%+v", i, before[i], after[i])
		}
	}
}
