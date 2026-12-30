package payments

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const testTrustedTraderTier = "tier_2"

type noRegistrationDayRegistry struct{ RegistryFacts }

func TestRefundRiskFactsReadsOptionalRegistrationDay(t *testing.T) {
	t.Parallel()
	claim := RefundClaim{TaxpayerReference: payoutTestTaxpayer}
	var facts risk.Facts
	if err := (refundClaims{}).fillRegistryRiskFact(context.Background(), claim, &facts); err != nil || facts.RegisteredOn != "" {
		t.Fatalf("nil registry fact = %q, %v", facts.RegisteredOn, err)
	}
	if err := (refundClaims{registry: noRegistrationDayRegistry{}}).fillRegistryRiskFact(context.Background(), claim, &facts); err != nil {
		t.Fatalf("registry without optional port = %v", err)
	}
	registered := &payoutTestRegistry{registeredOn: "2024-01-02"}
	if err := (refundClaims{registry: registered}).fillRegistryRiskFact(context.Background(), claim, &facts); err != nil || facts.RegisteredOn != "2024-01-02" {
		t.Fatalf("registration day fact = %q, %v", facts.RegisteredOn, err)
	}
	sentinel := errors.New("registration lookup failed")
	failing := &payoutTestRegistry{registrationErr: sentinel}
	if err := (refundClaims{registry: failing}).fillRegistryRiskFact(context.Background(), claim, &facts); !errors.Is(err, sentinel) {
		t.Fatalf("registration day error = %v, want source error", err)
	}
}

func TestRefundRiskFactsReadsOptionalTrustedTraderTier(t *testing.T) {
	t.Parallel()
	claim := RefundClaim{TaxpayerReference: payoutTestTaxpayer}
	var facts risk.Facts
	if err := (refundClaims{registry: noRegistrationDayRegistry{}}).fillRegistryRiskFact(
		context.Background(), claim, &facts); err != nil || facts.TrustedTraderTier != "" {
		t.Fatalf("registry without trusted trader port = %q, %v", facts.TrustedTraderTier, err)
	}
	tiered := &payoutTestRegistry{trustedTrader: testTrustedTraderTier}
	if err := (refundClaims{registry: tiered}).fillRegistryRiskFact(
		context.Background(), claim, &facts); err != nil || facts.TrustedTraderTier != testTrustedTraderTier {
		t.Fatalf("trusted trader fact = %q, %v", facts.TrustedTraderTier, err)
	}
	sentinel := errors.New("trusted trader lookup failed")
	failing := &payoutTestRegistry{trustedTraderErr: sentinel}
	if err := (refundClaims{registry: failing}).fillRegistryRiskFact(
		context.Background(), claim, &facts); !errors.Is(err, sentinel) {
		t.Fatalf("trusted trader error = %v, want source error", err)
	}
}

func TestAssessReservedRejectsMissingAndInvalidPack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	claim := RefundClaim{Amount: "200.00"}
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if err := (refundClaims{}).assessReserved(ctx, nil, claim, "event", at); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing pack = %v, want unavailable", err)
	}
	bad := &countrypack.Pack{
		FractionalDigits: 2,
		Payments: countrypack.PaymentsPolicy{
			Risk: countrypack.PaymentsRiskPolicy{StructuringBand: "not-money"},
		},
	}
	if err := (refundClaims{pack: bad}).assessReserved(ctx, nil, claim, "event", at); err == nil {
		t.Fatal("invalid risk pack succeeded")
	}
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := (refundClaims{pack: pack}).refundRiskFacts(ctx, nil,
		RefundClaim{Amount: "not-money"}, at); err == nil {
		t.Fatal("invalid claim amount succeeded")
	}
}

func TestRouteRefundRiskLanes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		lane   string
		amount int64
		band   int64
		want   refundRiskRoute
	}{
		{"green inside band", risk.LaneGreen, 20_000, 100_000, refundRiskRoute{State: refundApproved, ApprovedBySystem: true}},
		{"green at band", risk.LaneGreen, 100_000, 100_000, refundRiskRoute{State: refundApproved, ApprovedBySystem: true}},
		{"green above band", risk.LaneGreen, 100_001, 100_000, refundRiskRoute{State: refundPendingApproval}},
		{"green without band", risk.LaneGreen, 1, 0, refundRiskRoute{State: refundPendingApproval}},
		{"amber", risk.LaneAmber, 1, 100_000, refundRiskRoute{State: refundVerifying}},
		{"red", risk.LaneRed, 1, 100_000, refundRiskRoute{
			State: refundVerifying, PauseReason: refundAuditReferralPause, AuditReferred: true,
		}},
		{"unknown lane", "other", 1, 100_000, refundRiskRoute{State: refundVerifying}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := routeRefundRisk(tc.lane, tc.amount, tc.band); got != tc.want {
				t.Fatalf("route %s %d/%d = %+v, want %+v", tc.lane, tc.amount, tc.band, got, tc.want)
			}
		})
	}
}
