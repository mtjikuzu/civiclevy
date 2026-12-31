package countrypack

import (
	"strings"
	"testing"
	"time"
)

func TestPaymentsSectionRejectsUnknownSetting(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		obj(m, "payments")["unknownPayoutSetting"] = map[string]any{}
	})
	if err == nil || !strings.Contains(err.Error(), "unknownPayoutSetting") {
		t.Fatalf("load = %v, want unknown payments setting error", err)
	}
}

func TestPaymentsPayoutsSectionRejectsUnknownSetting(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		obj(obj(m, "payments"), "payouts")["unknownSetting"] = true
	})
	if err == nil || !strings.Contains(err.Error(), "unknownSetting") {
		t.Fatalf("load = %v, want unknown payouts setting error", err)
	}
}

func TestReferencePackSetsVerificationDepositLimit(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if pack.Payments.VerificationDeposit.MaxAmount != "1.00" {
		t.Fatalf("payments.verificationDeposit.maxAmount = %q, want 1.00", pack.Payments.VerificationDeposit.MaxAmount)
	}
	if got, err := pack.VerificationDepositMaxMinor(); err != nil || got != 100 {
		t.Fatalf("VerificationDepositMaxMinor = %d, %v; want 100", got, err)
	}
	if got := pack.Payments.VerificationDeposit.VerificationDepositExpiryDays(); got != 7 {
		t.Fatalf("VerificationDepositExpiryDays = %d, want 7", got)
	}
	var missing *Pack
	if _, err := missing.VerificationDepositMaxMinor(); err == nil {
		t.Fatal("VerificationDepositMaxMinor on nil pack succeeded")
	}
}

func TestVerificationDepositExpiryDaysDefaultsAndValidates(t *testing.T) {
	t.Parallel()
	var omitted VerificationDepositPolicy
	if got := omitted.VerificationDepositExpiryDays(); got != DefaultVerificationDepositExpiryDays {
		t.Fatalf("omitted expiry days = %d, want %d", got, DefaultVerificationDepositExpiryDays)
	}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"negative", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["expiryDays"] = -1 }},
		{"too long", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["expiryDays"] = 367 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "payments.verificationDeposit.expiryDays", "")
		})
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		delete(obj(obj(m, "payments"), "verificationDeposit"), "expiryDays")
	}); err != nil {
		t.Fatalf("absent expiryDays = %v", err)
	}
}

func TestInstructionAnswerTimeoutDefaultsAndValidates(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if pack.Payments.InstructionAnswerMinutes != 60 || pack.InstructionAnswerTimeout() != time.Hour {
		t.Fatalf("instruction timeout = %d, %v", pack.Payments.InstructionAnswerMinutes, pack.InstructionAnswerTimeout())
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		delete(obj(m, "payments"), "instructionAnswerMinutes")
	}); err != nil {
		t.Fatalf("absent instructionAnswerMinutes = %v", err)
	}
	var empty *Pack
	if empty.InstructionAnswerTimeout() != time.Hour {
		t.Fatalf("nil pack timeout = %v", empty.InstructionAnswerTimeout())
	}
	custom := &Pack{Payments: PaymentsPolicy{InstructionAnswerMinutes: 5}}
	if custom.InstructionAnswerTimeout() != 5*time.Minute {
		t.Fatalf("custom timeout = %v", custom.InstructionAnswerTimeout())
	}
	for _, value := range []any{-1, 1 << 60} {
		_, err := loadMutated(t, func(m map[string]any) {
			obj(m, "payments")["instructionAnswerMinutes"] = value
		})
		assertNamedFailure(t, err, "payments.instructionAnswerMinutes", "")
	}
}

func TestCallbackWindowDefaultsAndValidates(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if pack.Payments.CallbackWindowMinutes != 5 || pack.CallbackWindow() != 5*time.Minute {
		t.Fatalf("callback window = %d, %v", pack.Payments.CallbackWindowMinutes, pack.CallbackWindow())
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		delete(obj(m, "payments"), "callbackWindowMinutes")
	}); err != nil {
		t.Fatalf("absent callbackWindowMinutes = %v", err)
	}
	var empty *Pack
	if empty.CallbackWindow() != 5*time.Minute {
		t.Fatalf("nil pack callback window = %v", empty.CallbackWindow())
	}
	custom := &Pack{Payments: PaymentsPolicy{CallbackWindowMinutes: 7}}
	if custom.CallbackWindow() != 7*time.Minute {
		t.Fatalf("custom callback window = %v", custom.CallbackWindow())
	}
	for _, value := range []any{-1, 1 << 60} {
		_, err := loadMutated(t, func(m map[string]any) {
			obj(m, "payments")["callbackWindowMinutes"] = value
		})
		assertNamedFailure(t, err, "payments.callbackWindowMinutes", "")
	}
}

