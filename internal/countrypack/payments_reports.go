package countrypack

import "strings"

const settingPaymentReports = "payments.reports"

// PaymentsReportsPolicy configures the report kinds the Payments module builds.
type PaymentsReportsPolicy struct {
	Kinds []string `json:"kinds"`
}

func (p *Pack) checkPaymentReports() error {
	kinds := p.Payments.Reports.Kinds
	if len(kinds) == 0 {
		return invalid(settingPaymentReports, reasonMissingCode)
	}
	if err := unique(settingPaymentReports, kinds, strings.TrimSpace); err != nil {
		return err
	}
	for _, kind := range kinds {
		if !lowerCodePattern.MatchString(kind) {
			return invalid(settingPaymentReports, reasonInconsistentFormat)
		}
	}
	return nil
}

// PaymentReportKinds returns the report kinds configured by the pack.
func (p *Pack) PaymentReportKinds() []string {
	if p == nil {
		return nil
	}
	return append([]string(nil), p.Payments.Reports.Kinds...)
}

// HasPaymentReportKind reports whether kind is one of the configured report kinds.
func (p *Pack) HasPaymentReportKind(kind string) bool {
	if p == nil {
		return false
	}
	for _, candidate := range p.Payments.Reports.Kinds {
		if candidate == kind {
			return true
		}
	}
	return false
}
