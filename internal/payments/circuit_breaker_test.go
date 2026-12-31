package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

func breakerActor(id string) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{auth.RoleCommissioner}}
}

func newBreakerService(env *riskClaimEnv) *CircuitBreakerService {
	return NewCircuitBreakerService(CircuitBreakerDeps{
		Store: env.svc.store, Pack: env.svc.pack, Clock: env.svc.clock,
	})
}

func raiseBreaker(t *testing.T, svc *CircuitBreakerService, actor auth.Principal,
	req CircuitBreakerRequest,
) CircuitBreaker {
	t.Helper()
	breaker, err := svc.Raise(t.Context(), actor, req)
	if err != nil {
		t.Fatalf("raise breaker: %v", err)
	}
	return breaker
}

func parseBreaker(t *testing.T, rec *httptest.ResponseRecorder, status int) CircuitBreaker {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("response = %d %s, want %d", rec.Code, rec.Body, status)
	}
	var breaker CircuitBreaker
	if err := json.Unmarshal(rec.Body.Bytes(), &breaker); err != nil {
		t.Fatalf("decode breaker: %v", err)
	}
	return breaker
}

func TestPauseBreakerKeepsGreenVATClaimPendingApproval(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	svc := newBreakerService(env)
	raiseBreaker(t, svc, breakerActor("commissioner-a"), CircuitBreakerRequest{
		Scope: CircuitBreakerScopeTaxType, Target: "vat", Kind: CircuitBreakerKindPause,
	})
	env.seedEarlierClaim(t, "RFC-EARLIER-P5F", env.svc.clock.Now().Add(-48*time.Hour))
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)

	state, approved := env.claimState(t, claim.Reference)
	if state != refundPendingApproval || approved {
		t.Fatalf("paused claim state = %q approved=%t, want pending_approval false", state, approved)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.instruction
		WHERE message='refund_approved' AND reference=$1`, claim.Reference); got != 0 {
		t.Fatalf("paused claim refund_approved instructions = %d, want 0", got)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.refund_claim WHERE reference=$1`, claim.Reference); got != 1 {
		t.Fatalf("paused claim rows = %d, want claim kept", got)
	}
}

