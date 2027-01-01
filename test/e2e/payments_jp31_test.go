package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	jp31Label     = "paymentsjp31"
	jp31ZeroLabel = "paymentsjp31zero"
	jp31Provider  = "example_open_banking"
	jp31Secret    = "jp31-callback-secret"
	jp31Account   = "collections"

	jp31Day        = "2026-12-15"
	jp31DueDay     = "2026-12-20"
	jp31SunsetDay  = "2026-12-31"
	jp31ExpiredDay = "2026-12-30"
	jp31LateDay    = "2027-01-02"

	jp31Zero         = "0.00"
	jp31AmountOne    = "1200.00"
	jp31AmountTwo    = "400.00"
	jp31AmountThree  = "300.00"
	jp31Credit       = "1000.00"
	jp31ClaimEarlier = "100.00"
	jp31ClaimAmount  = "200.00"
	jp31ClaimMinor   = 20000

	jp31EntryOne = "BANK-CB-1"
	jp31EntryTwo = "BANK-LN-2"

	jp31Tier       = "tier_2"
	jp31TierWeight = -20
	jp31ScorePlain = 45
	jp31ScoreTier  = 25

	jp31StateVerifying = "verifying"
	jp31StateReserved  = "reserved"
	jp31StateAwaiting  = "awaiting_funding"

	jp31ReasonExpired   = "payment_reference_expired"
	jp31ReasonNoChannel = "channel_not_in_effect"
	jp31ReasonMaker     = "maker_is_approver"
	jp31ReasonReleaser  = "preparer_is_releaser"
	jp31PointerOrder    = "/order"
	jp31PointerChannel  = "/channel"
	jp31PointerReleaser = "/released_by"

	jp31AnswerMatch    = "match"
	jp31AnswerMismatch = "mismatch"
	jp31StatusAccepted = "ACSC"

	jp31LinkScheme  = "paybybank"
	jp31LinkFields  = 5
	jp31EvidenceSQL = `SELECT count(*) FROM payments.outbox WHERE event_type = $1 AND data->>'payment_reference' = $2`
	jp31PaymentSQL  = `SELECT count(*) FROM payments.payment WHERE payment_reference = $1`
	jp31MatchedSQL  = `SELECT count(*) FROM payments.bank_line b JOIN payments.payment p ON p.reference = b.payment_reference
		WHERE b.outcome = 'matched' AND p.payment_reference = $1`
	jp31SampledSQL       = `SELECT count(*) FROM payments.outbox WHERE event_type = $1`
	jp31HistorySQL       = `SELECT count(*) FROM core.history_record WHERE target = ANY($1)`
	jp31AuditDestination = "payments-refund-audit"
	jp31FieldAmount      = "amount"
	jp31ParamAccount     = "account"
	jp31ParamClaim       = "claim"
	jp31StepTier         = "record trusted tier"
	jp31StepLetter       = "record payout letter"
	jp31StepReceipts     = "ledger receipts"
	jp31StepPayout       = "create payout account"
	jp31StepConfirm      = "confirm payout letter"
	jp31StepConfirmOwn   = "confirm own payout letter"
	jp31StepInitiate     = "initiate pay by bank"
	jp31StepCallback     = "pay by bank callback"
	jp31StepAnswer       = "enrichment answer"
	jp31StepClaim        = "open refund claim"
	jp31StepReadClaim    = "read refund claim"
)

// jp31Pack lists VAT for the outside cross-check, sets the audit sampling rate
// and ends the pay by bank channel on a day of its own.
func jp31Pack(rate string) func(*countrypack.Pack) {
	return func(pack *countrypack.Pack) {
		pack.Payments.Risk.AuditSampleRate = rate
		pack.Payments.Refunds.Enrichment = countrypack.EnrichmentPolicy{
			TaxTypes: []string{countrypack.TaxTypeVAT}, AnswerHours: 24,
			OnTimeout: countrypack.EnrichmentTimeoutHold,
		}
		for i := range pack.Payments.Channels {
			if pack.Payments.Channels[i].Kind == countrypack.PaymentChannelOpenBanking {
				pack.Payments.Channels[i].SunsetDay = jp31SunsetDay
			}
		}
	}
}

func jp31Noon(t *testing.T, day string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatalf("parse day %s: %v", day, err)
	}
	return parsed.Add(12 * time.Hour)
}

