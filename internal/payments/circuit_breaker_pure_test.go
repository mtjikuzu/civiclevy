package payments

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func breakerTestPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func TestCircuitBreakerRequestValidation(t *testing.T) {
	t.Parallel()
	pack := breakerTestPack(t)
	cases := []struct {
		name   string
		req    CircuitBreakerRequest
		reason string
		band   string
	}{
		{"pause tax type", CircuitBreakerRequest{Scope: "tax_type", Target: "vat", Kind: "pause"}, "", ""},
		{"tighten lane", CircuitBreakerRequest{Scope: "lane", Target: "green", Kind: "tighten", AutomaticBand: "150.00"}, "", "150.00"},
		{"scope missing", CircuitBreakerRequest{Target: "vat", Kind: "pause"}, circuitBreakerScopeReason, ""},
		{"kind missing", CircuitBreakerRequest{Scope: "tax_type", Target: "vat"}, circuitBreakerKindReason, ""},
		{"target missing", CircuitBreakerRequest{Scope: "tax_type", Kind: "pause"}, circuitBreakerTargetReason, ""},
		{"tax type unknown", CircuitBreakerRequest{Scope: "tax_type", Target: "unknown", Kind: "pause"}, circuitBreakerUnknownTarget, ""},
		{"lane unknown", CircuitBreakerRequest{Scope: "lane", Target: "blue", Kind: "pause"}, circuitBreakerUnknownTarget, ""},
		{"pause band", CircuitBreakerRequest{Scope: "tax_type", Target: "vat", Kind: "pause", AutomaticBand: "10.00"}, circuitBreakerBandPause, ""},
		{"tighten band missing", CircuitBreakerRequest{Scope: "tax_type", Target: "vat", Kind: "tighten"}, circuitBreakerBandRequired, ""},
		{"tighten band invalid", CircuitBreakerRequest{Scope: "tax_type", Target: "vat", Kind: "tighten", AutomaticBand: "not-money"}, circuitBreakerBandInvalid, ""},
		{"tighten band zero", CircuitBreakerRequest{Scope: "tax_type", Target: "vat", Kind: "tighten", AutomaticBand: "0.00"}, circuitBreakerBandInvalid, ""},
		{"tighten band not lower", CircuitBreakerRequest{Scope: "tax_type", Target: "vat", Kind: "tighten", AutomaticBand: "1000.00"}, circuitBreakerBandNotLower, ""},
		{"tighten band above", CircuitBreakerRequest{Scope: "tax_type", Target: "vat", Kind: "tighten", AutomaticBand: "1000.01"}, circuitBreakerBandNotLower, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := validateCircuitBreakerRequest(pack, tc.req)
			if tc.reason != "" {
				var validation *payoutValidationError
				if !errors.As(err, &validation) || validation.Issues[0].Reason != tc.reason {
					t.Fatalf("validation = %v, want %s", err, tc.reason)
				}
				return
			}
			if err != nil || got.AutomaticBand != tc.band {
				t.Fatalf("request = %+v, %v; want band %q", got, err, tc.band)
			}
		})
	}
}

func TestCircuitBreakerValidationWithoutPack(t *testing.T) {
	t.Parallel()
	req := CircuitBreakerRequest{Scope: "tax_type", Target: "vat", Kind: "pause"}
	if _, err := validateCircuitBreakerRequest(nil, req); err == nil {
		t.Fatal("nil pack accepted a tax type breaker")
	}
	tighten := CircuitBreakerRequest{Scope: "lane", Target: "green", Kind: "tighten", AutomaticBand: "10.00"}
	if _, err := validateCircuitBreakerRequest(nil, tighten); err == nil {
		t.Fatal("nil pack accepted a tighten breaker")
	}
}

