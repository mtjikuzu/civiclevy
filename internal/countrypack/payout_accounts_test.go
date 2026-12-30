package countrypack

import (
	"strings"
	"testing"
)

func TestPaymentsPayoutAccountsScheme(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if !pack.Payments.PayoutAccounts.MatchesIdentifier("PAYOUT000001") {
		t.Fatal("reference payout account scheme rejected a valid identifier")
	}
	if pack.Payments.PayoutAccounts.MatchesIdentifier("PAYOUT-1") {
		t.Fatal("reference payout account scheme accepted an invalid identifier")
	}
	if got := pack.Payments.PayoutAccounts.VerificationAttemptLimit(); got != 3 {
		t.Fatalf("reference verification attempt limit = %d, want 3", got)
	}
	if got := (PayoutAccountsPolicy{}).VerificationAttemptLimit(); got != DefaultPayoutAccountVerificationAttempts {
		t.Fatalf("default verification attempt limit = %d, want %d", got, DefaultPayoutAccountVerificationAttempts)
	}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing", func(m map[string]any) { delete(obj(m, "payments"), "payoutAccounts") }},
		{"empty format", func(m map[string]any) {
			obj(obj(m, "payments"), "payoutAccounts")["format"] = map[string]any{}
		}},
		{"unsupported segment", func(m map[string]any) {
			obj(obj(obj(m, "payments"), "payoutAccounts"), "format")["segments"] = []any{
				map[string]any{"kind": "unknown", "length": 4},
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "payments.payoutAccounts.format", "")
		})
	}
}

func TestNegativePayoutVerificationAttemptsRefuseLoad(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		obj(obj(m, "payments"), "payoutAccounts")["verificationAttempts"] = -1
	})
	assertNamedFailure(t, err, "payments.payoutAccounts.verificationAttempts", "")
}

func TestPaymentsPayoutAccountThirdPartyBases(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for _, basis := range []string{"estate", "trust", "court_appointed_liquidator"} {
		if !pack.Payments.PayoutAccounts.AllowsThirdPartyBasis(basis) {
			t.Fatalf("reference pack rejected third-party basis %q", basis)
		}
	}
	if pack.Payments.PayoutAccounts.AllowsThirdPartyBasis("other") {
		t.Fatal("reference pack accepted an unconfigured third-party basis")
	}
	review, err := pack.PaymentsApproval("third_party_account")
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Schedule.Chain) != 1 || review.Schedule.Chain[0].Role != "payments_officer" ||
		review.Schedule.Chain[0].Minimum != 2 {
		t.Fatalf("third-party approval chain = %+v", review.Schedule.Chain)
	}
}

func TestInvalidThirdPartyBasesRefuseLoad(t *testing.T) {
	t.Parallel()
	for name, bases := range map[string][]any{
		"invalid code": {"Estate"},
		"blank code":   {" "},
		"duplicate":    {"estate", "estate"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				obj(obj(m, "payments"), "payoutAccounts")["thirdPartyBases"] = bases
			})
			if err == nil || !strings.Contains(err.Error(), "payments.payoutAccounts.thirdPartyBases") {
				t.Fatalf("load error = %v, want third-party bases failure", err)
			}
		})
	}
}

func TestPayoutAccountSharedLimits(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if pack.Payments.PayoutAccounts.SharedAccountLimit(PartyKindIndividual) != 1 ||
		pack.Payments.PayoutAccounts.SharedAccountLimit(PartyKindOrganisation) != 1 {
		t.Fatalf("reference shared limits = %+v", pack.Payments.PayoutAccounts.SharedAccountLimits)
	}
	if got := (PayoutAccountsPolicy{}).SharedAccountLimit(PartyKindOrganisation); got != DefaultSharedPayoutAccountLimit {
		t.Fatalf("default shared limit = %d, want %d", got, DefaultSharedPayoutAccountLimit)
	}
	review, err := pack.PaymentsApproval("payout_account_link")
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Schedule.Chain) != 1 || review.Schedule.Chain[0].Role != "payments_officer" ||
		review.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("payout account link approval chain = %+v", review.Schedule.Chain)
	}
	for name, limits := range map[string]map[string]any{
		"unknown kind": {"other": 1},
		"zero limit":   {PartyKindOrganisation: 0},
		"negative":     {PartyKindIndividual: -1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				obj(obj(m, "payments"), "payoutAccounts")["sharedAccountLimits"] = limits
			})
			assertNamedFailure(t, err, "payments.payoutAccounts.sharedAccountLimits", "")
		})
	}
}

func TestPayoutCoolingPolicy(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		obj(obj(m, "payments"), "payoutAccounts")["coolingDays"] = -1
	})
	assertNamedFailure(t, err, "payments.payoutAccounts.coolingDays", "")
	pack, err := loadMutated(t, func(m map[string]any) {
		delete(obj(obj(m, "payments"), "payoutAccounts"), "coolingDays")
	})
	if err != nil || pack.Payments.PayoutAccounts.CoolingDays != 0 {
		t.Fatalf("omitted cooling period should preserve immediate verification: %v", err)
	}
}

func TestPayoutCoolingNeedsBothAlerts(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		delete(obj(m, "notices"), NoticePayoutAccountChanged)
	})
	assertNamedFailure(t, err, "notices."+NoticePayoutAccountChanged, "")
}