func jp31Replace(template, name, value string) string {
	return strings.Replace(template, "{"+name+"}", url.PathEscape(value), 1)
}

func jp31Problem(t *testing.T, step string, resp httpResult, status int, pointer, reason string) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, status)
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && strings.TrimSpace(issue.Detail) != "" {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want %s %s with detail", step, problem.Errors, pointer, reason)
}

// jp31Refunds is the refund taxpayer (T2) of the journey.
type jp31Refunds struct {
	t       *testing.T
	a       *app
	party   *a1sParty
	account string
	payout  string
}

func jp31StartRefunds(t *testing.T, a *app) *jp31Refunds {
	t.Helper()
	party := a1sRegisterIndividual(t, a)
	drainPaymentsDelivery(t, a)
	r := &jp31Refunds{t: t, a: a, party: party, account: party.vat.accountRef()}
	r.payout = r.verifiedPayoutAccount()
	r.fund()
	a1sActivateType(party, "customs_excise", "customs_excise")
	drainPaymentsDelivery(t, a)
	return r
}

func (r *jp31Refunds) verifiedPayoutAccount() string {
	t := r.t
	t.Helper()
	holder := readJSONString(t, r.a.store,
		`SELECT p.display_name FROM party p JOIN taxpayer t ON t.party=p.reference WHERE t.reference=$1`,
		r.party.taxpayerRef)
	created := journeyDecodeResponse[paymentsmodule.PayoutAccount](t, jp31StepPayout,
		journeyCall(t, r.a, jp31StepPayout, http.MethodPost, paymentsmodule.PayoutAccountsPath,
			cast.Taxpayer.Token, journeyBody(t, jp31StepPayout, paymentsmodule.CreatePayoutAccountRequest{
				TaxpayerReference: r.party.taxpayerRef, AccountIdentifier: "JP31PAYOUT01",
				HolderName: holder, StepUpProof: registration.DefaultOneTimeCode,
			})), http.StatusCreated)
	path := jp31Replace(paymentsmodule.PayoutAccountVerificationPath, jp31ParamAccount, created.Reference)
	letter := paymentsmodule.PayoutAccountVerificationRequest{
		Method: "bank_letter", EvidenceSHA256: strings.Repeat("a", 64),
	}
	journeyStatus(t, jp31StepLetter, journeyCall(t, r.a, jp31StepLetter, http.MethodPost,
		path, cast.PaymentsOfficer.Token, journeyBody(t, jp31StepLetter, letter)), http.StatusOK)
	letter.Decision = paymentsmodule.PayoutAccountStateVerified
	own := journeyCall(t, r.a, jp31StepConfirmOwn, http.MethodPost, path,
		cast.PaymentsOfficer.Token, journeyBody(t, jp31StepConfirmOwn, letter))
	jp31Problem(t, jp31StepConfirmOwn, own, http.StatusForbidden, "/verification", jp31ReasonMaker)
	verified := journeyDecodeResponse[paymentsmodule.PayoutAccount](t, jp31StepConfirm,
		journeyCall(t, r.a, jp31StepConfirm, http.MethodPost, path, cast.PaymentsOfficer2.Token,
			journeyBody(t, jp31StepConfirm, letter)), http.StatusOK)
	requireJourneyEqual(t, "payout account state", verified.State, paymentsmodule.PayoutAccountStateVerified)
	return verified.Reference
}

// fund puts a credit on T2's VAT account through a cleared payment.
func (r *jp31Refunds) fund() {
	r.t.Helper()
	sendPaymentsMessage(r.t, r.a, "jp31-fund", paymentMessage("payment_cleared", map[string]any{
		"payment_reference": "PAY-JP31-FUND", jp31FieldAmount: jp31Credit, "currency": r.a.pack.Currency,
		"value_date": paymentFamilyValueDay(r.a), "channel": "bank_transfer", "bank_account": jp31Account,
		"target": map[string]any{"registration_reference": r.party.vat.reference, "tax_type": countrypack.TaxTypeVAT},
	}))
	drainPaymentsDelivery(r.t, r.a)
}

