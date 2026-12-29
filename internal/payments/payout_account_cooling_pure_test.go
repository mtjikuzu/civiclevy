package payments

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestRefundDestinationEligibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state          string
		refusal, pause domain.Code
	}{
		{PayoutAccountStateVerified, "", ""},
		{PayoutAccountStateCoolingOff, domain.ReasonPayoutAccountCoolingOff, domain.ReasonPayoutAccountCoolingOff},
		{PayoutAccountStateSuspended, domain.ReasonAccountSuspended, ""},
		{PayoutAccountStateSuperseded, domain.ReasonPayoutAccountUnverified, ""},
		{PayoutAccountStateVerifying, domain.ReasonPayoutAccountUnverified, ""},
		{PayoutAccountStateUnverified, domain.ReasonPayoutAccountUnverified, ""},
	} {
		dest := RefundDestination{State: tc.state}
		if conflictReason(dest.RequireVerified()) != tc.refusal || dest.PauseReason() != tc.pause {
			t.Errorf("destination %s: refusal=%v pause=%q", tc.state, dest.RequireVerified(), dest.PauseReason())
		}
	}
}

func TestCoolingUsesLocalDaysAndOnlyAppliesToReplacements(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{Timezone: "Etc/GMT-2"}
	at := time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		days              int
		old, state, until string
	}{
		{0, "prior", PayoutAccountStateVerified, ""},
		{10, "", PayoutAccountStateVerified, ""},
		{10, "prior", PayoutAccountStateCoolingOff, "2026-12-11"},
	} {
		pack.Payments.PayoutAccounts.CoolingDays = tc.days
		got := replacementTransition(pack, at, tc.old)
		if got.state != tc.state || got.until != tc.until {
			t.Errorf("%+v: got %+v", tc, got)
		}
	}
}

func TestCoolingJobRequiresRuntime(t *testing.T) {
	t.Parallel()
	if err := (PayoutAccountCooling{}).RunDaily(t.Context(), ""); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unconfigured job returned %v", err)
	}
}