func TestCircuitBreakerLiftTransitions(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	active := CircuitBreaker{Reference: "CBR-1", State: CircuitBreakerStateActive, Revision: 1}
	requested, err := active.requestLift("commissioner-a", at)
	if err != nil || requested.State != CircuitBreakerStateLiftRequested ||
		requested.LiftRequestedBy != "commissioner-a" || requested.LiftRequestedAt == nil ||
		requested.Revision != 2 {
		t.Fatalf("requested = %+v, %v", requested, err)
	}
	if _, err := requested.requestLift("commissioner-b", at); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("second lift request = %v, want invalid_state", err)
	}
	if _, err := requested.decideLift("commissioner-a", CircuitBreakerDecisionApprove, at); conflictReason(err) != domain.ReasonMakerIsApprover {
		t.Fatalf("maker decision = %v, want maker_is_approver", err)
	}
	approved, err := requested.decideLift("commissioner-b", CircuitBreakerDecisionApprove, at)
	if err != nil || approved.State != CircuitBreakerStateLifted ||
		approved.LiftDecidedBy != "commissioner-b" || approved.LiftDecidedAt == nil {
		t.Fatalf("approved = %+v, %v", approved, err)
	}
	rejected, err := requested.decideLift("commissioner-b", CircuitBreakerDecisionReject, at)
	if err != nil || rejected.State != CircuitBreakerStateActive ||
		rejected.LiftRequestedBy != "" || rejected.LiftDecidedBy != "" {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}
	if _, err := requested.decideLift("commissioner-b", "maybe", at); err == nil {
		t.Fatal("unknown decision accepted")
	}
	if _, err := active.decideLift("commissioner-b", CircuitBreakerDecisionApprove, at); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("decision without request = %v, want invalid_state", err)
	}
}

func TestEvaluateBreakerEffect(t *testing.T) {
	t.Parallel()
	pack := breakerTestPack(t)
	cases := []struct {
		name      string
		breakers  []CircuitBreaker
		taxType   string
		lane      string
		base      int64
		wantPause bool
		wantBand  int64
		wantErr   bool
	}{
		{name: "none", base: 100000, wantBand: 100000},
		{name: "pause matches tax type", breakers: []CircuitBreaker{{Scope: "tax_type", Target: "vat", Kind: "pause", State: CircuitBreakerStateActive}},
			taxType: "vat", lane: "green", base: 100000, wantPause: true, wantBand: 100000},
		{name: "pause lane matches", breakers: []CircuitBreaker{{Scope: "lane", Target: "green", Kind: "pause", State: CircuitBreakerStateActive}},
			taxType: "income_tax", lane: "green", base: 100000, wantPause: true, wantBand: 100000},
		{name: "pause other tax type", breakers: []CircuitBreaker{{Scope: "tax_type", Target: "vat", Kind: "pause", State: CircuitBreakerStateActive}},
			taxType: "income_tax", lane: "green", base: 100000, wantBand: 100000},
		{name: "lifted ignored", breakers: []CircuitBreaker{{Scope: "lane", Target: "green", Kind: "pause", State: CircuitBreakerStateLifted}},
			taxType: "vat", lane: "green", base: 100000, wantBand: 100000},
		{name: "tighten lower", breakers: []CircuitBreaker{{Scope: "tax_type", Target: "vat", Kind: "tighten", AutomaticBand: "150.00", State: CircuitBreakerStateActive}},
			taxType: "vat", lane: "green", base: 100000, wantBand: 15000},
		{name: "tighten minimum", breakers: []CircuitBreaker{
			{Scope: "tax_type", Target: "vat", Kind: "tighten", AutomaticBand: "200.00", State: CircuitBreakerStateActive},
			{Scope: "lane", Target: "green", Kind: "tighten", AutomaticBand: "100.00", State: CircuitBreakerStateLifted},
		}, taxType: "vat", lane: "green", base: 100000, wantBand: 20000},
		{name: "tighten corrupted", breakers: []CircuitBreaker{{Scope: "lane", Target: "green", Kind: "tighten", AutomaticBand: "bad", State: CircuitBreakerStateActive}},
			taxType: "vat", lane: "green", base: 100000, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := evaluateBreakerEffect(pack, tc.breakers, tc.taxType, tc.lane, tc.base)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrUnavailable) {
					t.Fatalf("effect error = %v, want unavailable", err)
				}
				return
			}
			if err != nil || got.pause != tc.wantPause || got.bandMinor != tc.wantBand {
				t.Fatalf("effect = %+v, %v; want %+v", got, err, breakerEffect{pause: tc.wantPause, bandMinor: tc.wantBand})
			}
		})
	}
}