func (r *jp31Refunds) openClaim(amount, key string) paymentsmodule.RefundClaim {
	r.t.Helper()
	path := jp31Replace(paymentsmodule.RefundClaimsPath, jp31ParamAccount, r.account)
	resp, err := r.a.do(r.t.Context(), http.MethodPost, path, cast.Taxpayer.Token,
		journeyBody(r.t, jp31StepClaim, map[string]any{
			jp31FieldAmount: amount, "payout_account_reference": r.payout,
		}), key)
	if err != nil {
		r.t.Fatalf("%s: %v", jp31StepClaim, err)
	}
	claim := journeyDecodeResponse[paymentsmodule.RefundClaim](r.t, jp31StepClaim, resp, http.StatusCreated)
	drainPaymentsDelivery(r.t, r.a)
	return r.readClaim(claim.Reference)
}

func (r *jp31Refunds) readClaim(reference string) paymentsmodule.RefundClaim {
	r.t.Helper()
	path := jp31Replace(paymentsmodule.RefundClaimPath, jp31ParamClaim, reference)
	return journeyDecodeResponse[paymentsmodule.RefundClaim](r.t, jp31StepReadClaim,
		journeyCall(r.t, r.a, jp31StepReadClaim, http.MethodGet, path, cast.RefundOfficer.Token, ""),
		http.StatusOK)
}

func (r *jp31Refunds) readScore(reference string) paymentsmodule.RefundRiskScore {
	r.t.Helper()
	path := jp31Replace(paymentsmodule.RefundRiskScorePath, jp31ParamClaim, reference)
	return journeyDecodeResponse[paymentsmodule.RefundRiskScore](r.t, "read risk score",
		journeyCall(r.t, r.a, "read risk score", http.MethodGet, path, cast.RefundOfficer.Token, ""),
		http.StatusOK)
}

func (r *jp31Refunds) withdraw(reference string) {
	r.t.Helper()
	path := jp31Replace(paymentsmodule.RefundClaimWithdrawalPath, jp31ParamClaim, reference)
	withdrawn := journeyDecodeResponse[paymentsmodule.RefundClaim](r.t, "withdraw refund claim",
		journeyCall(r.t, r.a, "withdraw refund claim", http.MethodPost, path, cast.Taxpayer.Token, ""),
		http.StatusOK)
	requireJourneyEqual(r.t, "withdrawn claim state", withdrawn.State, paymentsmodule.RefundClaimStateWithdrawn)
	drainPaymentsDelivery(r.t, r.a)
}

// recordTier records the trusted trader tier the way the customs service
// reports it.
func (r *jp31Refunds) recordTier() {
	r.t.Helper()
	path := "/api/v1/customs/parties/" + r.party.tin + "/changes"
	body := journeyBody(r.t, jp31StepTier, map[string]any{
		"version": 1, "party": map[string]any{"trader_id": r.party.tin, "aeo_tier": jp31Tier},
	})
	journeyStatus(r.t, jp31StepTier, journeyCall(r.t, r.a, jp31StepTier,
		http.MethodPost, path, testTokenService, body), http.StatusOK)
}

func (r *jp31Refunds) assertScore(reference string, want int, lane string, reduction bool) {
	r.t.Helper()
	score := r.readScore(reference)
	requireJourneyEqual(r.t, "risk score", score.Score, want)
	requireJourneyEqual(r.t, "risk lane", score.Lane, lane)
	listed := 0
	for _, rule := range score.Rules {
		if rule.Kind == risk.RuleTrustedTrader {
			listed++
			requireJourneyEqual(r.t, "listed reduction", rule.Weight, jp31TierWeight)
			requireJourneyEqual(r.t, "listed tier", rule.Fact, "trusted_trader_tier="+jp31Tier)
		}
	}
	wantListed := 0
	if reduction {
		wantListed = 1
	}
	requireJourneyEqual(r.t, "listed reductions", listed, wantListed)
}

func (r *jp31Refunds) answer(request, answer string) paymentsmodule.EnrichmentRequest {
	r.t.Helper()
	path := jp31Replace(paymentsmodule.EnrichmentAnswersPath, "request", request)
	return journeyDecodeResponse[paymentsmodule.EnrichmentRequest](r.t, jp31StepAnswer,
		journeyCall(r.t, r.a, jp31StepAnswer, http.MethodPost, path, testTokenService,
			journeyBody(r.t, jp31StepAnswer, paymentsmodule.EnrichmentAnswerRequest{Answer: answer})),
		http.StatusOK)
}