func TestPaymentProvidersRecognizeConfiguredChannels(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"example_bank", "example_mobile", "example_card"} {
		if !pack.HasPaymentProvider(provider) {
			t.Errorf("provider %q is not recognized", provider)
		}
	}
	for _, provider := range []string{"", "unknown_provider"} {
		if pack.HasPaymentProvider(provider) {
			t.Errorf("provider %q is recognized", provider)
		}
	}
	var missing *Pack
	if missing.HasPaymentProvider("example_bank") {
		t.Fatal("nil pack recognized a provider")
	}
}

func TestReferencePackMapsGenericRevenueCodes(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for code, want := range map[string]string{"fees": "4130", "fines": "4120", "interest": "4110", "other": "4100"} {
		if got, ok := pack.RevenueAccount(code); !ok || got != want {
			t.Errorf("RevenueAccount(%q) = %q, %t; want %q, true", code, got, ok, want)
		}
		if got, ok := pack.RevenueCodeAccount(code); !ok || got != want {
			t.Errorf("RevenueCodeAccount(%q) = %q, %t; want %q, true", code, got, ok, want)
		}
	}
	if _, ok := pack.RevenueAccount("unknown"); ok {
		t.Fatal("unknown revenue code resolved")
	}
	var missing *Pack
	if _, ok := missing.RevenueAccount("fees"); ok {
		t.Fatal("nil pack resolved a revenue code")
	}
}

func TestRevenueCodesAreOptionalAndValidated(t *testing.T) {
	t.Parallel()
	if _, err := loadMutated(t, func(m map[string]any) { delete(obj(m, "payments"), "revenueCodes") }); err != nil {
		t.Fatalf("absent revenueCodes = %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"empty code", func(m map[string]any) {
			obj(obj(m, "payments"), "revenueCodes")[""] = "4130"
		}},
		{"spaced code", func(m map[string]any) {
			obj(obj(m, "payments"), "revenueCodes")["fee code"] = "4130"
		}},
		{"unknown account", func(m map[string]any) {
			obj(obj(m, "payments"), "revenueCodes")["fees"] = "9999"
		}},
		{"asset account", func(m map[string]any) {
			obj(obj(m, "payments"), "revenueCodes")["fees"] = "1100"
		}},
		{"inactive revenue", func(m map[string]any) {
			accounting := obj(m, "accounting")
			accounting["chart"] = append(arr(accounting, "chart"), map[string]any{
				"code": "4190", "name": "Inactive example revenue", "parent": "4000", "level": 3,
				"class": "revenue", "normalSide": "credit", "gfsCode": "1", "active": false,
			})
			obj(obj(m, "payments"), "revenueCodes")["fees"] = "4190"
		}},
		{"taxpayer revenue", func(m map[string]any) {
			for _, raw := range arr(obj(m, "accounting"), "chart") {
				account := raw.(map[string]any)
				if account["code"] == "4130" {
					account["taxpayerLevel"] = true
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "payments.revenueCodes", "")
		})
	}
}

func TestInvalidVerificationDepositLimitRefusesLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing section", func(m map[string]any) { delete(obj(m, "payments"), "verificationDeposit") }},
		{"empty", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "" }},
		{"zero", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "0.00" }},
		{"negative", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "-1.00" }},
		{"malformed", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "abc" }},
		{"excess precision", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "1.001" }},
		{"grouped", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "1,000.00" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "payments.verificationDeposit.maxAmount", "")
		})
	}
}

func TestReferencePackSetsPaymentMatchingPatterns(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if kinds := pack.Payments.Matching.ClearsOn; len(kinds) != 1 || kinds[0] != BankReportStatement {
		t.Fatalf("payments.matching.clearsOn = %v", kinds)
	}
	patterns := pack.Payments.Matching.Patterns
	if len(patterns) != 2 {
		t.Fatalf("payments.matching.patterns = %d, want 2", len(patterns))
	}
	wantKinds := []string{ReferenceKindISO11649, ReferenceKindDomesticMod97}
	for i, pattern := range patterns {
		if pattern.Kind != wantKinds[i] {
			t.Errorf("patterns[%d].kind = %q, want %q", i, pattern.Kind, wantKinds[i])
		}
		if pattern.Pattern == "" {
			t.Errorf("patterns[%d].pattern is empty", i)
		}
	}
}

