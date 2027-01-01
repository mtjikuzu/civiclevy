package countrypack

import (
	"math/big"
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Plan setting paths and vocabularies shared by the pack loader and Payments.
const (
	PlanSetting = "payments.plans"

	PlanTrackStandard = "standard"
	PlanTrackHardship = "hardship"

	PlanMethodAnnuity        = "annuity"
	PlanMethodEqualPrincipal = "equal_principal"
	PlanMethodSeasonal       = "seasonal"
	PlanMethodStepUp         = "step_up"

	PlanDefaultTerminate = "terminate"
	PlanDefaultPropose   = "propose"

	planArrearsRangeSetting    = PlanSetting + ".arrearsRange"
	planTracksSetting          = PlanSetting + ".tracks"
	planMethodsSetting         = PlanSetting + ".methods"
	planStepUpSetting          = PlanSetting + ".stepUpRate"
	planWeightsSetting         = PlanSetting + ".seasonalWeights"
	planShareSetting           = PlanSetting + ".downPaymentShare"
	planInterestSetting        = PlanSetting + ".interestRates"
	planGraceSetting           = PlanSetting + ".graceDays"
	planReminderSetting        = PlanSetting + ".reminderDays"
	planDownPaymentDaysSetting = PlanSetting + ".downPaymentDays"
	planSelfServiceSetting     = PlanSetting + ".selfService"
	planDefaultSetting         = PlanSetting + ".defaultAction"
	planPenaltySetting         = PlanSetting + ".terminationPenalty"
	planMaxTermMonths          = ".maxTermMonths"
	planMaxArrears             = ".maxArrears"
	planMaxPriorDefaults       = ".maxPriorDefaults"
)

var (
	planTracks              = []string{PlanTrackStandard, PlanTrackHardship}
	planMethods             = []string{PlanMethodAnnuity, PlanMethodEqualPrincipal, PlanMethodSeasonal, PlanMethodStepUp}
	planDefaultActions      = []string{PlanDefaultTerminate, PlanDefaultPropose}
	planTerminationFormulas = []string{domain.Fixed, domain.PercentOfTax, domain.PercentPerMonthUnpaid, domain.PerDayLate}
)

// PaymentsPlansPolicy sets the payments.plans plan policy: the arrears range,
// the repayment tracks and their longest terms, the allowed methods, the down
// payment share, the plan interest rate table, the grace and reminder days,
// the self-service band, what a default does, the termination penalty formula
// kind and the days a taxpayer has to pay a down payment.
type PaymentsPlansPolicy struct {
	ArrearsRange       ArrearsRange               `json:"arrearsRange"`
	Tracks             map[string]PlanTrack       `json:"tracks"`
	Methods            []string                   `json:"methods"`
	StepUpRate         domain.Decimal             `json:"stepUpRate"`
	SeasonalWeights    []int                      `json:"seasonalWeights"` // January through December
	DownPaymentShare   domain.Decimal             `json:"downPaymentShare"`
	InterestRates      DatedTable[domain.Decimal] `json:"interestRates"`
	GraceDays          int                        `json:"graceDays"`
	ReminderDays       int                        `json:"reminderDays"`
	SelfService        PlanSelfServiceBand        `json:"selfService"`
	DefaultAction      string                     `json:"defaultAction"`
	TerminationPenalty string                     `json:"terminationPenalty"`
	DownPaymentDays    int                        `json:"downPaymentDays"`
}

// ArrearsRange bounds the collectable arrears a plan may cover, in pack
// currency.
type ArrearsRange struct {
	Min string `json:"min"`
	Max string `json:"max"`
}

// PlanTrack is one repayment track and its longest term in months.
type PlanTrack struct {
	MaxTermMonths int `json:"maxTermMonths"`
}

// PlanSelfServiceBand limits the arrears, term and earlier defaults for which
// a taxpayer may request a plan without an officer.
type PlanSelfServiceBand struct {
	MaxArrears       string `json:"maxArrears"`
	MaxTermMonths    int    `json:"maxTermMonths"`
	MaxPriorDefaults int    `json:"maxPriorDefaults"`
}

// DownPaymentRequired reports whether the plan policy requires a down payment.
// A zero share means no down payment is required.
func (p PaymentsPlansPolicy) DownPaymentRequired() bool {
	return p.DownPaymentShare.IsPositive()
}

func (p *Pack) checkPaymentsPlans() error {
	plans := p.Payments.Plans
	floor, ceiling, err := plans.ArrearsRange.validate(p)
	if err != nil {
		return err
	}
	if err := plans.validateTracks(); err != nil {
		return err
	}
	if err := plans.validateMethods(); err != nil {
		return err
	}
	if err := plans.validateShare(); err != nil {
		return err
	}
	if err := validateInterestRates(p, planInterestSetting, plans.InterestRates); err != nil {
		return err
	}
	if err := plans.validateDays(); err != nil {
		return err
	}
	if err := plans.validateEnums(); err != nil {
		return err
	}
	return plans.SelfService.validate(p, floor, ceiling, plans.longestTerm())
}

func (r ArrearsRange) validate(p *Pack) (int64, int64, error) {
	floor, err := p.MoneyMinor(r.Min)
	if err != nil || floor <= 0 {
		return 0, 0, invalid(planArrearsRangeSetting+".min", reasonInvalidThreshold)
	}
	ceiling, err := p.MoneyMinor(r.Max)
	if err != nil || ceiling <= 0 {
		return 0, 0, invalid(planArrearsRangeSetting+".max", reasonInvalidThreshold)
	}
	if ceiling <= floor {
		return 0, 0, invalid(planArrearsRangeSetting, reasonUnorderedThresholds)
	}
	return floor, ceiling, nil
}

func (p PaymentsPlansPolicy) validateTracks() error {
	for _, track := range planTracks {
		entry, ok := p.Tracks[track]
		if !ok {
			return invalid(planTracksSetting, "missing track, allowed names are "+strings.Join(planTracks, ", "))
		}
		if entry.MaxTermMonths < 1 {
			return invalid(planTracksSetting+"."+track+planMaxTermMonths, reasonImpossibleRange)
		}
	}
	for name := range p.Tracks {
		if !slices.Contains(planTracks, name) {
			return invalid(planTracksSetting, "unknown track, allowed names are "+strings.Join(planTracks, ", "))
		}
	}
	return nil
}

func (p PaymentsPlansPolicy) validateMethods() error {
	if len(p.Methods) == 0 {
		return invalid(planMethodsSetting, "at least one method required, allowed names are "+strings.Join(planMethods, ", "))
	}
	seen := make(map[string]bool, len(p.Methods))
	for _, method := range p.Methods {
		if !slices.Contains(planMethods, method) {
			return invalid(planMethodsSetting, "unknown method, allowed names are "+strings.Join(planMethods, ", "))
		}
		if seen[method] {
			return invalid(planMethodsSetting, "repeated method")
		}
		seen[method] = true
	}
	if seen[PlanMethodStepUp] && !p.StepUpRate.IsPositive() {
		return invalid(planStepUpSetting, reasonInvalidThreshold)
	}
	// Any month can be the only instalment, and activation needs positive capital.
	if seen[PlanMethodSeasonal] && (len(p.SeasonalWeights) != 12 || slices.Min(p.SeasonalWeights) < 1) {
		return invalid(planWeightsSetting, "expected twelve positive monthly weights")
	}
	return nil
}

func (p PaymentsPlansPolicy) validateShare() error {
	share, ok := new(big.Rat).SetString(p.DownPaymentShare.String())
	if !ok {
		return invalid(planShareSetting, reasonInvalidThreshold)
	}
	if share.Cmp(big.NewRat(1, 1)) > 0 {
		return invalid(planShareSetting, reasonImpossibleRange)
	}
	return nil
}

func (p PaymentsPlansPolicy) validateDays() error {
	if p.GraceDays < 0 {
		return invalid(planGraceSetting, reasonImpossibleRange)
	}
	if p.ReminderDays < 1 {
		return invalid(planReminderSetting, reasonImpossibleRange)
	}
	if p.DownPaymentDays < 1 {
		return invalid(planDownPaymentDaysSetting, reasonImpossibleRange)
	}
	return nil
}

func (p PaymentsPlansPolicy) validateEnums() error {
	if !slices.Contains(planDefaultActions, p.DefaultAction) {
		return invalid(planDefaultSetting, "expected "+strings.Join(planDefaultActions, " or "))
	}
	if !slices.Contains(planTerminationFormulas, p.TerminationPenalty) {
		return invalid(planPenaltySetting, "expected formula from "+strings.Join(planTerminationFormulas, ", "))
	}
	return nil
}

func (b PlanSelfServiceBand) validate(p *Pack, floor, ceiling int64, longestTerm int) error {
	maxArrears, err := p.MoneyMinor(b.MaxArrears)
	if err != nil {
		return invalid(planSelfServiceSetting+planMaxArrears, reasonInvalidThreshold)
	}
	if maxArrears < floor || maxArrears > ceiling {
		return invalid(planSelfServiceSetting+planMaxArrears, reasonImpossibleRange)
	}
	if b.MaxTermMonths < 1 || b.MaxTermMonths > longestTerm {
		return invalid(planSelfServiceSetting+planMaxTermMonths, reasonImpossibleRange)
	}
	if b.MaxPriorDefaults < 0 {
		return invalid(planSelfServiceSetting+planMaxPriorDefaults, reasonImpossibleRange)
	}
	return nil
}

func (p PaymentsPlansPolicy) longestTerm() int {
	longest := 0
	for _, track := range p.Tracks {
		longest = max(longest, track.MaxTermMonths)
	}
	return longest
}