func TestRouteRefundRiskWithBreakers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		lane   string
		amount int64
		band   int64
		pause  bool
		want   refundRiskRoute
	}{
		{"green pause", risk.LaneGreen, 100, 1000, true, refundRiskRoute{State: refundPendingApproval}},
		{"green tightened inside", risk.LaneGreen, 100, 150, false, refundRiskRoute{State: refundApproved, ApprovedBySystem: true}},
		{"green tightened above", risk.LaneGreen, 151, 150, false, refundRiskRoute{State: refundPendingApproval}},
		{"amber unchanged", risk.LaneAmber, 100, 1000, true, refundRiskRoute{State: refundVerifying}},
		{"red unchanged", risk.LaneRed, 100, 1000, true, refundRiskRoute{
			State: refundVerifying, PauseReason: refundAuditReferralPause, AuditReferred: true,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := routeRefundRiskWithBreakers(tc.lane, tc.amount, tc.band, tc.pause); got != tc.want {
				t.Fatalf("route = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCircuitBreakerServiceGuardsAndRoles(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var missing *CircuitBreakerService
	if err := missing.GuardPayoutBatchClaims(ctx, []string{"RFC-1"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil guard = %v, want unavailable", err)
	}
	if _, err := missing.Raise(ctx, breakerActor("commissioner-a"), CircuitBreakerRequest{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil raise = %v, want unavailable", err)
	}
	svc := NewCircuitBreakerService(CircuitBreakerDeps{
		Store: &Store{}, Pack: breakerTestPack(t),
		Clock: clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)),
	})
	other := auth.Principal{ID: "payments-1", Roles: []auth.Role{RolePaymentsOfficer}}
	if _, err := svc.Raise(ctx, other, CircuitBreakerRequest{}); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("non-commissioner raise = %v, want role_missing", err)
	}
	if _, err := svc.List(ctx, other); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("non-commissioner list = %v, want role_missing", err)
	}
	if _, err := svc.RequestLift(ctx, other, "CBR-1"); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("non-commissioner lift = %v, want role_missing", err)
	}
	if _, err := svc.DecideLift(ctx, other, "CBR-1", CircuitBreakerDecisionRequest{}); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("non-commissioner decision = %v, want role_missing", err)
	}
	if err := svc.GuardPayoutBatchClaims(ctx, nil); err != nil {
		t.Fatalf("empty guard = %v, want nil", err)
	}
}

func TestEvaluateBreakerUnknownScopeIgnored(t *testing.T) {
	t.Parallel()
	pack := breakerTestPack(t)
	breakers := []CircuitBreaker{{Scope: "other", Target: "vat", Kind: "pause", State: CircuitBreakerStateActive}}
	got, err := evaluateBreakerEffect(pack, breakers, "vat", "green", 100000)
	if err != nil || got.pause || got.bandMinor != 100000 {
		t.Fatalf("effect = %+v, %v", got, err)
	}
}

func TestCircuitBreakerBandEdgeCases(t *testing.T) {
	t.Parallel()
	pack := breakerTestPack(t)
	pack.Payments.Risk.AutomaticBand = ""
	if _, err := validateCircuitBreakerRequest(pack, CircuitBreakerRequest{
		Scope: "tax_type", Target: "vat", Kind: "tighten", AutomaticBand: "10.00",
	}); err == nil {
		t.Fatal("tighten accepted without a pack automatic band")
	}
	pack.Payments.Risk.AutomaticBand = "not-money"
	if _, err := validateCircuitBreakerRequest(pack, CircuitBreakerRequest{
		Scope: "tax_type", Target: "vat", Kind: "tighten", AutomaticBand: "10.00",
	}); err == nil {
		t.Fatal("tighten accepted over a malformed pack automatic band")
	}
	if _, err := tightenBand(nil, CircuitBreaker{AutomaticBand: "10.00"}, 100); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack tighten = %v, want unavailable", err)
	}
	if _, err := tightenBand(pack, CircuitBreaker{AutomaticBand: "10.00"}, 0); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("zero base tighten = %v, want unavailable", err)
	}
}

func TestEvaluateBreakerUsesLowestTightenBand(t *testing.T) {
	t.Parallel()
	pack := breakerTestPack(t)
	breakers := []CircuitBreaker{
		{Scope: "tax_type", Target: "vat", Kind: "tighten", AutomaticBand: "300.00", State: CircuitBreakerStateActive},
		{Scope: "lane", Target: "green", Kind: "tighten", AutomaticBand: "200.00", State: CircuitBreakerStateActive},
	}
	got, err := evaluateBreakerEffect(pack, breakers, "vat", "green", 100000)
	if err != nil || got.bandMinor != 20000 || got.pause {
		t.Fatalf("effect = %+v, %v", got, err)
	}
}

func TestSurgeWatchRejectsBadCheckpoint(t *testing.T) {
	t.Parallel()
	watch := surgeWatch{pack: breakerTestPack(t)}
	if _, err := watch.next(t.Context(), nil, JobRun{Checkpoint: "bad"}); err == nil {
		t.Fatal("invalid surge checkpoint accepted")
	}
}

func TestSurgeCheckpointParsing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"tax:vat", "vat", false},
		{"tax:", "", true},
		{"other:vat", "", true},
	}
	for _, tc := range cases {
		got, err := surgeCheckpoint(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("surgeCheckpoint(%q) = %q, %v; want %q err=%t", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}