func TestPaymentMatchingRefusesInvalidPatterns(t *testing.T) {
	t.Parallel()
	patternsOf := func(m map[string]any) []any {
		return arr(obj(obj(m, "payments"), "matching"), "patterns")
	}
	firstPattern := func(m map[string]any) map[string]any {
		return patternsOf(m)[0].(map[string]any)
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing matching", func(m map[string]any) { delete(obj(m, "payments"), "matching") }},
		{"missing patterns", func(m map[string]any) {
			delete(obj(obj(m, "payments"), "matching"), "patterns")
		}},
		{"empty patterns", func(m map[string]any) {
			obj(obj(m, "payments"), "matching")["patterns"] = []any{}
		}},
		{"unknown kind", func(m map[string]any) {
			firstPattern(m)["kind"] = "other"
		}},
		{"empty pattern", func(m map[string]any) {
			firstPattern(m)["pattern"] = "  "
		}},
		{"invalid regex", func(m map[string]any) {
			firstPattern(m)["pattern"] = "["
		}},
		{"matches empty", func(m map[string]any) {
			firstPattern(m)["pattern"] = "[0-9]*"
		}},
		{"duplicate pattern", func(m map[string]any) {
			patterns := patternsOf(m)
			patterns = append(patterns, patterns[0])
			obj(obj(m, "payments"), "matching")["patterns"] = patterns
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "payments.matching.patterns", "")
		})
	}
}

func refundTaxPolicyMap(m map[string]any) map[string]any {
	refunds := obj(obj(m, "payments"), "refunds")
	return obj(refunds, "taxTypes")["vat"].(map[string]any)
}

func TestReferencePackSetsRefundPolicy(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	policy, ok := pack.RefundTaxPolicy("vat")
	if !ok || policy.IntakeMode != RefundIntakeClaim || policy.PayoutFloor != "10.00" ||
		policy.LimitDays != 30 || policy.DayKind != RefundDayKindCalendar {
		t.Fatalf("vat refund policy = %+v, %t", policy, ok)
	}
	if minor, err := pack.RefundPayoutFloorMinor("vat"); err != nil || minor != 1000 {
		t.Fatalf("RefundPayoutFloorMinor = %d, %v; want 1000", minor, err)
	}
	if !pack.HasRefundPauseReason("information_request") || pack.HasRefundPauseReason("missing") {
		t.Fatalf("pause reasons = %v", pack.Payments.Refunds.PauseReasons)
	}
	if pack.Payments.Refunds.InformationRequestDays != 15 {
		t.Fatalf("informationRequestDays = %d, want 15", pack.Payments.Refunds.InformationRequestDays)
	}
	if _, ok := pack.RefundTaxPolicy("income_tax"); ok {
		t.Fatal("income_tax refund policy resolved")
	}
	var missing *Pack
	if _, ok := missing.RefundTaxPolicy("vat"); ok || missing.HasRefundPauseReason("information_request") {
		t.Fatal("nil pack resolved refund policy")
	}
	if _, err := missing.RefundPayoutFloorMinor("vat"); err == nil {
		t.Fatal("nil pack payout floor succeeded")
	}
	if _, err := pack.RefundPayoutFloorMinor("income_tax"); err == nil {
		t.Fatal("missing policy payout floor succeeded")
	}
	configured := pack.Payments.Refunds.TaxTypes["vat"]
	configured.PayoutFloor = "not-money"
	pack.Payments.Refunds.TaxTypes["vat"] = configured
	if _, err := pack.RefundPayoutFloorMinor("vat"); err == nil {
		t.Fatal("invalid payout floor parse succeeded")
	}
}