// pay funds, signs and settles one claim through a payout file.
func (r *jp31Refunds) pay(reference string) {
	t, a := r.t, r.a
	t.Helper()
	claims := map[string]any{"claims": []string{reference}}
	journeyDecodeResponse[paymentsmodule.RefundFunding](t, "fund claim",
		journeyStepRequest(t, a, "fund claim", http.MethodPost, paymentsmodule.RefundFundingsPath,
			cast.TreasuryOfficer.Token, claims), http.StatusCreated)
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "prepare batch",
		journeyStepRequest(t, a, "prepare batch", http.MethodPost, paymentsmodule.PayoutBatchesPath,
			cast.TreasuryOfficer.Token, claims), http.StatusCreated)
	sign := paymentsmodule.PayoutBatchesPath + "/" + batch.Reference + "/signature"
	own := journeyStepRequest(t, a, "preparer signs", http.MethodPost, sign, cast.TreasuryOfficer.Token, nil)
	jp31Problem(t, "preparer signs", own, http.StatusForbidden, jp31PointerReleaser, jp31ReasonReleaser)
	journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "second officer signs",
		journeyStepRequest(t, a, "second officer signs", http.MethodPost, sign,
			cast.TreasuryOfficer2.Token, nil), http.StatusOK)
	status := pain002Status(a.pack, pain002Spec{
		MessageID: "JP31-STATUS", CreatedOn: "2026-12-15T10:00:00Z", OriginalMessageID: batch.Reference,
		Lines: []paymentFileLine{{
			Reference: reference, AmountMinor: jp31ClaimMinor, ValueOn: "2026-12-15", Status: jp31StatusAccepted,
		}},
	})
	file := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, "load status file",
		a.doStatusFile(t, status), http.StatusCreated)
	if !file.Applied {
		t.Fatalf("status file = %+v, want applied", file)
	}
	drainPaymentsDelivery(t, a)
	requireJourneyEqual(t, "paid claim state", r.readClaim(reference).State, paymentsmodule.RefundClaimStatePaid)
}

func (r *jp31Refunds) history(targets ...string) int64 {
	r.t.Helper()
	return readJSONCount(r.t, r.a.services.PaymentsStore, jp31HistorySQL, targets)
}

func (r *jp31Refunds) sampled() int64 {
	r.t.Helper()
	return readJSONCount(r.t, r.a.services.PaymentsStore, jp31SampledSQL, paymentsmodule.RefundAuditSampledType)
}

// trustedPaidClaim takes a claim of the trusted taxpayer through the outside
// cross-check and payment, and returns its reference.
func (r *jp31Refunds) trustedPaidClaim() string {
	r.t.Helper()
	claim := r.openClaim(jp31ClaimAmount, "jp31-paid-claim")
	r.assertScore(claim.Reference, jp31ScoreTier, risk.LaneGreen, true)
	requireJourneyEqual(r.t, "waiting claim state", claim.State, jp31StateReserved)
	answered := r.answer(claim.EnrichmentReference, jp31AnswerMatch)
	requireJourneyEqual(r.t, "match answer", answered.Answer, jp31AnswerMatch)
	drainPaymentsDelivery(r.t, r.a)
	released := r.readClaim(claim.Reference)
	requireJourneyEqual(r.t, "released claim state", released.State, jp31StateAwaiting)
	r.pay(claim.Reference)
	r.assertLedger(claim.Reference)
	r.redeliverSettlement(claim.Reference)
	return claim.Reference
}

// assertLedger compares the claim with the ledger's own reservation and
// payable for it.
func (r *jp31Refunds) assertLedger(reference string) {
	r.t.Helper()
	ledger := refundLedger(r.t, r.a, reference)
	if ledger.Reservation == nil || ledger.Payable == nil {
		r.t.Fatalf("refund ledger for %s = %+v, want a reservation and a payable", reference, ledger)
	}
	requireJourneyEqual(r.t, "reservation state", ledger.Reservation.State, "consumed")
	requireJourneyEqual(r.t, "reservation amount", ledger.Reservation.Amount, r.readClaim(reference).Amount)
	requireJourneyEqual(r.t, "payable state", ledger.Payable.State, "settled")
	requireJourneyEqual(r.t, "payable amount", ledger.Payable.Amount, r.readClaim(reference).Amount)
}

