package countrypack

import "github.com/mtjikuzu/civiclevy/internal/domain"

// InterestPolicy sets the late-payment interest rules for an edition.
// Rates are annual fractions. CapRatio is a multiple of the unpaid tax.
type InterestPolicy struct {
	DayCount      string                     `json:"dayCount"`
	Compounding   string                     `json:"compounding"`
	GraceDays     int                        `json:"graceDays"`
	GraceRunsFrom string                     `json:"graceRunsFrom,omitempty"`
	CapRatio      domain.Decimal             `json:"capRatio"`
	Rates         DatedTable[domain.Decimal] `json:"rates"`
	Cadence       string                     `json:"cadence"`
}

func (i InterestPolicy) validate(p *Pack) error {
	const setting = "accounting.interest."
	if i.DayCount != "act_365" && i.DayCount != "act_360" && i.DayCount != "thirty_360" {
		return invalid(setting+"dayCount", "expected act_365, act_360 or thirty_360")
	}
	if i.Compounding != "simple" && i.Compounding != "monthly" {
		return invalid(setting+"compounding", "expected simple or monthly")
	}
	if i.GraceDays < 0 {
		return invalid(setting+"graceDays", "expected nonnegative days")
	}
	omitStart := i.GraceDays == 0 && i.GraceRunsFrom == ""
	if !omitStart && i.GraceRunsFrom != "due_date" && i.GraceRunsFrom != "end_of_grace" {
		return invalid(setting+"graceRunsFrom", "expected due_date or end_of_grace")
	}
	if i.CapRatio.String() == "" {
		return invalid(setting+"capRatio", "missing interest cap")
	}
	if i.Cadence != "daily" && i.Cadence != "monthly" {
		return invalid(setting+"cadence", "expected daily or monthly")
	}
	return validateInterestRates(p, "accounting.interest.rates", i.Rates)
}

// RefundPolicy gives Payments the claim age limit and Accounting the
// annual fractions to apply to the eligible delay reported by Payments.
// InterestFloor and AnnualCap are optional money amounts at the pack scale;
// an empty or zero amount disables the floor or the cap.
type RefundPolicy struct {
	AgeLimitDays  int                        `json:"ageLimitDays"`
	InterestFloor string                     `json:"interestFloor,omitempty"`
	AnnualCap     string                     `json:"annualCap,omitempty"`
	InterestRates DatedTable[domain.Decimal] `json:"interestRates"`
}

func (r RefundPolicy) validate(p *Pack) error {
	if r.AgeLimitDays < 1 {
		return invalid("accounting.refunds.ageLimitDays", reasonImpossibleRange)
	}
	if _, err := r.InterestFloorMinor(p); err != nil {
		return invalid("accounting.refunds.interestFloor", reasonInvalidThreshold)
	}
	if _, err := r.AnnualCapMinor(p); err != nil {
		return invalid("accounting.refunds.annualCap", reasonInvalidThreshold)
	}
	return validateInterestRates(p, "accounting.refunds.interestRates", r.InterestRates)
}

// InterestFloorMinor parses the smallest interest worth crediting.
func (r RefundPolicy) InterestFloorMinor(p *Pack) (int64, error) {
	return optionalMoneyMinor(p, r.InterestFloor)
}

// AnnualCapMinor parses the yearly interest limit for one taxpayer.
func (r RefundPolicy) AnnualCapMinor(p *Pack) (int64, error) {
	return optionalMoneyMinor(p, r.AnnualCap)
}

func optionalMoneyMinor(p *Pack, raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	return p.MoneyMinor(raw)
}

func validateInterestRates(p *Pack, rates string, rows DatedTable[domain.Decimal]) error {
	if err := rows.validate(p, rates); err != nil {
		return err
	}
	for _, row := range rows {
		if row.Value.String() == "" {
			return invalid(rates, "missing interest rate on "+row.From)
		}
	}
	return nil
}
