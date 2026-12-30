package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
)

type riskClaimEnv struct {
	svc      *PayoutAccountService
	registry *payoutTestRegistry
	ledger   *reservationLedger
	handler  http.Handler
	consumer *AnswerConsumer
	account  PayoutAccount
	filing   *stubFilingFacts
}

func newRiskClaimEnv(t *testing.T, mutate func(*countrypack.Pack)) *riskClaimEnv {
	t.Helper()
	registry := payoutRegistry()
	registry.registeredOn = "2024-03-01"
	st, pack, c := payoutTestRuntime(t)
	if mutate != nil {
		mutate(pack)
	}
	svc := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: registry,
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	account := createPayoutTestAccount(t, svc)
	verifyRefundDestination(t, svc, account.Reference)
	ledger := &reservationLedger{refundTestLedger: refundLedger(pack.Currency)}
	ledger.balance.RefundableNetCredit = "1000.00"
	ledger.credit.Reservable, ledger.credit.Free = "1000.00", "1000.00"
	filing := &stubFilingFacts{}
	return &riskClaimEnv{
		svc: svc, registry: registry, ledger: ledger, account: account,
		handler:  NewRefundClaimHandler(st, pack, c, registry, ledger),
		consumer: NewAnswerConsumer(st, c, RefundAnswerHandlers(ledger, c, pack, registry, filing)),
		filing:   filing,
	}
}

func (e *riskClaimEnv) seedEarlierClaim(t *testing.T, reference string, at time.Time) {
	t.Helper()
	_, err := e.svc.store.Exec(context.Background(), `INSERT INTO payments.refund_claim
		(reference, taxpayer, account_reference, tax_type, payout_account_reference,
		 amount_minor, currency, fractional_digits, intake, state, refusal_reason,
		 requested_by, created_at, pack_version, revision)
		VALUES ($1, $2, $3, 'vat', $4, 1000, $5, $6, 'claim', 'refused', 'journal_lock_active',
		 'risk-test', $7, $8, 1)`, reference, payoutTestTaxpayer, refundTestAccount, e.account.Reference,
		e.svc.pack.Currency, e.svc.pack.FractionalDigits, at, e.svc.pack.Edition)
	if err != nil {
		t.Fatalf("seed earlier claim: %v", err)
	}
}

const riskClaimTestAmount = "200.00"

func (e *riskClaimEnv) openClaim(t *testing.T) RefundClaim {
	t.Helper()
	return e.openClaimAmount(t, riskClaimTestAmount)
}

func (e *riskClaimEnv) openClaimAmount(t *testing.T, amount string) RefundClaim {
	t.Helper()
	rec := payoutHTTP(t, e.handler, payoutOwner(), http.MethodPost, refundTestPath,
		fmt.Sprintf(`{"amount":%q,"payout_account_reference":%q}`, amount, e.account.Reference))
	var claim RefundClaim
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &claim) != nil ||
		claim.State != refundSubmitted {
		t.Fatalf("open claim = %d %s", rec.Code, rec.Body)
	}
	return claim
}

func (e *riskClaimEnv) confirmReservation(t *testing.T, claim RefundClaim) {
	t.Helper()
	event := answerTestEvent(RefundReservedAction, "risk-confirmation", fmt.Sprintf(
		`{"schema_id":"RefundReserved","schema_version":1,"refund_reference":%q,"account_reference":%q,"amount":%q}`,
		claim.Reference, claim.AccountReference, claim.Amount))
	event.Subject = claim.Reference
	if err := e.consumer.Consume(context.Background(), event); err != nil {
		t.Fatalf("consume reservation: %v", err)
	}
}

func (e *riskClaimEnv) claimState(t *testing.T, reference string) (string, bool) {
	t.Helper()
	var state string
	var approvedBySystem bool
	if err := e.svc.store.QueryRow(context.Background(), `SELECT state, approved_by_system
		FROM payments.refund_claim WHERE reference=$1`, reference).Scan(&state, &approvedBySystem); err != nil {
		t.Fatal(err)
	}
	return state, approvedBySystem
}

func (e *riskClaimEnv) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := e.svc.store.QueryRow(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (e *riskClaimEnv) readRiskScore(t *testing.T, reference string) RefundRiskScore {
	t.Helper()
	officer := auth.Principal{ID: "risk-reader", Roles: []auth.Role{RoleRefundOfficer}}
	rec := payoutHTTP(t, e.handler, officer, http.MethodGet, RefundRiskScorePathForTest(reference), "")
	var score RefundRiskScore
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &score) != nil {
		t.Fatalf("read risk score = %d %s", rec.Code, rec.Body)
	}
	return score
}