func TestPauseBreakerLeavesOtherTaxTypeAutoApproved(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, func(pack *countrypack.Pack) {
		pack.Payments.Refunds.TaxTypes["income_tax"] = pack.Payments.Refunds.TaxTypes["vat"]
	})
	env.ledger.balance.Accounts[0].TaxType = "income_tax"
	svc := newBreakerService(env)
	raiseBreaker(t, svc, breakerActor("commissioner-a"), CircuitBreakerRequest{
		Scope: CircuitBreakerScopeTaxType, Target: "vat", Kind: CircuitBreakerKindPause,
	})
	env.seedEarlierClaim(t, "RFC-EARLIER-P5F", env.svc.clock.Now().Add(-48*time.Hour))
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)

	state, approved := env.claimState(t, claim.Reference)
	if state != refundApproved || !approved {
		t.Fatalf("other tax type state = %q approved=%t, want approved true", state, approved)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.instruction
		WHERE message='refund_approved' AND reference=$1`, claim.Reference); got != 1 {
		t.Fatalf("other tax type refund_approved instructions = %d, want 1", got)
	}
}

func TestTightenBreakerLowersAutomaticBand(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	svc := newBreakerService(env)
	raiseBreaker(t, svc, breakerActor("commissioner-a"), CircuitBreakerRequest{
		Scope: CircuitBreakerScopeTaxType, Target: "vat",
		Kind: CircuitBreakerKindTighten, AutomaticBand: "100.00",
	})
	env.seedEarlierClaim(t, "RFC-EARLIER-P5F", env.svc.clock.Now().Add(-48*time.Hour))
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)

	state, approved := env.claimState(t, claim.Reference)
	if state != refundPendingApproval || approved {
		t.Fatalf("tightened claim state = %q approved=%t, want pending_approval false", state, approved)
	}
}

func approvedSystemClaim(t *testing.T, env *riskClaimEnv) RefundClaim {
	t.Helper()
	env.seedEarlierClaim(t, "RFC-EARLIER-P5F", env.svc.clock.Now().Add(-48*time.Hour))
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)
	state, approved := env.claimState(t, claim.Reference)
	if state != refundApproved || !approved {
		t.Fatalf("claim state = %q approved=%t, want system approved", state, approved)
	}
	return claim
}

func TestPauseBreakerHoldsEarlierApprovedClaimOnPayoutBatch(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	claim := approvedSystemClaim(t, env)
	svc := newBreakerService(env)
	breaker := raiseBreaker(t, svc, breakerActor("commissioner-a"), CircuitBreakerRequest{
		Scope: CircuitBreakerScopeTaxType, Target: "vat", Kind: CircuitBreakerKindPause,
	})
	err := svc.GuardPayoutBatchClaims(t.Context(), []string{claim.Reference})
	fields, ok := api.ConflictFields(err)
	if !ok || conflictReason(err) != domain.ReasonBreakerActive || len(fields) != 1 ||
		!strings.Contains(fields[0].Detail, claim.Reference) {
		t.Fatalf("payout guard = %v (%+v), want breaker_active naming %s", err, fields, claim.Reference)
	}
	requested, err := svc.RequestLift(t.Context(), breakerActor("commissioner-a"), breaker.Reference)
	if err != nil || requested.State != CircuitBreakerStateLiftRequested {
		t.Fatalf("lift request = %+v, %v", requested, err)
	}
	lifted, err := svc.DecideLift(t.Context(), breakerActor("commissioner-b"),
		breaker.Reference, CircuitBreakerDecisionRequest{Decision: CircuitBreakerDecisionApprove})
	if err != nil || lifted.State != CircuitBreakerStateLifted {
		t.Fatalf("lift decision = %+v, %v", lifted, err)
	}
	if err := svc.GuardPayoutBatchClaims(t.Context(), []string{claim.Reference}); err != nil {
		t.Fatalf("guard after lift = %v, want nil", err)
	}
}

func TestPauseBreakerReleasesPayoutBatchAfterOfficerApproval(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	claim := approvedSystemClaim(t, env)
	svc := newBreakerService(env)
	raiseBreaker(t, svc, breakerActor("commissioner-a"), CircuitBreakerRequest{
		Scope: CircuitBreakerScopeLane, Target: "green", Kind: CircuitBreakerKindPause,
	})
	if err := svc.GuardPayoutBatchClaims(t.Context(), []string{claim.Reference}); conflictReason(err) != domain.ReasonBreakerActive {
		t.Fatalf("lane pause guard = %v, want breaker_active", err)
	}
	if _, err := env.svc.store.Exec(t.Context(), `UPDATE payments.refund_claim
		SET approved_by_system=false WHERE reference=$1`, claim.Reference); err != nil {
		t.Fatalf("mark officer approved: %v", err)
	}
	if err := svc.GuardPayoutBatchClaims(t.Context(), []string{claim.Reference}); err != nil {
		t.Fatalf("guard after officer approval = %v, want nil", err)
	}
	if err := svc.GuardPayoutBatchClaims(t.Context(), []string{"RFC-MISSING"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing claim guard = %v, want not found", err)
	}
}

func TestCircuitBreakerHTTPRaisesListsAndValidates(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	svc := newBreakerService(env)
	h := NewCircuitBreakerHandler(svc)
	actor := breakerActor("commissioner-a")
	body := `{"scope":"tax_type","target":"vat","kind":"pause","reason":"Review volume."}`
	created := parseBreaker(t, payoutHTTP(t, h, actor, http.MethodPost, RefundCircuitBreakersPath, body), http.StatusCreated)
	if created.Reference == "" || created.State != CircuitBreakerStateActive || created.RaisedBy != actor.ID {
		t.Fatalf("created breaker = %+v", created)
	}
	list := payoutHTTP(t, h, actor, http.MethodGet, RefundCircuitBreakersPath, "")
	var breakers []CircuitBreaker
	if list.Code != http.StatusOK || json.Unmarshal(list.Body.Bytes(), &breakers) != nil ||
		len(breakers) != 1 || breakers[0].Reference != created.Reference {
		t.Fatalf("list = %d %s", list.Code, list.Body)
	}
	assertBreakerProblems(t, h, actor)
}

func assertBreakerProblems(t *testing.T, h http.Handler, actor auth.Principal) {
	t.Helper()
	invalidBody := `{"scope":"lane","target":"vat","kind":"pause"}`
	assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{
		method: http.MethodPost, path: RefundCircuitBreakersPath, body: invalidBody,
		status: http.StatusUnprocessableEntity, reason: circuitBreakerUnknownTarget,
	})
	assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{
		method: http.MethodPost, path: RefundCircuitBreakersPath, body: "{",
		status: http.StatusBadRequest,
	})
	duplicate := `{"scope":"tax_type","target":"vat","kind":"pause"}`
	assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{
		method: http.MethodPost, path: RefundCircuitBreakersPath, body: duplicate,
		status: http.StatusConflict, reason: string(domain.ReasonBreakerActive),
	})
	assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{
		method: http.MethodGet, path: RefundCircuitBreakersPath + "/extra", status: http.StatusNotFound,
	})
	other := auth.Principal{ID: "payments-1", Roles: []auth.Role{RolePaymentsOfficer}}
	assertPayoutHTTPProblem(t, h, other, payoutHTTPProblemCase{
		method: http.MethodGet, path: RefundCircuitBreakersPath,
		status: http.StatusForbidden, reason: string(domain.ReasonRoleMissing),
	})
	assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{
		method: http.MethodPut, path: RefundCircuitBreakersPath, status: http.StatusMethodNotAllowed,
	})
	assertPayoutHTTPProblem(t, h, auth.Principal{}, payoutHTTPProblemCase{
		method: http.MethodGet, path: RefundCircuitBreakersPath, status: http.StatusUnauthorized,
	})
	unavailable := NewCircuitBreakerHandler(nil)
	assertPayoutHTTPProblem(t, unavailable, actor, payoutHTTPProblemCase{
		method: http.MethodGet, path: RefundCircuitBreakersPath, status: http.StatusServiceUnavailable,
	})
}

func TestCircuitBreakerLiftNeedsSecondCommissioner(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	svc := newBreakerService(env)
	h := NewCircuitBreakerHandler(svc)
	first := breakerActor("commissioner-a")
	second := breakerActor("commissioner-b")
	created := parseBreaker(t, payoutHTTP(t, h, first, http.MethodPost, RefundCircuitBreakersPath,
		`{"scope":"tax_type","target":"vat","kind":"pause"}`), http.StatusCreated)
	liftPath := strings.Replace(RefundCircuitBreakerLiftPath, "{breaker}", created.Reference, 1)
	decisionPath := liftPath + "/decision"
	requested := parseBreaker(t, payoutHTTP(t, h, first, http.MethodPost, liftPath, ""), http.StatusOK)
	if requested.State != CircuitBreakerStateLiftRequested || requested.LiftRequestedBy != first.ID {
		t.Fatalf("lift request = %+v", requested)
	}
	assertPayoutHTTPProblem(t, h, first, payoutHTTPProblemCase{
		method: http.MethodPost, path: decisionPath, body: `{"decision":"approve"}`,
		status: http.StatusForbidden, reason: string(domain.ReasonMakerIsApprover),
	})
	assertPayoutHTTPProblem(t, h, second, payoutHTTPProblemCase{
		method: http.MethodPost, path: decisionPath, body: `{"decision":"maybe"}`,
		status: http.StatusUnprocessableEntity, reason: circuitBreakerDecisionReason,
	})
	lifted := parseBreaker(t, payoutHTTP(t, h, second, http.MethodPost, decisionPath,
		`{"decision":"approve"}`), http.StatusOK)
	if lifted.State != CircuitBreakerStateLifted || lifted.LiftDecidedBy != second.ID {
		t.Fatalf("lifted breaker = %+v", lifted)
	}
	assertBreakingHTTPEdgeCases(t, h, first, liftPath, decisionPath)
}

func assertBreakingHTTPEdgeCases(t *testing.T, h http.Handler, actor auth.Principal,
	liftPath, decisionPath string,
) {
	t.Helper()
	assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{
		method: http.MethodPost, path: liftPath, status: http.StatusConflict,
		reason: string(domain.ReasonInvalidState),
	})
	assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{
		method: http.MethodPost, path: decisionPath, body: `{"decision":"approve"}`,
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	missing := "/api/v1/refund-circuit-breakers/CBR-MISSING"
	assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{
		method: http.MethodPost, path: missing + "/lift", status: http.StatusNotFound,
	})
	assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{
		method: http.MethodPost, path: missing + "/lift/decision", body: `{"decision":"approve"}`,
		status: http.StatusNotFound,
	})
}

func TestCircuitBreakerLiftRejectKeepsBreakerActive(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	svc := newBreakerService(env)
	created := raiseBreaker(t, svc, breakerActor("commissioner-a"), CircuitBreakerRequest{
		Scope: CircuitBreakerScopeLane, Target: "green", Kind: CircuitBreakerKindPause,
	})
	if _, err := svc.RequestLift(t.Context(), breakerActor("commissioner-a"), created.Reference); err != nil {
		t.Fatalf("lift request: %v", err)
	}
	rejected, err := svc.DecideLift(t.Context(), breakerActor("commissioner-b"),
		created.Reference, CircuitBreakerDecisionRequest{Decision: CircuitBreakerDecisionReject})
	if err != nil || rejected.State != CircuitBreakerStateActive || rejected.LiftRequestedBy != "" {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}
	if _, err := svc.DecideLift(t.Context(), breakerActor("commissioner-b"),
		created.Reference, CircuitBreakerDecisionRequest{Decision: CircuitBreakerDecisionApprove}); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("second decision = %v, want invalid_state", err)
	}
}

func seedSurgeClaim(t *testing.T, env *riskClaimEnv, reference, taxType string, at time.Time) {
	t.Helper()
	_, err := env.svc.store.Exec(context.Background(), `INSERT INTO payments.refund_claim
		(reference, taxpayer, account_reference, tax_type, payout_account_reference,
		 amount_minor, currency, fractional_digits, intake, state, refusal_reason,
		 requested_by, created_at, pack_version, revision)
		VALUES ($1, $2, $3, $4, $5, 1000, $6, $7, 'claim', 'refused', 'journal_lock_active',
		 'surge-test', $8, $9, 1)`, reference, payoutTestTaxpayer, refundTestAccount, taxType,
		env.account.Reference, env.svc.pack.Currency, env.svc.pack.FractionalDigits, at,
		env.svc.pack.Edition)
	if err != nil {
		t.Fatalf("seed surge claim: %v", err)
	}
}

func TestSurgeWatchAlertsAboveBaselineWithoutRaisingBreaker(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	env.svc.pack.Payments.SurgeWatch.BaselineClaims = 1
	now := env.svc.clock.Now().UTC()
	seedSurgeClaim(t, env, "RFC-SURGE-1", "vat", now.Add(-30*time.Minute))
	seedSurgeClaim(t, env, "RFC-SURGE-2", "vat", now.Add(-10*time.Minute))
	seedSurgeClaim(t, env, "RFC-SURGE-3", "income_tax", now.Add(-20*time.Minute))
	seedSurgeClaim(t, env, "RFC-SURGE-4", "vat", now.Add(-2*time.Hour))
	service, err := NewJobService(t.Context(), env.svc.store, env.svc.clock)
	if err != nil {
		t.Fatal(err)
	}
	service.SetPack(env.svc.pack)
	if err := service.RunHourly(t.Context(), JobSurgeWatch, now); err != nil {
		t.Fatal(err)
	}
	if err := service.RunHourly(t.Context(), JobSurgeWatch, now); err != nil {
		t.Fatal(err)
	}
	assertSurgeAlertRecorded(t, env)
	if got := env.count(t, `SELECT count(*) FROM payments.circuit_breaker`); got != 0 {
		t.Fatalf("surge watch raised %d breakers, want 0", got)
	}
}

func assertSurgeAlertRecorded(t *testing.T, env *riskClaimEnv) {
	t.Helper()
	if got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind=$1 AND action=$2 AND target LIKE 'surge:vat:%'`,
		surgeAlertTargetKind, surgeAlertAction); got != 1 {
		t.Fatalf("surge alerts = %d, want 1", got)
	}
	if got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind=$1 AND action=$2 AND metadata->>'tax_type'='vat'
		  AND (metadata->>'claim_count')::bigint=2 AND (metadata->>'baseline')::bigint=1`,
		surgeAlertTargetKind, surgeAlertAction); got != 1 {
		t.Fatalf("surge alert metadata rows = %d, want 1", got)
	}
	if got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind=$1 AND metadata->>'tax_type'='income_tax'`,
		surgeAlertTargetKind); got != 0 {
		t.Fatalf("income_tax surge alerts = %d, want 0", got)
	}
}

