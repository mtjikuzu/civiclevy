package countrypack

import "time"

// Start policy codes and the safe alignment refusal.
const (
	ReasonStartNotAligned = "start_not_aligned"
	firstOfMonth          = "first_of_month"
	IncomeCommencement    = "commencement"
	IncomeApproval        = "approval"
)

// WithBackdateAuthority relaxes only the historical ceiling after staff
// authority and the supporting attachment have been verified.
func WithBackdateAuthority() EvalOption {
	return func(c *evalConfig) { c.backdateAuthorized = true }
}

func (t TaxType) checkStartPolicy() error {
	if months := t.VATStartMonths; months != nil && (t.Eligibility != TaxTypeVAT || *months < 1 || *months > 2) {
		return invalid(settingTaxTypes, "VAT start must be the first or second month after approval")
	}
	if t.IncomeStart != "" && (t.Eligibility != TaxTypeIncome || (t.IncomeStart != IncomeCommencement && t.IncomeStart != IncomeApproval)) {
		return invalid(settingTaxTypes, "invalid income start rule")
	}
	if t.StartAlignment != "" && t.StartAlignment != "any_day" && t.StartAlignment != firstOfMonth {
		return invalid(settingTaxTypes, "invalid start alignment")
	}
	if t.BackdateDays < 0 || (t.StartHorizonDays != nil && *t.StartHorizonDays <= 0) {
		return invalid(settingTaxTypes, "invalid start limits")
	}
	return nil
}

// AlignedStart returns the earliest permitted calendar day on or after day.
func (t TaxType) AlignedStart(day string) string {
	if t.VATStartMonths == nil && t.StartAlignment != firstOfMonth {
		return day
	}
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return day
	}
	if t.VATStartMonths != nil {
		return t.earliestStart(d).Format(time.DateOnly)
	}
	if d.Day() == 1 {
		return day
	}
	return d.AddDate(0, 1, 1-d.Day()).Format(time.DateOnly)
}

// ApprovalStart preserves a declared commencement or an ordinary backdate.
// A request overtaken by review still starts at the next aligned approval day.
func (t TaxType) ApprovalStart(start, requested, approved string) string {
	if t.IncomeStart == IncomeCommencement || (t.Eligibility != TaxTypeIncome && start < requested) {
		return start
	}
	return max(start, t.AlignedStart(approved))
}

func (t TaxType) earliestStart(today time.Time) time.Time {
	if t.VATStartMonths != nil {
		return today.AddDate(0, *t.VATStartMonths, 1-today.Day())
	}
	return today.AddDate(0, 0, -t.BackdateDays)
}
