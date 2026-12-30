package countrypack

import "testing"

const (
	paymentRiskSetting            = "payments.risk"
	paymentRiskRulesSetting       = "payments.risk.rules"
	paymentRiskFirstClaim         = "first_claim"
	paymentRiskThresholdsKey      = "thresholds"
	paymentRiskThresholdsSetting  = paymentRiskSetting + ".thresholds"
	paymentRiskStructuringBandKey = "structuringBand"
	paymentRiskStructuringSetting = paymentRiskSetting + ".structuringBand"
	paymentRiskWeightKey          = "weight"
	paymentRiskFirstWeightSetting = paymentRiskRulesSetting + "." + paymentRiskFirstClaim + ".weight"
	paymentRiskAmber              = "amber"
	paymentRiskRed                = "red"
	paymentRiskAuditRateKey       = "auditSampleRate"
	paymentRiskAuditRateSetting   = paymentRiskSetting + "." + paymentRiskAuditRateKey
)

func paymentsRisk(m map[string]any) map[string]any {
	return obj(obj(m, "payments"), "risk")
}

func paymentsRiskRules(m map[string]any) map[string]any {
	return obj(paymentsRisk(m), "rules")
}

func paymentsRiskFirstClaimRule(m map[string]any) map[string]any {
	return obj(paymentsRiskRules(m), paymentRiskFirstClaim)
}

func TestReferencePackSetsPaymentsRiskRules(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	risk := pack.Payments.Risk
	if risk.Thresholds.Amber != 40 || risk.Thresholds.Red != 70 ||
		risk.AutomaticBand != "1000.00" || risk.AuditSampleRate != "0.03" ||
		risk.NewRegistrationMonths != 6 || risk.StructuringDays != 30 ||
		risk.StructuringBand != "10000.00" || risk.PayoutAccountChangeDays != 30 ||
		risk.RatioOutlier.TurnoverShare != "0.50" || risk.RatioOutlier.InputVatMultiple != "2.00" {
		t.Fatalf("payments.risk = %+v", risk)
	}
	wantRules := map[string]PaymentsRiskRule{
		paymentRiskFirstClaim:    {Weight: 20, MinimumLane: paymentRiskAmber},
		"new_registration":       {Weight: 25},
		"ratio_outlier":          {Weight: 40, MinimumLane: paymentRiskAmber},
		"structuring":            {Weight: 30, MinimumLane: paymentRiskAmber},
		"payout_account_changed": {Weight: 20},
		"shared_payout_account":  {Weight: 60, MinimumLane: paymentRiskRed},
	}
	if len(risk.Rules) != len(wantRules) {
		t.Fatalf("payments.risk.rules = %+v, want %d launch rules", risk.Rules, len(wantRules))
	}
	for kind, want := range wantRules {
		if got := risk.Rules[kind]; got != want {
			t.Errorf("payments.risk.rules.%s = %+v, want %+v", kind, got, want)
		}
	}
}

func TestPaymentsRiskRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		setting  string
		notValue string
		mutate   func(map[string]any)
	}{
		{"missing risk", paymentRiskThresholdsSetting, "", func(m map[string]any) {
			delete(obj(m, "payments"), "risk")
		}},
		{"amber zero", paymentRiskThresholdsSetting, "", func(m map[string]any) {
			paymentsRisk(m)[paymentRiskThresholdsKey].(map[string]any)[paymentRiskAmber] = 0
		}},
		{"red not above amber", paymentRiskThresholdsSetting, "", func(m map[string]any) {
			paymentsRisk(m)[paymentRiskThresholdsKey].(map[string]any)[paymentRiskRed] = 40
		}},
		{"red above 100", paymentRiskThresholdsSetting, "", func(m map[string]any) {
			paymentsRisk(m)[paymentRiskThresholdsKey].(map[string]any)[paymentRiskRed] = 101
		}},
		{"new registration months", paymentRiskSetting + ".newRegistrationMonths", "", func(m map[string]any) {
			paymentsRisk(m)["newRegistrationMonths"] = 0
		}},
		{"structuring days", paymentRiskSetting + ".structuringDays", "", func(m map[string]any) {
			paymentsRisk(m)["structuringDays"] = 0
		}},
		{"structuring band zero", paymentRiskStructuringSetting, "", func(m map[string]any) {
			paymentsRisk(m)[paymentRiskStructuringBandKey] = "0.00"
		}},
		{"structuring band malformed", paymentRiskStructuringSetting, "abc", func(m map[string]any) {
			paymentsRisk(m)[paymentRiskStructuringBandKey] = "abc"
		}},
		{"structuring band precision", paymentRiskStructuringSetting, "10000.001", func(m map[string]any) {
			paymentsRisk(m)[paymentRiskStructuringBandKey] = "10000.001"
		}},
		{"payout account change days", paymentRiskSetting + ".payoutAccountChangeDays", "", func(m map[string]any) {
			paymentsRisk(m)["payoutAccountChangeDays"] = 0
		}},
		{"automatic band zero", paymentRiskSetting + ".automaticBand", "", func(m map[string]any) {
			paymentsRisk(m)["automaticBand"] = "0.00"
		}},
		{"automatic band malformed", paymentRiskSetting + ".automaticBand", "abc", func(m map[string]any) {
			paymentsRisk(m)["automaticBand"] = "abc"
		}},
		{"audit sample rate above one", paymentRiskAuditRateSetting, "1.5", func(m map[string]any) {
			paymentsRisk(m)[paymentRiskAuditRateKey] = "1.5"
		}},
		{"audit sample rate negative", paymentRiskAuditRateSetting, "-0.01", func(m map[string]any) {
			paymentsRisk(m)[paymentRiskAuditRateKey] = "-0.01"
		}},
		{"audit sample rate malformed", paymentRiskAuditRateSetting, "abc", func(m map[string]any) {
			paymentsRisk(m)[paymentRiskAuditRateKey] = "abc"
		}},
		{"audit sample rate precision", paymentRiskAuditRateSetting, "0.0000000001", func(m map[string]any) {
			paymentsRisk(m)[paymentRiskAuditRateKey] = "0.0000000001"
		}},
		{"no rules", paymentRiskRulesSetting, "", func(m map[string]any) {
			paymentsRisk(m)["rules"] = map[string]any{}
		}},
		{"unknown rule kind", paymentRiskRulesSetting, "unknown_rule", func(m map[string]any) {
			paymentsRiskRules(m)["unknown_rule"] = map[string]any{paymentRiskWeightKey: 10}
		}},
		{"rule weight zero", paymentRiskFirstWeightSetting, "", func(m map[string]any) {
			paymentsRiskFirstClaimRule(m)[paymentRiskWeightKey] = 0
		}},
		{"rule weight above 100", paymentRiskFirstWeightSetting, "", func(m map[string]any) {
			paymentsRiskFirstClaimRule(m)[paymentRiskWeightKey] = 101
		}},
		{"unknown minimum lane", paymentRiskRulesSetting + "." + paymentRiskFirstClaim + ".minimumLane", "orange", func(m map[string]any) {
			paymentsRiskFirstClaimRule(m)["minimumLane"] = "orange"
		}},
		{"ratio turnover share missing", paymentRiskSetting + ".ratioOutlier.turnoverShare", "", func(m map[string]any) {
			delete(obj(paymentsRisk(m), "ratioOutlier"), "turnoverShare")
		}},
		{"ratio turnover share zero", paymentRiskSetting + ".ratioOutlier.turnoverShare", "", func(m map[string]any) {
			obj(paymentsRisk(m), "ratioOutlier")["turnoverShare"] = "0.00"
		}},
		{"ratio turnover share malformed", paymentRiskSetting + ".ratioOutlier.turnoverShare", "half", func(m map[string]any) {
			obj(paymentsRisk(m), "ratioOutlier")["turnoverShare"] = "half"
		}},
		{"ratio input multiple missing", paymentRiskSetting + ".ratioOutlier.inputVatMultiple", "", func(m map[string]any) {
			delete(obj(paymentsRisk(m), "ratioOutlier"), "inputVatMultiple")
		}},
		{"ratio input multiple zero", paymentRiskSetting + ".ratioOutlier.inputVatMultiple", "", func(m map[string]any) {
			obj(paymentsRisk(m), "ratioOutlier")["inputVatMultiple"] = "0"
		}},
		{"ratio input multiple malformed", paymentRiskSetting + ".ratioOutlier.inputVatMultiple", "twice", func(m map[string]any) {
			obj(paymentsRisk(m), "ratioOutlier")["inputVatMultiple"] = "twice"
		}},
		{"ratio malformed without rule", paymentRiskSetting + ".ratioOutlier.turnoverShare", "bad", func(m map[string]any) {
			delete(paymentsRiskRules(m), "ratio_outlier")
			obj(paymentsRisk(m), "ratioOutlier")["turnoverShare"] = "bad"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.setting, tc.notValue)
		})
	}
}

func TestPaymentsRiskAcceptsRatioOutlierAndGreenMinimum(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		paymentsRiskRules(m)["ratio_outlier"] = map[string]any{paymentRiskWeightKey: 40}
		paymentsRiskFirstClaimRule(m)["minimumLane"] = "green"
		paymentsRisk(m)[paymentRiskAuditRateKey] = "1"
	})
	if err != nil {
		t.Fatalf("valid payments.risk mutation = %v", err)
	}
	_, err = loadMutated(t, func(m map[string]any) {
		delete(paymentsRisk(m), paymentRiskAuditRateKey)
	})
	if err != nil {
		t.Fatalf("omitted audit sample rate = %v", err)
	}
	_, err = loadMutated(t, func(m map[string]any) {
		delete(paymentsRisk(m), "automaticBand")
	})
	if err != nil {
		t.Fatalf("omitted automatic band = %v", err)
	}
}