func TestSurgeWatchQuietAtBaseline(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	env.svc.pack.Payments.SurgeWatch.BaselineClaims = 5
	now := env.svc.clock.Now().UTC()
	for i := range 3 {
		seedSurgeClaim(t, env, fmt.Sprintf("RFC-QUIET-%d", i), "vat", now.Add(-time.Duration(i+1)*time.Minute))
	}
	service, err := NewJobService(t.Context(), env.svc.store, env.svc.clock)
	if err != nil {
		t.Fatal(err)
	}
	service.SetPack(env.svc.pack)
	if err := service.RunHourly(t.Context(), JobSurgeWatch, now); err != nil {
		t.Fatal(err)
	}
	if got := env.count(t, `SELECT count(*) FROM core.history_record WHERE target_kind=$1`,
		surgeAlertTargetKind); got != 0 {
		t.Fatalf("below baseline alerts = %d, want 0", got)
	}
}

func TestCircuitBreakerRaiseReplaysIdempotencyKey(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	svc := newBreakerService(env)
	h := NewCircuitBreakerHandler(svc)
	actor := breakerActor("commissioner-a")
	body := `{"scope":"tax_type","target":"vat","kind":"pause"}`
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, RefundCircuitBreakersPath,
			strings.NewReader(body))
		req = req.WithContext(auth.WithPrincipal(req.Context(), actor))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(idempotency.HeaderKey, "breaker-replay")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	first := parseBreaker(t, post(), http.StatusCreated)
	replay := parseBreaker(t, post(), http.StatusCreated)
	if replay.Reference != first.Reference || env.count(t, `SELECT count(*) FROM payments.circuit_breaker`) != 1 {
		t.Fatalf("replayed breaker = %+v, first %+v", replay, first)
	}
}