func RefundRiskScorePathForTest(claim string) string {
	return "/api/v1/refund-claims/" + claim + "/risk-score"
}

func TestGreenRefundInsideAutomaticBandIsApprovedBySystem(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	env.seedEarlierClaim(t, "RFC-EARLIER", env.svc.clock.Now().Add(-48*time.Hour))
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)

	state, approved := env.claimState(t, claim.Reference)
	if state != refundApproved || !approved {
		t.Fatalf("green claim state = %q approved_by_system=%t, want approved true", state, approved)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.instruction
		WHERE message='refund_approved' AND reference=$1 AND state='sent'`, claim.Reference); got != 1 {
		t.Fatalf("refund_approved instructions = %d, want 1", got)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, "io.civiclevy.payments.refund_approved", claim.Reference); got != 1 {
		t.Fatalf("refund_approved events = %d, want 1", got)
	}
	if got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind='refund_claim' AND target=$1 AND action='refund_claim_approved'
		  AND actor=$2 AND next_state=$3`, claim.Reference, string(Source), refundApproved); got != 1 {
		t.Fatalf("system approval history = %d, want 1", got)
	}
	if got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind='refund_claim' AND target=$1 AND action='refund_claim_reserved'`, claim.Reference); got != 1 {
		t.Fatalf("reserved history = %d, want 1", got)
	}
	score := env.readRiskScore(t, claim.Reference)
	if score.Lane != "green" || score.PackVersion != env.svc.pack.Edition || len(score.Rules) != 6 {
		t.Fatalf("risk score = %+v", score)
	}
	assertRiskRulesExplained(t, score)
	if got := env.count(t, `SELECT count(*) FROM payments.risk_score WHERE claim_reference=$1
		AND lane='green' AND pack_version=$2 AND jsonb_array_length(rules)=6`, claim.Reference, env.svc.pack.Edition); got != 1 {
		t.Fatalf("stored risk score = %d, want 1", got)
	}
	assertRiskScoreAccess(t, env, claim.Reference)
}

func assertRiskRulesExplained(t *testing.T, score RefundRiskScore) {
	t.Helper()
	seen := map[string]bool{}
	for _, rule := range score.Rules {
		if rule.Kind == "" || rule.Weight <= 0 || rule.Fact == "" {
			t.Fatalf("rule missing explanation: %+v", rule)
		}
		seen[rule.Kind] = true
		if rule.Kind == "new_registration" && !strings.Contains(rule.Fact, "registered_on=2024-03-01") {
			t.Fatalf("new_registration fact = %q, want registry day", rule.Fact)
		}
	}
	for _, kind := range []string{"first_claim", "new_registration", "ratio_outlier", "structuring", "payout_account_changed", "shared_payout_account"} {
		if !seen[kind] {
			t.Fatalf("risk score missing rule %s: %+v", kind, score.Rules)
		}
	}
}

func assertRiskScoreAccess(t *testing.T, env *riskClaimEnv, reference string) {
	t.Helper()
	path := RefundRiskScorePathForTest(reference)
	rec := payoutHTTP(t, env.handler, payoutOwner(), http.MethodGet, path, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("owner risk score read = %d %s, want 403", rec.Code, rec.Body)
	}
	officer := auth.Principal{ID: "risk-reader", Roles: []auth.Role{RoleRefundOfficer}}
	rec = payoutHTTP(t, env.handler, officer, http.MethodPost, path, `{}`)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("risk score POST = %d, want 405", rec.Code)
	}
	rec = payoutHTTP(t, env.handler, auth.Principal{}, http.MethodGet, path, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("risk score unauthenticated = %d, want 401", rec.Code)
	}
	missing := payoutHTTP(t, env.handler, officer, http.MethodGet, RefundRiskScorePathForTest("RFC-MISSING"), "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing risk score = %d %s, want 404", missing.Code, missing.Body)
	}
	unavailable := NewRefundClaimHandler(nil, nil, nil, nil, nil)
	rec = payoutHTTP(t, unavailable, officer, http.MethodGet, path, "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable risk score = %d, want 503", rec.Code)
	}
	_, err := env.svc.store.Exec(context.Background(), `INSERT INTO payments.risk_score
		(claim_reference, score, lane, rules, assessed_on, pack_version, created_at)
		VALUES ('RFC-EARLIER', 10, 'green', '[{"kind":7}]'::jsonb, '2026-12-15', $1, $2)`,
		env.svc.pack.Edition, env.svc.clock.Now())
	if err != nil {
		t.Fatalf("seed corrupt risk score: %v", err)
	}
	rec = payoutHTTP(t, env.handler, officer, http.MethodGet, RefundRiskScorePathForTest("RFC-EARLIER"), "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("corrupt stored risk score = %d %s, want 500", rec.Code, rec.Body)
	}
}

func TestTrustedTraderTierLowersScoreAndReleasesGreenClaim(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	env.registry.registeredOn = "2026-10-01"
	env.registry.trustedTrader = testTrustedTraderTier
	env.seedEarlierClaim(t, "RFC-EARLIER", env.svc.clock.Now().Add(-48*time.Hour))
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)

	state, approved := env.claimState(t, claim.Reference)
	if state != refundApproved || !approved {
		t.Fatalf("trusted green claim state = %q approved_by_system=%t, want approved true", state, approved)
	}
	score := env.readRiskScore(t, claim.Reference)
	if score.Score != 25 || score.Lane != "green" {
		t.Fatalf("trusted risk score = %+v, want 25 green", score)
	}
	found := false
	for _, rule := range score.Rules {
		if rule.Kind == "trusted_trader" {
			found = true
			if !rule.Fired || rule.Weight != -20 || rule.Fact != "trusted_trader_tier="+testTrustedTraderTier {
				t.Fatalf("trusted trader rule = %+v", rule)
			}
		}
	}
	if !found {
		t.Fatalf("risk score missing trusted trader reduction: %+v", score.Rules)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.risk_score WHERE claim_reference=$1
		AND score=25 AND lane='green' AND jsonb_array_length(rules)=7`, claim.Reference); got != 1 {
		t.Fatalf("stored trusted risk score = %d, want 1", got)
	}
}