func TestRefundPolicyAcceptsValidVariants(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		policy := refundTaxPolicyMap(m)
		policy["intakeMode"] = RefundIntakeAssessment
		policy["payoutFloor"] = "0.00"
		policy["dayKind"] = RefundDayKindWorking
	})
	if err != nil {
		t.Fatal(err)
	}
	policy, ok := pack.RefundTaxPolicy("vat")
	if !ok || policy.IntakeMode != RefundIntakeAssessment || policy.PayoutFloor != "0.00" ||
		policy.LimitDays != 30 || policy.DayKind != RefundDayKindWorking {
		t.Fatalf("vat refund policy = %+v, %t", policy, ok)
	}
}

func TestAssessmentRefundsNeedAPayoutNotice(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		refundTaxPolicyMap(m)["intakeMode"] = RefundIntakeAssessment
		delete(obj(m, "notices"), NoticePayoutAccountRequired)
	})
	assertNamedFailure(t, err, "notices."+NoticePayoutAccountRequired, "")
}

func setRefundEnrichment(m, value map[string]any) {
	obj(obj(m, "payments"), "refunds")["enrichment"] = value
}

func TestRefundEnrichmentPolicy(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		setRefundEnrichment(m, map[string]any{
			"taxTypes": []any{"vat"}, "answerHours": 24, "onTimeout": EnrichmentTimeoutRelease,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	policy, ok := pack.RefundEnrichment("vat")
	if !ok || policy.AnswerHours != 24 || policy.OnTimeout != EnrichmentTimeoutRelease {
		t.Fatalf("enrichment policy = %+v, %t", policy, ok)
	}
	policy.TaxTypes[0] = "changed"
	if again, _ := pack.RefundEnrichment("vat"); again.TaxTypes[0] != "vat" {
		t.Fatalf("RefundEnrichment returned shared tax types: %v", again.TaxTypes)
	}
	if _, ok := pack.RefundEnrichment("paye"); ok {
		t.Fatal("unlisted tax type resolved enrichment policy")
	}
	var missing *Pack
	if _, ok := missing.RefundEnrichment("vat"); ok {
		t.Fatal("nil pack resolved enrichment policy")
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		setRefundEnrichment(m, map[string]any{
			"taxTypes": []any{"vat"}, "answerHours": 1, "onTimeout": EnrichmentTimeoutHold,
		})
	}); err != nil {
		t.Fatalf("hold timeout = %v", err)
	}
}

func TestRefundPolicyAbsentWithNoRefundTypesLoads(t *testing.T) {
	t.Parallel()
	if _, err := loadMutated(t, func(m map[string]any) {
		set(obj(m, "taxes"), "refundTypes", []any{})
		delete(obj(m, "payments"), "refunds")
	}); err != nil {
		t.Fatalf("load without refunds = %v", err)
	}
}

func TestRefundPolicyRefusesInvalidSettings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mutate  func(map[string]any)
		setting string
	}{
		{"missing section", func(m map[string]any) {
			delete(obj(m, "payments"), "refunds")
		}, "payments.refunds.taxTypes.vat"},
		{"missing tax type policy", func(m map[string]any) {
			delete(obj(obj(obj(m, "payments"), "refunds"), "taxTypes"), "vat")
		}, "payments.refunds.taxTypes.vat"},
		{"tax type not refundable", func(m map[string]any) {
			obj(obj(obj(m, "payments"), "refunds"), "taxTypes")["income_tax"] = map[string]any{
				"intakeMode": RefundIntakeClaim, "payoutFloor": "10.00",
				"limitDays": 30, "dayKind": RefundDayKindCalendar,
			}
		}, "payments.refunds.taxTypes.income_tax"},
		{"policy without refund types", func(m map[string]any) {
			set(obj(m, "taxes"), "refundTypes", []any{})
		}, "payments.refunds.taxTypes.vat"},
		{"unknown intake mode", func(m map[string]any) {
			refundTaxPolicyMap(m)["intakeMode"] = "refund"
		}, "payments.refunds.taxTypes.vat.intakeMode"},
		{"invalid payout floor", func(m map[string]any) {
			refundTaxPolicyMap(m)["payoutFloor"] = "ten"
		}, "payments.refunds.taxTypes.vat.payoutFloor"},
		{"negative payout floor", func(m map[string]any) {
			refundTaxPolicyMap(m)["payoutFloor"] = "-1.00"
		}, "payments.refunds.taxTypes.vat.payoutFloor"},
		{"zero limit days", func(m map[string]any) {
			refundTaxPolicyMap(m)["limitDays"] = 0
		}, "payments.refunds.taxTypes.vat.limitDays"},
		{"unknown day kind", func(m map[string]any) {
			refundTaxPolicyMap(m)["dayKind"] = "business"
		}, "payments.refunds.taxTypes.vat.dayKind"},
		{"missing pause reasons", func(m map[string]any) {
			delete(obj(obj(m, "payments"), "refunds"), "pauseReasons")
		}, "payments.refunds.pauseReasons"},
		{"empty pause reasons", func(m map[string]any) {
			set(obj(obj(m, "payments"), "refunds"), "pauseReasons", []any{})
		}, "payments.refunds.pauseReasons"},
		{"invalid pause reason", func(m map[string]any) {
			arr(obj(obj(m, "payments"), "refunds"), "pauseReasons")[0] = "Information Request"
		}, "payments.refunds.pauseReasons"},
		{"duplicate pause reason", func(m map[string]any) {
			refunds := obj(obj(m, "payments"), "refunds")
			reasons := arr(refunds, "pauseReasons")
			set(refunds, "pauseReasons", append(reasons, reasons[0]))
		}, "payments.refunds.pauseReasons"},
		{"zero information request days", func(m map[string]any) {
			obj(obj(m, "payments"), "refunds")["informationRequestDays"] = 0
		}, "payments.refunds.informationRequestDays"},
		{"enrichment without tax types", func(m map[string]any) {
			setRefundEnrichment(m, map[string]any{"answerHours": 24, "onTimeout": EnrichmentTimeoutHold})
		}, "payments.refunds.enrichment"},
		{"enrichment zero answer hours", func(m map[string]any) {
			setRefundEnrichment(m, map[string]any{"taxTypes": []any{"vat"}, "answerHours": 0, "onTimeout": EnrichmentTimeoutHold})
		}, "payments.refunds.enrichment.answerHours"},
		{"enrichment impossible answer hours", func(m map[string]any) {
			setRefundEnrichment(m, map[string]any{"taxTypes": []any{"vat"}, "answerHours": 1 << 60, "onTimeout": EnrichmentTimeoutHold})
		}, "payments.refunds.enrichment.answerHours"},
		{"enrichment unknown timeout", func(m map[string]any) {
			setRefundEnrichment(m, map[string]any{"taxTypes": []any{"vat"}, "answerHours": 24, "onTimeout": "wait"})
		}, "payments.refunds.enrichment.onTimeout"},
		{"enrichment unknown tax type", func(m map[string]any) {
			setRefundEnrichment(m, map[string]any{"taxTypes": []any{"income_tax"}, "answerHours": 24, "onTimeout": EnrichmentTimeoutHold})
		}, "payments.refunds.enrichment.taxTypes"},
		{"enrichment duplicate tax type", func(m map[string]any) {
			setRefundEnrichment(m, map[string]any{"taxTypes": []any{"vat", "vat"}, "answerHours": 24, "onTimeout": EnrichmentTimeoutHold})
		}, "payments.refunds.enrichment.taxTypes"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			if err == nil || !strings.Contains(err.Error(), tc.setting) {
				t.Fatalf("load = %v, want error naming %s", err, tc.setting)
			}
		})
	}
}

func TestPaymentClearingReports(t *testing.T) {
	t.Parallel()
	for _, kinds := range [][]string{nil, {BankReportIntraday, BankReportNotification}} {
		pack, err := loadMutated(t, func(m map[string]any) {
			matching := obj(obj(m, "payments"), "matching")
			if kinds == nil {
				delete(matching, "clearsOn")
			} else {
				matching["clearsOn"] = kinds
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		policy := pack.Payments.Matching
		if policy.Clears(BankReportStatement) != (kinds == nil) || policy.Clears(BankReportNotification) != (kinds != nil) ||
			policy.Clears(BankReportIntraday) != (kinds != nil) || policy.Clears("unknown") {
			t.Fatalf("unexpected clearing policy %v", policy.ClearsOn)
		}
	}
}

func TestPaymentClearingReportsRejectInvalidKinds(t *testing.T) {
	t.Parallel()
	for _, kinds := range [][]string{{}, {"unknown"}, {" statement"}, {"statement", "statement"}} {
		_, err := loadMutated(t, func(m map[string]any) {
			obj(obj(m, "payments"), "matching")["clearsOn"] = kinds
		})
		assertNamedFailure(t, err, "payments.matching.clearsOn", "")
	}
}
