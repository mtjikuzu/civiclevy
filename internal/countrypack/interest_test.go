package countrypack

import (
	"strings"
	"testing"
)

func TestReferenceInterestPolicy(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	policy := p.Accounting.Interest
	if policy.DayCount != "act_365" || policy.Compounding != "simple" || policy.Cadence != "daily" ||
		policy.CapRatio.String() != "1" || policy.GraceDays != 5 || policy.GraceRunsFrom != "due_date" {
		t.Fatalf("reference interest policy = %+v", policy)
	}
	row, err := policy.Rates.Lookup(p, p.ValidUntil)
	if err != nil || row.Value.String() != "0.12" {
		t.Fatalf("final annual rate = %+v, %v", row, err)
	}
}

const (
	leapDay       = "2028-02-29"
	rateChangeDay = "2028-03-01"
)

func loadInterestChange(t *testing.T, until string) (*Pack, error) {
	t.Helper()
	return loadMutated(t, func(m map[string]any) {
		policy := obj(obj(m, "accounting"), "interest")
		policy["dayCount"] = "act_360"
		policy["compounding"] = "monthly"
		policy["cadence"] = "monthly"
		policy["graceRunsFrom"] = "end_of_grace"
		policy["rates"] = []any{
			map[string]any{"id": "late", "from": rateChangeDay, "value": "0.105"},
			map[string]any{"id": "early", "from": m["validFrom"], "until": until, "value": "0.12"},
		}
	})
}

func TestLoadInterestNamesFirstMissingDay(t *testing.T) {
	t.Parallel()
	_, err := loadInterestChange(t, leapDay)
	if err == nil || !strings.Contains(err.Error(), "accounting.interest.rates") || !strings.Contains(err.Error(), leapDay) {
		t.Fatalf("expected missing interest rate on leap day, got %v", err)
	}
}

func TestLoadInterestRateChange(t *testing.T) {
	t.Parallel()
	p, err := loadInterestChange(t, rateChangeDay)
	if err != nil {
		t.Fatal(err)
	}
	for day, want := range map[string]string{leapDay: "0.12", rateChangeDay: "0.105"} {
		row, err := p.Accounting.Interest.Rates.Lookup(p, day)
		if err != nil || row.Value.String() != want {
			t.Errorf("annual rate on %s = %+v, %v, want %s", day, row, err, want)
		}
	}
}

func TestLoadRejectsInvalidInterestPolicy(t *testing.T) {
	t.Parallel()
	for field, value := range map[string]any{
		"dayCount": "unknown", "compounding": "weekly", "cadence": "weekly",
		"graceDays": -1, "graceRunsFrom": "unknown", "capRatio": nil,
		"rates": []any{map[string]any{"id": "missing", "from": "2026-01-01"}},
	} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				obj(obj(m, "accounting"), "interest")[field] = value
			})
			if err == nil || !strings.Contains(err.Error(), "accounting.interest."+field) {
				t.Fatalf("expected %s error, got %v", field, err)
			}
		})
	}
}

func TestRefundPolicy(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	refunds := p.Accounting.Refunds
	row, err := refunds.InterestRates.Lookup(p, p.ValidFrom)
	if err != nil || refunds.AgeLimitDays != 30 || row.Value.String() != "0.10" {
		t.Fatalf("reference refund policy = %+v, %v", refunds, err)
	}
	for field, value := range map[string]any{"ageLimitDays": 0, "interestRates": nil} {
		_, err := loadMutated(t, func(m map[string]any) {
			obj(obj(m, "accounting"), "refunds")[field] = value
		})
		if err == nil || !strings.Contains(err.Error(), "accounting.refunds."+field) {
			t.Errorf("expected invalid refund %s, got %v", field, err)
		}
	}
}