func TestRedRefundPausesClockAndRefersAuditOnce(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	if _, err := env.svc.Create(context.Background(), payoutOwner(), "req-shared", CreatePayoutAccountRequest{
		TaxpayerReference: "other-taxpayer", AccountIdentifier: payoutTestIdentifier,
		HolderName: payoutTestHolder, StepUpProof: payoutTestCode,
	}); err != nil {
		t.Fatalf("create shared account: %v", err)
	}
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)
	env.confirmReservation(t, claim)

	state, approved := env.claimState(t, claim.Reference)
	if state != refundVerifying || approved {
		t.Fatalf("red claim state = %q approved_by_system=%t, want verifying false", state, approved)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.refund_clock_pause
		WHERE claim_reference=$1 AND reason='audit_referral' AND closed_at IS NULL`, claim.Reference); got != 1 {
		t.Fatalf("open audit pauses = %d, want 1", got)
	}
	rec := payoutHTTP(t, env.handler, payoutOwner(), http.MethodGet, "/api/v1/refund-claims/"+claim.Reference, "")
	var viewed RefundClaim
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &viewed) != nil ||
		len(viewed.Pauses) != 1 || viewed.Pauses[0].Reason != refundAuditReferralPause ||
		viewed.Pauses[0].ClosedAt != nil {
		t.Fatalf("paused claim read = %d %s", rec.Code, rec.Body)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2 AND data->>'schema_id'='RefundAuditReferred'
		  AND data->>'lane'='red' AND data->>'pack_version'=$3`,
		RefundAuditReferredType, claim.Reference, env.svc.pack.Edition); got != 1 {
		t.Fatalf("audit referral events = %d, want 1", got)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.instruction
		WHERE message='refund_approved' AND reference=$1`, claim.Reference); got != 0 {
		t.Fatalf("red claim refund_approved instructions = %d, want 0", got)
	}
	score := env.readRiskScore(t, claim.Reference)
	if score.Lane != "red" || score.Score < 70 {
		t.Fatalf("red score = %+v", score)
	}
	for _, rule := range score.Rules {
		if rule.Kind == "shared_payout_account" && (!rule.Fired || rule.Fact != "shared_payout_account=true") {
			t.Fatalf("shared payout rule = %+v", rule)
		}
	}
}

func TestGreenRefundOutsideAutomaticBandWaitsForApproval(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, func(pack *countrypack.Pack) {
		pack.Payments.Risk.AutomaticBand = "100.00"
	})
	env.seedEarlierClaim(t, "RFC-EARLIER", env.svc.clock.Now().Add(-48*time.Hour))
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)

	state, approved := env.claimState(t, claim.Reference)
	if state != refundPendingApproval || approved {
		t.Fatalf("green outside band = %q approved=%t, want pending_approval false", state, approved)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.instruction
		WHERE message='refund_approved' AND reference=$1`, claim.Reference); got != 0 {
		t.Fatalf("pending approval refund_approved instructions = %d, want 0", got)
	}
}