// redeliverSettlement delivers the ledger's settlement of the claim to the
// audit sampler a second time. It must not sample the claim again.
func (r *jp31Refunds) redeliverSettlement(reference string) {
	r.t.Helper()
	before := r.sampled()
	eventID := readJSONString(r.t, r.a.accountingStore,
		`SELECT event_id FROM accounting.outbox WHERE event_type = $1 AND subject = $2`,
		accountingcontract.EventType(paymentsmodule.RefundSettledAction), reference)
	redeliverOutboxEventTo(r.t, r.a, r.a.accountingStore, "accounting.event_delivery",
		jp31AuditDestination, eventID)
	drainPaymentsDelivery(r.t, r.a)
	requireJourneyEqual(r.t, "audit samples after redelivery", r.sampled(), before)
}

// priorClaims opens and withdraws the claims that make the next one the
// taxpayer's second, scored without the tier.
func (r *jp31Refunds) priorClaims() {
	r.t.Helper()
	r.withdraw(r.openClaim(jp31ClaimEarlier, "jp31-earlier-claim").Reference)
}

// jp31Bank is the company (T1) whose orders are paid by bank.
type jp31Bank struct {
	t        *testing.T
	a        *app
	party    *a1sParty
	account  string
	orders   map[string]paymentsmodule.PaymentOrder
	composed paymentsmodule.PaymentOrder
	links    map[string]paymentsmodule.PaymentInitiation
}

// jp31Line is the one line of a statement: the entry the bank names and the
// order reference it carries, if any.
type jp31Line struct {
	Entry, Amount, Order string
}

func jp31StartBank(t *testing.T, a *app) *jp31Bank {
	t.Helper()
	party := a1sRegisterOrganisation(t, a)
	drainPaymentsDelivery(t, a)
	b := &jp31Bank{
		t: t, a: a, party: party, account: party.vat.accountRef(),
		orders: map[string]paymentsmodule.PaymentOrder{}, links: map[string]paymentsmodule.PaymentInitiation{},
	}
	for label, amount := range map[string]string{
		"vat_bank_one": jp31AmountOne, "vat_bank_two": jp31AmountTwo, "vat_bank_three": jp31AmountThree,
	} {
		money, err := a.pack.Money(amount)
		if err != nil {
			t.Fatalf("parse liability amount %s: %v", amount, err)
		}
		payload := party.vat.firstPosting(label, money.MinorUnits(), jp31DueDay)
		payload["return_type"] = label
		a1sApplyHandoff(t, a, payload)
	}
	drainPaymentsDelivery(t, a)
	b.readOrders()
	b.composeOrder()
	return b
}

