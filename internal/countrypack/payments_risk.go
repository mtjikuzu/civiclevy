package countrypack

import (
	"math/big"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	settingPaymentsRisk = "payments.risk"
)

// PaymentsRiskPolicy configures the Payments risk score, its rule weights and
// the fact windows the rules use.
type PaymentsRiskPolicy struct {
	Thresholds PaymentsRiskThresholds `json:"thresholds"`
	// AutomaticBand is the largest claim eligible for automatic approval in
	// the green lane. Empty disables automatic approval.
	AutomaticBand string `json:"automaticBand,omitempty"`
	// AuditSampleRate is the fraction of paid green claims selected for audit
	// sampling. Empty disables sampling.
	AuditSampleRate         string                      `json:"auditSampleRate,omitempty"`
	NewRegistrationMonths   int                         `json:"newRegistrationMonths"`
	StructuringDays         int                         `json:"structuringDays"`
	StructuringBand         string                      `json:"structuringBand"`
	PayoutAccountChangeDays int                         `json:"payoutAccountChangeDays"`
	RatioOutlier            PaymentsRiskRatioOutlier    `json:"ratioOutlier"`
	Rules                   map[string]PaymentsRiskRule `json:"rules"`
}

// PaymentsRiskRatioOutlier holds the limits the ratio outlier rule compares
// a refund and its backing return against. TurnoverShare is the largest
// refund as a fraction of declared turnover. InputVatMultiple is the largest
// input VAT as a multiple of output VAT.
type PaymentsRiskRatioOutlier struct {
	TurnoverShare    string `json:"turnoverShare"`
	InputVatMultiple string `json:"inputVatMultiple"`
}

// PaymentsRiskThresholds are the minimum scores for the amber and red lanes.
type PaymentsRiskThresholds struct {
	Amber int `json:"amber"`
	Red   int `json:"red"`
}

// PaymentsRiskRule is one rule's weight and optional minimum lane.
type PaymentsRiskRule struct {
	Weight      int    `json:"weight"`
	MinimumLane string `json:"minimumLane,omitempty"`
}

var paymentsRiskRuleKinds = map[string]bool{
	"first_claim":            true,
	"new_registration":       true,
	"ratio_outlier":          true,
	"structuring":            true,
	"payout_account_changed": true,
	"shared_payout_account":  true,
}

var paymentsRiskLanes = map[string]bool{
	"green": true,
	"amber": true,
	"red":   true,
}

func (p *Pack) checkPaymentsRisk() error {
	r := p.Payments.Risk
	if err := checkPaymentsRiskThresholds(r.Thresholds); err != nil {
		return err
	}
	if err := p.checkPaymentsRiskBands(r); err != nil {
		return err
	}
	if err := checkPaymentsRiskWindows(r); err != nil {
		return err
	}
	if err := checkAuditSampleRate(r.AuditSampleRate); err != nil {
		return err
	}
	if len(r.Rules) == 0 {
		return invalid(settingPaymentsRisk+".rules", reasonMissingCode)
	}
	if err := p.checkPaymentsRiskRatioOutlier(r); err != nil {
		return err
	}
	for kind, rule := range r.Rules {
		if err := checkPaymentsRiskRule(kind, rule); err != nil {
			return err
		}
	}
	return nil
}

func checkPaymentsRiskThresholds(t PaymentsRiskThresholds) error {
	if t.Amber < 1 || t.Red <= t.Amber || t.Red > 100 {
		return invalid(settingPaymentsRisk+".thresholds", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkPaymentsRiskBands(r PaymentsRiskPolicy) error {
	band, err := p.MoneyMinor(r.StructuringBand)
	if err != nil || band <= 0 {
		return invalid(settingPaymentsRisk+".structuringBand", reasonInvalidThreshold)
	}
	if r.AutomaticBand == "" {
		return nil
	}
	automatic, err := p.MoneyMinor(r.AutomaticBand)
	if err != nil || automatic <= 0 {
		return invalid(settingPaymentsRisk+".automaticBand", reasonInvalidThreshold)
	}
	return nil
}

func checkPaymentsRiskWindows(r PaymentsRiskPolicy) error {
	if r.NewRegistrationMonths < 1 {
		return invalid(settingPaymentsRisk+".newRegistrationMonths", reasonImpossibleRange)
	}
	if r.StructuringDays < 1 {
		return invalid(settingPaymentsRisk+".structuringDays", reasonImpossibleRange)
	}
	if r.PayoutAccountChangeDays < 1 {
		return invalid(settingPaymentsRisk+".payoutAccountChangeDays", reasonImpossibleRange)
	}
	return nil
}

func checkAuditSampleRate(raw string) error {
	if raw == "" {
		return nil
	}
	if _, err := domain.ParseDecimal(raw, maxRateFractionDigits); err != nil {
		return invalid(settingPaymentsRisk+".auditSampleRate", reasonImpossibleRange)
	}
	rate, ok := new(big.Rat).SetString(raw)
	if !ok || rate.Sign() < 0 || rate.Cmp(big.NewRat(1, 1)) > 0 {
		return invalid(settingPaymentsRisk+".auditSampleRate", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkPaymentsRiskRatioOutlier(r PaymentsRiskPolicy) error {
	_, configured := r.Rules["ratio_outlier"]
	limits := r.RatioOutlier
	if !configured && limits.TurnoverShare == "" && limits.InputVatMultiple == "" {
		return nil
	}
	for _, item := range []struct {
		key   string
		value string
	}{
		{"turnoverShare", limits.TurnoverShare},
		{"inputVatMultiple", limits.InputVatMultiple},
	} {
		setting := settingPaymentsRisk + ".ratioOutlier." + item.key
		value, err := domain.ParseDecimal(item.value, maxRateFractionDigits)
		if err != nil || !value.IsPositive() {
			return invalid(setting, reasonInvalidThreshold)
		}
	}
	return nil
}

func checkPaymentsRiskRule(kind string, rule PaymentsRiskRule) error {
	if !paymentsRiskRuleKinds[kind] {
		return invalid(settingPaymentsRisk+".rules", "unknown rule kind")
	}
	setting := settingPaymentsRisk + ".rules." + kind
	if rule.Weight < 1 || rule.Weight > 100 {
		return invalid(setting+".weight", reasonImpossibleRange)
	}
	if rule.MinimumLane != "" && !paymentsRiskLanes[rule.MinimumLane] {
		return invalid(setting+".minimumLane", "unknown lane")
	}
	return nil
}
