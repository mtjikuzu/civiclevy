package countrypack

import (
	"strings"
	"testing"
)

func TestF5hCorrectionAppendixFamilyRendersCorrectedLines(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	family, ok := pack.Notices["filing_correction_appendix"]
	if !ok || len(family.Active("en", "2026-06-15")) == 0 {
		t.Fatalf("filing_correction_appendix family = %+v, want an active email template", family)
	}
	line := "/fields/box_05_net_tax_due: original 5000.00, corrected 6000.00, difference -1000.00"
	body := family.Render(family.Templates[0], map[string]string{
		"notice_number": "notice-000003", "assessment_notice_number": "notice-000002",
		"period_start": "2026-12-01", "period_end": "2027-01-01", "version": "2",
		"corrections": line, "email": "ada@example.test", "phone": "+12345678",
	})
	for _, want := range []string{
		"notice-000003", "notice-000002", "2026-12-01", "2027-01-01", "version 2",
		line, "****st", "****78",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("correction appendix body %q does not contain %q", body, want)
		}
	}
	for _, forbidden := range []string{"ada@example.test", "+12345678"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("correction appendix body %q exposes contact detail %q", body, forbidden)
		}
	}
}