func (e *riskClaimEnv) seedCreditReturn(t *testing.T, claim RefundClaim, returnRef string) {
	t.Helper()
	e.ledger.refundLedger = RefundLedger{
		Reservation: &RefundLedgerReservation{
			Amount: claim.Amount, State: "active",
			Credits: []RefundLedgerCredit{{
				CreditReference: "CR-1", Amount: claim.Amount,
				ReturnReference: returnRef, Version: 1,
			}},
		},
	}
}

func TestJP17RatioOutlierUsesCreditReturnFigures(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	env.ledger.balance.RefundableNetCredit = "9000.00"
	env.ledger.credit.Reservable, env.ledger.credit.Free = "9000.00", "9000.00"
	claim := env.openClaimAmount(t, "9000.00")
	env.seedCreditReturn(t, claim, "RET-RATIO")
	env.filing.returnFacts = FilingReturnFacts{
		Found: true, HasDeclaredTurnover: true, DeclaredTurnoverMinor: 1_000_000,
		HasInputVAT: true, InputVATMinor: 50_000,
		HasOutputVAT: true, OutputVATMinor: 100_000,
	}
	env.confirmReservation(t, claim)

	score := env.readRiskScore(t, claim.Reference)
	rule := riskRuleForTest(t, score, "ratio_outlier")
	if !rule.Fired || !strings.Contains(rule.Fact, "refund_minor=900000") ||
		!strings.Contains(rule.Fact, "turnover_minor=1000000") ||
		!strings.Contains(rule.Fact, "share_limit=0.50") {
		t.Fatalf("ratio outlier rule = %+v, want fired refund and turnover figures", rule)
	}
	wantQuery := FilingReturnQuery{
		Taxpayer: payoutTestTaxpayer, TaxType: "vat",
		Returns: []ReturnVersionRef{{ReturnReference: "RET-RATIO", Version: 1}},
	}
	if env.filing.returnQuery.Taxpayer != wantQuery.Taxpayer ||
		env.filing.returnQuery.TaxType != wantQuery.TaxType ||
		len(env.filing.returnQuery.Returns) != 1 ||
		env.filing.returnQuery.Returns[0] != wantQuery.Returns[0] {
		t.Fatalf("filing return query = %+v, want %+v", env.filing.returnQuery, wantQuery)
	}
}

func riskRuleForTest(t *testing.T, score RefundRiskScore, kind string) risk.RuleResult {
	t.Helper()
	for _, rule := range score.Rules {
		if rule.Kind == kind {
			return rule
		}
	}
	t.Fatalf("risk score missing rule %q: %+v", kind, score.Rules)
	return risk.RuleResult{}
}

func TestJP17RiskScoringWaitsForFilingAndRetriesReservedClaim(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	env.filing.returnErr = errors.New("filing unavailable")
	claim := env.openClaim(t)
	env.seedCreditReturn(t, claim, "RET-RETRY")
	env.confirmReservation(t, claim)

	if state, approved := env.claimState(t, claim.Reference); state != refundReserved || approved {
		t.Fatalf("claim without filing = %q approved=%t, want reserved false", state, approved)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.risk_score
		WHERE claim_reference=$1`, claim.Reference); got != 0 {
		t.Fatalf("risk scores without filing = %d, want 0", got)
	}
	job := RefundRiskScoring{
		Store: env.svc.store, Pack: env.svc.pack, Clock: env.svc.clock,
		Ledger: env.ledger, Registry: env.registry, Filing: env.filing,
	}
	if err := job.RunDaily(t.Context(), ""); err == nil {
		t.Fatal("retry risk scoring without filing succeeded")
	}
	if state, _ := env.claimState(t, claim.Reference); state != refundReserved {
		t.Fatalf("claim after failed retry = %q, want reserved", state)
	}
	env.filing.returnErr = nil
	env.filing.returnFacts = FilingReturnFacts{
		Found: true, HasDeclaredTurnover: true, DeclaredTurnoverMinor: 30_000,
	}
	if err := job.RunDaily(t.Context(), ""); err != nil {
		t.Fatalf("retry risk scoring: %v", err)
	}
	if state, _ := env.claimState(t, claim.Reference); state == refundReserved {
		t.Fatal("reserved claim stayed unreserved after filing facts returned")
	}
	score := env.readRiskScore(t, claim.Reference)
	if rule := riskRuleForTest(t, score, "ratio_outlier"); !rule.Fired ||
		!strings.Contains(rule.Fact, "refund_minor=20000") {
		t.Fatalf("retried ratio outlier rule = %+v", rule)
	}
	if err := job.RunDaily(t.Context(), ""); err != nil {
		t.Fatalf("second risk scoring retry: %v", err)
	}
	if err := (RefundRiskScoring{}).RunDaily(t.Context(), ""); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty risk scoring job = %v, want unavailable", err)
	}
}
