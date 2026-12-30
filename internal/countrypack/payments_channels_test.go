package countrypack

import (
	"strings"
	"testing"
	"time"
)

const (
	chSetting        = "payments.channels"
	chOverlapSetting = "payments.channelReplacementOverlapDays"
	chKindMobile     = "mobile_money"
	chProviderA      = "example_mobile"
	chProviderB      = "other_mobile"
	chDayStart       = "2026-01-01"
	chBank           = "collections"
	chAlpha          = "mobile_alpha"
	chBeta           = "mobile_beta"
)

func chList(m map[string]any) []any {
	return arr(obj(m, "payments"), "channels")
}

func chPayments(m map[string]any) map[string]any {
	return obj(m, "payments")
}

func chEntry(code, kind, provider, effective, sunset, replaces string) map[string]any {
	entry := map[string]any{
		"code": code, "kind": kind, "provider": provider,
		"bankAccount": chBank, "callbackClears": true, "effectiveDay": effective,
	}
	if sunset != "" {
		entry["sunsetDay"] = sunset
	}
	if replaces != "" {
		entry["replaces"] = replaces
	}
	return entry
}

func chSet(channels ...any) func(map[string]any) {
	return func(m map[string]any) {
		chPayments(m)["channels"] = channels
		chPayments(m)["channelReplacementOverlapDays"] = 7
	}
}

func TestReferencePackDefinesGenericPaymentChannels(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, channel := range pack.Payments.Channels {
		kinds[channel.Kind] = true
		if channel.Code == "" || channel.Provider == "" || channel.BankAccount == "" {
			t.Errorf("incomplete reference channel: %+v", channel)
		}
	}
	for _, kind := range []string{
		PaymentChannelBankTransfer, PaymentChannelMobileMoney, PaymentChannelOpenBanking,
		PaymentChannelCard, PaymentChannelCash, PaymentChannelCheque,
	} {
		if !kinds[kind] {
			t.Errorf("reference pack is missing channel kind %q", kind)
		}
	}
	if pack.Payments.ChannelReplacementOverlapDays != 7 {
		t.Fatalf("channelReplacementOverlapDays = %d, want 7", pack.Payments.ChannelReplacementOverlapDays)
	}
}

func TestPaymentChannelsAreOptional(t *testing.T) {
	t.Parallel()
	if _, err := loadMutated(t, func(m map[string]any) {
		delete(chPayments(m), "channels")
		delete(chPayments(m), "channelReplacementOverlapDays")
	}); err != nil {
		t.Fatalf("pack without payment channels = %v", err)
	}
}

func TestPaymentChannelsRejectInvalidConfiguration(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setting string
		mutate  func(map[string]any)
	}{
		{"missing code", chSetting, func(m map[string]any) { chList(m)[0].(map[string]any)["code"] = "" }},
		{"duplicate code", chSetting, func(m map[string]any) {
			chList(m)[1].(map[string]any)["code"] = chList(m)[0].(map[string]any)["code"]
		}},
		{"unknown kind", chSetting, func(m map[string]any) { chList(m)[0].(map[string]any)["kind"] = "crypto" }},
		{"missing provider", chSetting, func(m map[string]any) { chList(m)[0].(map[string]any)["provider"] = " " }},
		{"unknown bank account", chSetting, func(m map[string]any) { chList(m)[0].(map[string]any)["bankAccount"] = "missing" }},
		{"invalid effective day", chSetting, func(m map[string]any) { chList(m)[0].(map[string]any)["effectiveDay"] = "bad" }},
		{"invalid sunset day", chSetting, func(m map[string]any) {
			chList(m)[0].(map[string]any)["sunsetDay"] = "bad"
		}},
		{"sunset before effective", chSetting, func(m map[string]any) {
			chList(m)[0].(map[string]any)["sunsetDay"] = "2025-12-31"
		}},
		{"self replacement", chSetting, func(m map[string]any) {
			entry := chList(m)[0].(map[string]any)
			entry["replaces"] = entry["code"]
		}},
		{"unknown replacement", chSetting, func(m map[string]any) {
			chList(m)[0].(map[string]any)["replaces"] = "missing"
		}},
		{"negative settlement days", chSetting, func(m map[string]any) {
			chList(m)[0].(map[string]any)["settlementDays"] = -1
		}},
		{"shared clearing account", chSetting, func(m map[string]any) {
			chList(m)[0].(map[string]any)["settlementDays"] = 1
		}},
		{"negative overlap days", chOverlapSetting, func(m map[string]any) {
			chPayments(m)["channelReplacementOverlapDays"] = -1
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.setting, "")
		})
	}
}

func TestPaymentChannelsAllowReplacementOverlapWithinLimit(t *testing.T) {
	t.Parallel()
	if _, err := loadMutated(t, chSet(
		chEntry(chAlpha, chKindMobile, chProviderA, chDayStart, "2026-01-04", ""),
		chEntry(chBeta, chKindMobile, chProviderA, chDayStart, "", chAlpha),
	)); err != nil {
		t.Fatalf("replacement with 3 day overlap and limit 7 = %v", err)
	}
}

func TestPaymentChannelsConflictRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		channels []any
		wantCode []string
	}{
		{
			name: "same kind and provider without replacement",
			channels: []any{
				chEntry(chAlpha, chKindMobile, chProviderA, chDayStart, "", ""),
				chEntry(chBeta, chKindMobile, chProviderA, chDayStart, "", ""),
			},
			wantCode: []string{chAlpha, chBeta},
		},
		{
			name: "same kind different provider",
			channels: []any{
				chEntry(chAlpha, chKindMobile, chProviderA, chDayStart, "", ""),
				chEntry(chBeta, chKindMobile, chProviderB, chDayStart, "", ""),
			},
		},
		{
			name: "different kind same provider",
			channels: []any{
				chEntry(chAlpha, chKindMobile, chProviderA, chDayStart, "", ""),
				chEntry(chBeta, PaymentChannelCard, chProviderA, chDayStart, "", ""),
			},
		},
		{
			name: "adjacent channels do not overlap",
			channels: []any{
				chEntry(chAlpha, chKindMobile, chProviderA, chDayStart, "2026-01-10", ""),
				chEntry(chBeta, chKindMobile, chProviderA, "2026-01-10", "", ""),
			},
		},
		{
			name: "replacement overlap over limit",
			channels: []any{
				chEntry(chAlpha, chKindMobile, chProviderA, chDayStart, "2026-01-09", ""),
				chEntry(chBeta, chKindMobile, chProviderA, chDayStart, "", chAlpha),
			},
			wantCode: []string{chAlpha, chBeta},
		},
		{
			name: "replacement overlap at limit",
			channels: []any{
				chEntry(chAlpha, chKindMobile, chProviderA, chDayStart, "2026-01-08", ""),
				chEntry(chBeta, chKindMobile, chProviderA, chDayStart, "", chAlpha),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, chSet(tc.channels...))
			if len(tc.wantCode) == 0 {
				if err != nil {
					t.Fatalf("load = %v, want success", err)
				}
				return
			}
			assertNamedFailure(t, err, chSetting, "")
			for _, code := range tc.wantCode {
				if !strings.Contains(err.Error(), code) {
					t.Fatalf("error %q does not name channel %q", err, code)
				}
			}
		})
	}
}

func TestPaymentChannelStateBoundaries(t *testing.T) {
	t.Parallel()
	channel := PaymentChannel{EffectiveDay: "2026-01-10", SunsetDay: "2026-01-20"}
	cases := []struct {
		name, day, want string
	}{
		{"before effective", "2026-01-09", PaymentChannelStateNotYetInEffect},
		{"effective day", "2026-01-10", PaymentChannelStateInEffect},
		{"day before sunset", "2026-01-19", PaymentChannelStateInEffect},
		{"sunset day", "2026-01-20", PaymentChannelStateEnded},
		{"after sunset", "2026-01-21", PaymentChannelStateEnded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := channel.State(tc.day); got != tc.want {
				t.Fatalf("State(%s) = %q, want %q", tc.day, got, tc.want)
			}
		})
	}
	open := PaymentChannel{EffectiveDay: "2026-01-10"}
	if got := open.State("2035-12-31"); got != PaymentChannelStateInEffect {
		t.Fatalf("open-ended State = %q, want %q", got, PaymentChannelStateInEffect)
	}
}

func TestPaymentChannelInEffect(t *testing.T) {
	t.Parallel()
	channel := PaymentChannel{Code: chAlpha, EffectiveDay: chDayStart, SunsetDay: "2026-01-31"}
	configured := &Pack{Payments: PaymentsPolicy{Channels: []PaymentChannel{channel}}}
	cases := []struct {
		name string
		pack *Pack
		code string
		day  string
		want bool
	}{
		{"in effect", configured, chAlpha, "2026-01-15", true},
		{"effective day", configured, chAlpha, chDayStart, true},
		{"before effective", configured, chAlpha, "2025-12-31", false},
		{"sunset day", configured, chAlpha, "2026-01-31", false},
		{"unknown code", configured, chBeta, "2026-01-15", false},
		{"no channels configured", &Pack{}, chAlpha, "2026-01-15", true},
		{"nil pack", nil, chAlpha, "2026-01-15", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.pack.PaymentChannelInEffect(tc.code, tc.day); got != tc.want {
				t.Fatalf("PaymentChannelInEffect(%s, %s) = %t, want %t",
					tc.code, tc.day, got, tc.want)
			}
		})
	}
}

func TestChannelOverlapDaysCountsHalfOpenDays(t *testing.T) {
	t.Parallel()
	day := func(day int) time.Time { return time.Date(2026, time.January, day, 0, 0, 0, 0, time.UTC) }
	tests := []struct {
		name string
		a, b channelInterval
		want int
	}{
		{"same day interval", channelInterval{day(1), day(4)}, channelInterval{day(2), day(5)}, 2},
		{"touching", channelInterval{day(1), day(4)}, channelInterval{day(4), day(6)}, 0},
		{"contained", channelInterval{day(1), day(10)}, channelInterval{day(3), day(5)}, 2},
		{"disjoint", channelInterval{day(1), day(3)}, channelInterval{day(5), day(8)}, 0},
		{"three days", channelInterval{day(1), day(4)}, channelInterval{day(1), day(9)}, 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := channelOverlapDays(tc.a, tc.b); got != tc.want {
				t.Fatalf("channelOverlapDays = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestSettlementDaysEnableDedicatedProviderReports(t *testing.T) {
	t.Parallel()
	channel := chEntry(chAlpha, chKindMobile, chProviderA, chDayStart, "", "")
	channel["settlementDays"] = 1
	pack, err := loadMutated(t, chSet(channel))
	if err != nil {
		t.Fatal(err)
	}
	if got := pack.Payments.Channels[0].SettlementDays; got != 1 {
		t.Fatalf("settlement days = %d, want 1", got)
	}
}