func (b *jp31Bank) readOrders() {
	b.t.Helper()
	path := jp31Replace(paymentsmodule.AccountPaymentOrdersPath, jp31ParamAccount, b.account)
	orders := journeyDecodeResponse[[]paymentsmodule.PaymentOrder](b.t, "account payment orders",
		journeyCall(b.t, b.a, "account payment orders", http.MethodGet, path, cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
	for _, order := range orders {
		if order.State == paymentsmodule.PaymentOrderStateIssued {
			b.orders[order.Amount] = order
		}
	}
	for _, amount := range []string{jp31AmountOne, jp31AmountTwo, jp31AmountThree} {
		if b.orders[amount].Reference == "" {
			b.t.Fatalf("no issued order of %s in %+v", amount, orders)
		}
	}
}

// composeOrder makes the order that expires before the journey ends.
func (b *jp31Bank) composeOrder() {
	b.t.Helper()
	body := journeyBody(b.t, "compose order", map[string]any{
		"kind": paymentsmodule.PaymentOrderKindComposed,
		"lines": []any{map[string]any{
			"liability_reference": b.orders[jp31AmountThree].LiabilityReference, jp31FieldAmount: jp31AmountThree,
		}},
	})
	resp, err := b.a.do(b.t.Context(), http.MethodPost, paymentsmodule.PaymentOrdersPath,
		b.party.owner, body, "jp31-composed-order")
	if err != nil {
		b.t.Fatalf("compose order: %v", err)
	}
	b.composed = journeyDecodeResponse[paymentsmodule.PaymentOrder](b.t, "compose order",
		resp, http.StatusCreated)
}

func (b *jp31Bank) initiationCall(order paymentsmodule.PaymentOrder, typed string) httpResult {
	b.t.Helper()
	path := jp31Replace(paymentsmodule.PaymentOrderInitiationsPath, "order", order.Reference) + typed
	return journeyCall(b.t, b.a, jp31StepInitiate, http.MethodPost, path, b.party.owner, "")
}

// initiate starts a pay by bank payment for an order while the caller also
// types an amount, a reference and an account, which must change nothing.
func (b *jp31Bank) initiate(order paymentsmodule.PaymentOrder) paymentsmodule.PaymentInitiation {
	b.t.Helper()
	got := journeyDecodeResponse[paymentsmodule.PaymentInitiation](b.t, jp31StepInitiate,
		b.initiationCall(order, "?amount=1&reference=typed&bank_account=typed"), http.StatusOK)
	for _, payload := range []string{got.Link, got.QRPayload} {
		link, err := url.Parse(payload)
		if err != nil || link.Scheme != jp31LinkScheme {
			b.t.Fatalf("payment link %q: %v", payload, err)
		}
		values := link.Query()
		if values.Get(jp31FieldAmount) != order.Amount || values.Get("reference") != order.Reference ||
			values.Get("bank_account") != jp31Account || values.Get("currency") != b.a.pack.Currency ||
			values.Get("end_to_end_id") != got.EndToEndID || len(values) != jp31LinkFields {
			b.t.Fatalf("payment link details = %v for order %s", values, order.Reference)
		}
	}
	b.links[order.Reference] = got
	return got
}

func (b *jp31Bank) callback(entry string, order paymentsmodule.PaymentOrder) httpResult {
	b.t.Helper()
	return postProviderCallback(b.t, b.a, providerCallback{
		Provider: jp31Provider, SignedAt: b.a.clock.Now(), Secret: jp31Secret,
		Body: map[string]any{
			"provider_reference": entry, jp31FieldAmount: order.Amount,
			"end_to_end_id": b.links[order.Reference].EndToEndID,
		},
	})
}

func (b *jp31Bank) acceptCallback(entry string, order paymentsmodule.PaymentOrder) {
	b.t.Helper()
	receipt := journeyDecodeResponse[paymentsmodule.ProviderCallbackReceipt](b.t, jp31StepCallback,
		b.callback(entry, order), http.StatusOK)
	requireJourneyEqual(b.t, "callback provider", receipt.Provider, jp31Provider)
	requireJourneyEqual(b.t, "callback reference", receipt.ProviderReference, entry)
	paymentFamilyDrain(b.t, b.a)
}

// statement loads a one line statement of the collection account and matches
// it the way the daily run would.
func (b *jp31Bank) statement(sequence int, opening, closing string, line jp31Line) {
	b.t.Helper()
	csv := fmt.Sprintf("sequence_no,statement_on,opening_balance,closing_balance\n%d,%s,%s,%s\n"+
		"entry_reference,value_on,amount,reference_text,reference\n%s,%s,%s,Pay by bank,%s\n",
		sequence, jp31Day, opening, closing, line.Entry, jp31Day, line.Amount, line.Order)
	loadBankFile(b.t, b.a, cast.TreasuryOfficer.Token, jp31Account, []byte(csv))
	paymentFamilyDrain(b.t, b.a)
	if err := b.a.services.PaymentsJobs.RunEvent(b.t.Context(),
		paymentsmodule.BankStatementLoadedEventType, b.a.clock.Now()); err != nil {
		b.t.Fatalf("run statement matching: %v", err)
	}
	paymentFamilyDrain(b.t, b.a)
}

func (b *jp31Bank) count(query string, args ...any) int64 {
	b.t.Helper()
	return readJSONCount(b.t, b.a.services.PaymentsStore, query, args...)
}

// assertOnePayment requires one cleared payment, one evidence message and one
// matched statement line for the order.
func (b *jp31Bank) assertOnePayment(order paymentsmodule.PaymentOrder) paymentsmodule.Payment {
	b.t.Helper()
	requireJourneyEqual(b.t, "payments for "+order.Reference, b.count(jp31PaymentSQL, order.Reference), int64(1))
	requireJourneyEqual(b.t, "matched lines for "+order.Reference, b.count(jp31MatchedSQL, order.Reference), int64(1))
	payment, ok := b.clearedPayments()[order.Reference]
	if !ok {
		b.t.Fatalf("no cleared payment for order %s", order.Reference)
	}
	requireJourneyEqual(b.t, "evidence for "+order.Reference,
		b.count(jp31EvidenceSQL, paymentsmodule.PaymentClearedType, payment.Reference+"-1"), int64(1))
	requireJourneyEqual(b.t, "payment amount", payment.Amount, order.Amount)
	requireJourneyEqual(b.t, "payment state", payment.State, paymentsmodule.PaymentStateCleared)
	return payment
}

// clearedPayments reads each payment Payments cleared, by the order it paid.
func (b *jp31Bank) clearedPayments() map[string]paymentsmodule.Payment {
	b.t.Helper()
	items := journeyDecodeResponse[[]paymentsmodule.Instruction](b.t, "payment instructions",
		journeyCall(b.t, b.a, "payment instructions", http.MethodGet, paymentsmodule.InstructionsPath,
			cast.PaymentsOfficer.Token, ""), http.StatusOK)
	out := map[string]paymentsmodule.Payment{}
	for _, item := range items {
		if item.Message != paymentsmodule.ActionPaymentCleared {
			continue
		}
		base := item.Reference[:strings.LastIndex(item.Reference, "-")]
		payment := journeyDecodeResponse[paymentsmodule.Payment](b.t, "read payment",
			journeyCall(b.t, b.a, "read payment", http.MethodGet,
				jp31Replace(paymentsmodule.PaymentPath, "payment", base), cast.PaymentsOfficer.Token, ""),
			http.StatusOK)
		out[payment.PaymentReference] = payment
	}
	return out
}

// bothArrivals pays the first order with the callback before the bank line and
// the second with the bank line before the callback.
func (b *jp31Bank) bothArrivals() map[string]paymentsmodule.Payment {
	b.t.Helper()
	first, second := b.orders[jp31AmountOne], b.orders[jp31AmountTwo]
	b.initiate(second)
	b.acceptCallback(jp31EntryOne, first)
	b.statement(1, jp31Zero, jp31AmountOne, jp31Line{Entry: b.links[first.Reference].EndToEndID, Amount: first.Amount})
	paid := map[string]paymentsmodule.Payment{first.Reference: b.assertOnePayment(first)}

	b.statement(2, jp31AmountOne, "1600.00", jp31Line{Entry: jp31EntryTwo, Amount: second.Amount, Order: second.Reference})
	b.acceptCallback(jp31EntryTwo, second)
	paid[second.Reference] = b.assertOnePayment(second)

	before := b.count(`SELECT count(*) FROM payments.provider_event`)
	again := b.callback(jp31EntryOne, first)
	journeyStatus(b.t, "replayed callback", again, http.StatusOK)
	paymentFamilyDrain(b.t, b.a)
	requireJourneyEqual(b.t, "stored events after replay", b.count(`SELECT count(*) FROM payments.provider_event`), before)
	b.assertOnePayment(first)
	return paid
}

// ledgerAgrees compares the payments with the ledger's receipts, to the cent.
func (b *jp31Bank) ledgerAgrees(paid map[string]paymentsmodule.Payment) {
	b.t.Helper()
	path := jp31Replace(accounting.AccountReceiptsPath, jp31ParamAccount, b.account)
	receipts := journeyDecodeResponse[[]accounting.ReceiptSummary](b.t, jp31StepReceipts,
		journeyCall(b.t, b.a, jp31StepReceipts, http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	requireJourneyEqual(b.t, jp31StepReceipts, len(receipts), len(paid))
	byPayment := map[string]accounting.ReceiptSummary{}
	for _, receipt := range receipts {
		byPayment[receipt.PaymentReference] = receipt
	}
	for _, payment := range paid {
		receipt, ok := byPayment[payment.Reference+"-1"]
		if !ok || receipt.Amount != payment.Amount || receipt.ValueOn != payment.ValueOn {
			b.t.Fatalf("ledger receipt for payment %+v = %+v", payment, receipt)
		}
	}
	for _, amount := range []string{jp31AmountOne, jp31AmountTwo} {
		liability := journeyDecodeResponse[struct {
			Settlement string `json:"settlement"`
			Open       string `json:"open"`
		}](b.t, "read liability", journeyCall(b.t, b.a, "read liability", http.MethodGet,
			jp31Replace(accounting.LiabilityPath, "liability", b.orders[amount].LiabilityReference),
			cast.LedgerMaker.Token, ""), http.StatusOK)
		requireJourneyEqual(b.t, "liability open "+amount, liability.Open, jp31Zero)
	}
}

// refusals initiates an order that has expired and then one on a channel that
// has ended.
func (b *jp31Bank) refusals() {
	b.t.Helper()
	b.a.clock.Set(jp31Noon(b.t, jp31ExpiredDay))
	expired := b.initiationCall(b.composed, "")
	jp31Problem(b.t, "initiate expired order", expired, http.StatusConflict, jp31PointerOrder, jp31ReasonExpired)
	b.a.clock.Set(jp31Noon(b.t, jp31LateDay))
	ended := b.initiationCall(b.orders[jp31AmountThree], "")
	jp31Problem(b.t, "initiate on an ended channel", ended, http.StatusConflict, jp31PointerChannel, jp31ReasonNoChannel)
}

// crossCheck holds a claim for the outside answer, moves it on a mismatch and
// repeats the answer.
func (r *jp31Refunds) crossCheck() {
	r.t.Helper()
	claim := r.openClaim(jp31ClaimAmount, "jp31-mismatch-claim")
	r.assertScore(claim.Reference, jp31ScoreTier, risk.LaneGreen, true)
	requireJourneyEqual(r.t, "waiting claim state", claim.State, jp31StateReserved)
	if claim.EnrichmentReference == "" || claim.EnrichmentAnswer != "" {
		r.t.Fatalf("waiting claim = %+v, want a request and no answer", claim)
	}
	first := r.answer(claim.EnrichmentReference, jp31AnswerMismatch)
	moved := r.readClaim(claim.Reference)
	requireJourneyEqual(r.t, "moved claim state", moved.State, jp31StateVerifying)
	requireJourneyEqual(r.t, "shown answer", moved.EnrichmentAnswer, jp31AnswerMismatch)
	requireJourneyEqual(r.t, "amber lane", r.readScore(claim.Reference).Lane, risk.LaneAmber)
	history := r.history(claim.Reference, claim.EnrichmentReference)
	again := r.answer(claim.EnrichmentReference, jp31AnswerMismatch)
	requireJourneyEqual(r.t, "repeated answer revision", again.Revision, first.Revision)
	requireJourneyEqual(r.t, "repeated answer state", again.State, first.State)
	requireJourneyEqual(r.t, "repeated answer", again.Answer, first.Answer)
	repeated := r.readClaim(claim.Reference)
	requireJourneyEqual(r.t, "claim revision after repeat", repeated.Revision, moved.Revision)
	requireJourneyEqual(r.t, "history after repeat", r.history(claim.Reference, claim.EnrichmentReference), history)
	r.withdraw(claim.Reference)
}

func TestJP31OptionalHooks(t *testing.T) {
	t.Parallel()
	a := startPaymentsAppWithEnv(t, jp31Label, jp31Pack("1"), map[string]string{
		wiring.PaymentProviderCallbackKeysEnv: fmt.Sprintf(`{%q:%q}`, jp31Provider, jp31Secret),
	})
	r := jp31StartRefunds(t, a)
	b := jp31StartBank(t, a)
	first := b.initiate(b.orders[jp31AmountOne])
	requireJourneyEqual(t, "payment link", first.Link, first.QRPayload)

	r.priorClaims()
	plain := r.openClaim(jp31ClaimAmount, "jp31-plain-claim")
	r.assertScore(plain.Reference, jp31ScorePlain, risk.LaneAmber, false)
	requireJourneyEqual(t, "plain claim state", plain.State, jp31StateVerifying)
	r.withdraw(plain.Reference)
	r.recordTier()
	r.crossCheck()
	r.trustedPaidClaim()
	requireJourneyEqual(t, "audit samples", r.sampled(), int64(1))

	paid := b.bothArrivals()
	b.ledgerAgrees(paid)
	b.refusals()
}

func TestJP31SamplingRateZero(t *testing.T) {
	t.Parallel()
	a := startPaymentsAppWithEnv(t, jp31ZeroLabel, jp31Pack("0"), nil)
	r := jp31StartRefunds(t, a)
	r.priorClaims()
	r.recordTier()
	r.trustedPaidClaim()
	requireJourneyEqual(t, "audit samples at rate zero", r.sampled(), int64(0))
}
