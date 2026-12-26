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
	return i.validateRates(p)
}

func (i InterestPolicy) validateRates(p *Pack) error {
	const rates = "accounting.interest.rates"
	if err := i.Rates.validate(p, rates); err != nil {
		return err
	}
	for _, row := range i.Rates {
		if row.Value.String() == "" {
			return invalid(rates, "missing interest rate on "+row.From)
		}
	}
	return nil
}
