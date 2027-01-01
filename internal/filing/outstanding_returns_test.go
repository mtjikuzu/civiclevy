package filing_test

import (
	"context"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	outstandingTaxpayer      = "taxpayer-000000901"
	outstandingOtherTaxpayer = "taxpayer-000000902"
)

func seedOutstandingReturnFixture(t *testing.T, st *store.Store) {
	t.Helper()
	insertFilingView(t, st, "typereg-returns", "000000901", "principal-owner", "A", "vat")
	insertFilingView(t, st, "typereg-returns-other-taxpayer", "000000902", "principal-owner", "A", "vat")
	insertFilingView(t, st, "typereg-returns-payroll", "000000901", "principal-owner", "A", "payroll")
	for _, item := range []f1eObligation{
		{ref: "ob-returns-due", registration: "typereg-returns", periodStart: "2027-01-01",
			periodEnd: "2027-02-01", opensOn: "2027-01-01",
			statutory: "2027-01-20", effective: "2027-01-20", state: "open"},
		{ref: "ob-returns-extended", registration: "typereg-returns", periodStart: "2026-12-01",
			periodEnd: "2027-01-01", opensOn: "2026-12-01",
			statutory: "2027-01-20", effective: "2027-01-20", extended: "2027-02-19", state: "overdue"},
		{ref: "ob-returns-filed", registration: "typereg-returns", periodStart: "2026-11-01",
			periodEnd: "2026-12-01", opensOn: "2026-11-01",
			statutory: "2026-12-20", effective: "2026-12-20", state: "filed", filedReturn: "return-filed"},
		{ref: "ob-returns-cancelled", registration: "typereg-returns", periodStart: "2026-10-01",
			periodEnd: "2026-11-01", opensOn: "2026-10-01",
			statutory: "2026-11-20", effective: "2026-11-20", state: "cancelled"},
		{ref: "ob-returns-waived", registration: "typereg-returns", periodStart: "2026-09-01",
			periodEnd: "2026-10-01", opensOn: "2026-09-01",
			statutory: "2026-10-20", effective: "2026-10-20", state: "waived"},
		{ref: "ob-returns-future", registration: "typereg-returns", periodStart: "2027-02-01",
			periodEnd: "2027-03-01", opensOn: "2027-02-01",
			statutory: "2027-02-20", effective: "2027-02-20", state: "open"},
		{ref: "ob-returns-other", registration: "typereg-returns-other-taxpayer",
			periodStart: "2027-01-01", periodEnd: "2027-02-01", opensOn: "2027-01-01",
			statutory: "2027-01-20", effective: "2027-01-20", state: "open"},
		{ref: "ob-returns-payroll", registration: "typereg-returns-payroll",
			periodStart: "2027-01-01", periodEnd: "2027-02-01", opensOn: "2027-01-01",
			statutory: "2027-01-20", effective: "2027-01-20", state: "open"},
	} {
		insertFilingObligation(t, st, item)
	}
}

func TestOutstandingReturnsQueryListsDueUnfiledObligations(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	seedOutstandingReturnFixture(t, st)
	query := &filing.OutstandingReturnsQuery{Store: st}

	items, err := query.OutstandingReturns(t.Context(), outstandingTaxpayer, "vat", "2027-02-10")
	if err != nil {
		t.Fatalf("OutstandingReturns: %v", err)
	}
	if len(items) != 1 || items[0] != (filing.OutstandingReturn{
		Obligation: "ob-returns-due", PeriodStart: "2027-01-01",
		PeriodEnd: "2027-02-01", DueDate: "2027-01-20",
	}) {
		t.Fatalf("outstanding returns = %+v, want only ob-returns-due", items)
	}
	throughExtended, err := query.OutstandingReturns(t.Context(), outstandingTaxpayer, "vat", "2027-02-19")
	if err != nil || len(throughExtended) != 2 || throughExtended[1].Obligation != "ob-returns-extended" ||
		throughExtended[1].DueDate != "2027-02-19" {
		t.Fatalf("outstanding returns through extended date = %+v, %v", throughExtended, err)
	}
	empty, err := query.OutstandingReturns(t.Context(), outstandingTaxpayer, "vat", "2026-12-31")
	if err != nil || len(empty) != 0 || empty == nil {
		t.Fatalf("early outstanding returns = %#v, %v; want empty non-nil", empty, err)
	}
	other, err := query.OutstandingReturns(t.Context(), outstandingOtherTaxpayer, "vat", "2027-02-10")
	if err != nil || len(other) != 1 || other[0].Obligation != "ob-returns-other" {
		t.Fatalf("other taxpayer outstanding returns = %+v, %v", other, err)
	}
}

func TestOutstandingReturnsQueryRejectsUnavailableInput(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	query := &filing.OutstandingReturnsQuery{Store: st}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := query.OutstandingReturns(cancelled, outstandingTaxpayer, "vat", "2027-02-10"); err == nil {
		t.Fatal("cancelled outstanding returns read succeeded")
	}
	if _, err := (&filing.OutstandingReturnsQuery{}).OutstandingReturns(
		t.Context(), outstandingTaxpayer, "vat", "2027-02-10"); err == nil {
		t.Fatal("outstanding returns without store succeeded")
	}
	if _, err := query.OutstandingReturns(t.Context(), "", "vat", "2027-02-10"); err == nil {
		t.Fatal("outstanding returns without taxpayer succeeded")
	}
	if _, err := query.OutstandingReturns(t.Context(), outstandingTaxpayer, "vat", "not-a-day"); err == nil {
		t.Fatal("outstanding returns with invalid day succeeded")
	}
}

func TestRegistryReadsApplyLocalCutoffs(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	seedOutstandingReturnFixture(t, st)
	q := filing.RegistryReads{Store: st}
	ctx := t.Context()
	for _, tc := range []struct {
		day   string
		count int
	}{{"2027-01-20", 0}, {"2027-01-21", 1}, {"2027-02-19", 1}, {"2027-02-20", 2}} {
		rows, err := q.UnpostedReturns(ctx, outstandingTaxpayer, "vat", tc.day)
		if err != nil || len(rows) != tc.count {
			t.Fatalf("unposted on %s = %+v, %v", tc.day, rows, err)
		}
	}
	if _, err := q.UnpostedReturns(ctx, outstandingTaxpayer, "vat", "invalid"); err == nil {
		t.Fatal("invalid overdue cutoff accepted")
	}
	if start, err := q.OpenedThrough(ctx, "typereg-returns", "2026-08-31"); err != nil || !start.IsZero() {
		t.Fatalf("before first opening = %v, %v", start, err)
	}
	if start, err := q.OpenedThrough(ctx, "typereg-returns", "2027-01-01"); err != nil || start.Format(time.DateOnly) != "2027-01-01" {
		t.Fatalf("on opening day = %v, %v", start, err)
	}
	if _, err := q.OpenedThrough(ctx, "typereg-returns", "invalid"); err == nil {
		t.Fatal("invalid opening cutoff accepted")
	}
	if _, err := q.DraftReturns(ctx, "", "vat"); err == nil {
		t.Fatal("missing taxpayer accepted")
	}
	if _, err := st.Exec(ctx, `UPDATE registration_view SET view_state='stale' WHERE registration_reference='typereg-returns'`); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DraftReturns(ctx, outstandingTaxpayer, "vat"); err == nil {
		t.Fatal("stale view accepted")
	}
	if _, err := q.DraftReturns(ctx, outstandingTaxpayer, "payroll"); err != nil {
		t.Fatalf("unrelated stale view blocked payroll: %v", err)
	}
}
