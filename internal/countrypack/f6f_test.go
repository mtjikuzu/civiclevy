package countrypack

import (
	"strings"
	"testing"
)

func TestF6fDeemedAssessmentNoticeFamilyRenders(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	family, ok := pack.Notices["filing_deemed_assessment_notice"]
	if !ok || len(family.Active("en", "2026-06-15")) == 0 {
		t.Fatalf("filing_deemed_assessment_notice family = %+v, want an active email template", family)
	}
	body := family.Render(family.Templates[0], map[string]string{
		"notice_number": "notice-000003", "period_start": "2026-12-01",
		"period_end": "2027-01-01", "version": "1",
		"assessed_tax_due": "50000.00", "currency": "example",
		"due_date": "2027-02-20", "email": "ada@example.test", "phone": "+12345678",
	})
	for _, want := range []string{
		"notice-000003", "2026-12-01", "2027-01-01", "version 1",
		"assessed tax due 50000.00 example", "due 2027-02-20", "****st", "****78",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("deemed notice body %q does not contain %q", body, want)
		}
	}
}

func TestF6fDeemedAssessmentNoticeMissingOrInactiveRefusesLoad(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(map[string]any){
		"missing": func(m map[string]any) {
			delete(obj(m, noticeSetting), "filing_deemed_assessment_notice")
		},
		"future": func(m map[string]any) {
			family := obj(obj(m, noticeSetting), "filing_deemed_assessment_notice")
			for _, raw := range arr(family, "templates") {
				raw.(map[string]any)["effectiveFrom"] = "2027-01-01"
			}
		},
		"expired": func(m map[string]any) {
			family := obj(obj(m, noticeSetting), "filing_deemed_assessment_notice")
			for _, raw := range arr(family, "templates") {
				raw.(map[string]any)["effectiveFrom"] = "2026-01-01"
				raw.(map[string]any)["effectiveUntil"] = "2026-01-02"
			}
		},
	} {
		_, err := loadMutated(t, mutate)
		if err == nil || !strings.Contains(err.Error(), "filing_deemed_assessment_notice") {
			t.Errorf("%s filing_deemed_assessment_notice templates: err = %v, want error naming family",
				name, err)
		}
	}
}
