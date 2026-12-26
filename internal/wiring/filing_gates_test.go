package wiring

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

func TestF3lUnpostedReturnsIncludeOverdueUnfiledPeriods(t *testing.T) {
	t.Parallel()
	_, _, filingStore := openModuleStores(t)
	seedFilingReadViews(t, filingStore)

	filedAt := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	insertF2oObligation(t, filingStore, f2oRegistration, f2oObligation{
		"ob-gates-handed-over", "2026-10-01", "2026-11-01",
		"2026-11-20", "2026-11-20", "", "filed", "return-gates-handed-over"})
	seedFilingTaxReturn(t, filingStore, f2oRegistration, "return-gates-handed-over",
		"ob-gates-handed-over")
	seedFilingReturnVersion(t, filingStore, "return-gates-handed-over", "handed_over", filedAt)

	overdue := []f2oObligation{
		{"ob-gates-unfiled", "2026-12-01", "2027-01-01",
			"2027-01-20", "2027-01-20", "", "overdue", ""},
		{"ob-gates-extended", "2026-11-01", "2026-12-01",
			"2026-12-20", "2026-12-20", "2027-04-01", "open", ""},
		{"ob-gates-due-today", "2027-01-01", "2027-02-01",
			"2027-02-28", "2027-03-01", "", "open", ""},
		{"ob-gates-future", "2027-02-01", "2027-03-01",
			"2027-03-20", "2027-03-22", "", "scheduled", ""},
		{"ob-gates-cancelled", "2026-09-01", "2026-10-01",
			"2026-10-20", "2026-10-20", "", "cancelled", ""},
		{"ob-gates-waived", "2026-08-01", "2026-09-01",
			"2026-09-20", "2026-09-20", "", "waived", ""},
	}
	for _, item := range overdue {
		insertF2oObligation(t, filingStore, f2oRegistration, item)
	}
	insertF2oObligation(t, filingStore, "typereg-f2o-other-taxpayer", f2oObligation{
		"ob-gates-other-taxpayer", "2026-12-01", "2027-01-01",
		"2027-01-20", "2027-01-20", "", "overdue", ""})
	insertF2oObligation(t, filingStore, "typereg-f2o-payroll", f2oObligation{
		"ob-gates-payroll", "2026-12-01", "2027-01-01",
		"2027-01-20", "2027-01-20", "", "overdue", ""})

	_, pack := wiringPack(t)
	c := clock.NewFixedClock(time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC))
	ports := newFilingPortsAt(filingStore, pack, c)

	items, err := ports.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType,
	})
	if err != nil {
		t.Fatalf("UnpostedReturns: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("unposted returns = %+v, want handed_over version and overdue unfiled period", items)
	}
	want := []registration.UnpostedReturn{
		{Obligation: "ob-gates-handed-over", TaxType: f2oTaxType, UnpostedAt: filedAt},
		{Obligation: "ob-gates-unfiled", TaxType: f2oTaxType},
	}
	for i := range want {
		if items[i].Obligation != want[i].Obligation || items[i].TaxType != want[i].TaxType ||
			items[i].Processed || !items[i].UnpostedAt.Equal(want[i].UnpostedAt) {
			t.Fatalf("unposted return %d = %+v, want %+v", i, items[i], want[i])
		}
	}
}

func TestF3lUnpostedReturnsFallsBackWithoutPackAndRefusesInvalidZone(t *testing.T) {
	t.Parallel()
	_, _, filingStore := openModuleStores(t)
	seedFilingReadViews(t, filingStore)
	insertF2oObligation(t, filingStore, f2oRegistration, f2oObligation{
		"ob-gates-fallback", "2020-01-01", "2020-02-01",
		"2020-02-20", "2020-02-20", "", "overdue", ""})
	query := registration.UnpostedReturnsQuery{Taxpayer: f2oTaxpayer, TaxType: f2oTaxType}

	fallback := newFilingPortsAt(filingStore, nil, nil)
	items, err := fallback.UnpostedReturns(t.Context(), query)
	if err != nil || len(items) != 1 || items[0].Obligation != "ob-gates-fallback" ||
		!items[0].UnpostedAt.IsZero() {
		t.Fatalf("fallback unposted returns = %+v, %v; want undated ob-gates-fallback", items, err)
	}

	c, pack := wiringPack(t)
	pack.Timezone = "Not/AZone"
	broken := newFilingPortsAt(filingStore, pack, c)
	if _, err := broken.UnpostedReturns(t.Context(), query); err == nil {
		t.Fatal("UnpostedReturns with an invalid pack zone returned nil error")
	}
}