func TestCircuitBreakerLiftAcceptsRefundApprover(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	svc := newBreakerService(env)
	h := NewCircuitBreakerHandler(svc)
	created := parseBreaker(t, payoutHTTP(t, h, breakerActor("commissioner-a"), http.MethodPost,
		RefundCircuitBreakersPath, `{"scope":"tax_type","target":"vat","kind":"pause"}`), http.StatusCreated)
	approver := func(id string) auth.Principal {
		return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{RoleRefundApprover}}
	}
	liftPath := strings.Replace(RefundCircuitBreakerLiftPath, "{breaker}", created.Reference, 1)
	requested := parseBreaker(t, payoutHTTP(t, h, approver("approver-a"), http.MethodPost, liftPath, ""),
		http.StatusOK)
	if requested.State != CircuitBreakerStateLiftRequested {
		t.Fatalf("approver lift request = %+v", requested)
	}
	self := payoutHTTP(t, h, approver("approver-a"), http.MethodPost, liftPath+"/decision",
		`{"decision":"approve"}`)
	if self.Code != http.StatusForbidden || !strings.Contains(self.Body.String(), string(domain.ReasonMakerIsApprover)) {
		t.Fatalf("self lift decision = %d %s, want maker_is_approver", self.Code, self.Body)
	}
	lifted := parseBreaker(t, payoutHTTP(t, h, approver("approver-b"), http.MethodPost,
		liftPath+"/decision", `{"decision":"approve"}`), http.StatusOK)
	if lifted.State != CircuitBreakerStateLifted {
		t.Fatalf("second approver decision = %+v", lifted)
	}
}
