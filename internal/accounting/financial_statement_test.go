package accounting

import (
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
)

const performancePath = yearPath + "/financial-statements?kind=performance"

func TestFinancialStatementScopeAndKind(t *testing.T) {
	t.Parallel()
	p := newPostingFixture(t)
	h := NewPeriodHandler(p.store, p.pack, audit.NewWriter(p.clock))
	actor := accountOfficer()
	var problem api.Problem
	getLedgerResource(t, h, actor, yearPath+"/financial-statements?kind=unknown", 422, &problem)
	if len(problem.Errors) != 1 || problem.Errors[0].Pointer != "/kind" || problem.Errors[0].Reason != "statement_kind_unknown" {
		t.Fatal(problem)
	}
	getLedgerResource(t, h, actor, performancePath, 404, nil)
	getLedgerResource(t, h, actor, performancePath+"&period=invalid", 422, nil)
	actor.Offices = nil
	getLedgerResource(t, h, actor, performancePath, 403, nil)
}

// JL50. An agency collection held in suspense only moves cash and liabilities.
func TestPerformanceExcludesAgencyReceipt(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	w := jobWorker(t, f.store, f.fx.Clock.Now())
	if err := w.ExtendPeriodTotals(t.Context(), f.fx.Pack); err != nil {
		t.Fatal(err)
	}
	h := NewPeriodHandler(f.store, f.fx.Pack, audit.NewWriter(f.fx.Clock))
	var report performanceStatement
	getLedgerResource(t, h, f.maker, "/api/v1/fiscal-years/2027/financial-statements?kind=performance", 200, &report)
	if !report.Provisional || report.CompleteThroughJournal == "" || report.Revenue.Amount != "0.00" || len(report.Revenue.Accounts) != 0 {
		t.Fatalf("agency receipt = %+v", report)
	}
}

func TestFinancialStatementUnavailable(t *testing.T) {
	t.Parallel()
	getLedgerResource(t, NewPeriodHandler(nil, acctest.New(t).Pack, nil), accountOfficer(), performancePath, 503, nil)
}

func readPerformance(t *testing.T, p postingFixture, period string) performanceStatement {
	t.Helper()
	path := performancePath
	if period != "" {
		path += "&period=" + period
	}
	var report performanceStatement
	getLedgerResource(t, NewPeriodHandler(p.store, p.pack, audit.NewWriter(p.clock)), accountOfficer(), path, 200, &report)
	return report
}

func TestPerformanceNamesLastCountedJournalForOpenMonth(t *testing.T) {
	t.Parallel()
	p := newPostingFixture(t)
	first, err := p.post(t.Context(), p.entry("first"))
	if err != nil {
		t.Fatal(err)
	}
	extendTrialTotals(t, p)
	second, err := p.post(t.Context(), p.entry("next"))
	if err != nil {
		t.Fatal(err)
	}
	month := readPerformance(t, p, february)
	if !month.Provisional || month.Period != february || month.CompleteThroughJournal != first.Reference ||
		month.Revenue.Amount != "12.34" || month.Currency != p.pack.Currency || month.Kind != "performance" {
		t.Fatalf("open month = %+v", month)
	}
	extendTrialTotals(t, p)
	year := readPerformance(t, p, "")
	if !year.Provisional || year.CompleteThroughJournal != second.Reference || year.Surplus.Amount != "24.68" {
		t.Fatalf("open year = %+v", year)
	}
	h := NewPeriodHandler(p.store, p.pack, audit.NewWriter(p.clock))
	getLedgerResource(t, h, accountOfficer(), performancePath+"&period=2026-04", 404, nil)
	checkPerformanceRange(t, p, second.ID)
}

func checkPerformanceRange(t *testing.T, p postingFixture, journal int64) {
	t.Helper()
	// Simulate an impairment expense in the trial balance, then exceed
	// the signed minor-unit range across two individual revenue leaves.
	_, err := p.store.Exec(t.Context(), `INSERT INTO period_total
	(period,ledger_account,tax_type,debit_minor,credit_minor,built_through_journal_id)
	VALUES ($1,'5140','',3000,0,$2), ($1,'1180','',0,3000,$2)`, february, journal)
	if err != nil {
		t.Fatal(err)
	}
	if got := readPerformance(t, p, ""); got.Expenses.Amount != "30.00" || got.Surplus.Amount != "-5.32" {
		t.Fatalf("deficit = %+v", got)
	}
	_, err = p.store.Exec(t.Context(), `INSERT INTO period_total
	(period,ledger_account,tax_type,debit_minor,credit_minor,built_through_journal_id)
	VALUES ($1,'4110','',0,9223372036854775807,$2)`, february, journal)
	if err != nil {
		t.Fatal(err)
	}
	h := NewPeriodHandler(p.store, p.pack, audit.NewWriter(p.clock))
	getLedgerResource(t, h, accountOfficer(), performancePath, 500, nil)
}

// JL50. Compare to the posted transfer on both sides of the totals job.
func checkClosedPerformance(t *testing.T, p postingFixture, through string) {
	t.Helper()
	var transfer int64
	err := p.store.QueryRow(t.Context(), `SELECT l.amount_minor FROM ledger_line l
	JOIN ledger_entry e ON e.id=l.entry_id
	WHERE e.kind='closing' AND l.ledger_account='3100' AND l.side='credit'`).Scan(&transfer)
	if err != nil {
		t.Fatal(err)
	}
	report := readPerformance(t, p, "")
	if report.Provisional || report.FiscalYear != 2026 || report.Period != "" || report.CompleteThroughJournal != through ||
		report.Revenue.Amount != "900000.00" || report.Expenses.Amount != "40000.00" ||
		report.Surplus.Amount != chargeMoney(t, p.pack, transfer).String() {
		t.Fatalf("closed year = %+v, transfer = %d", report, transfer)
	}
	if !slices.Equal(report.Revenue.Accounts, []string{"4100"}) || !slices.Equal(report.Expenses.Accounts, []string{"5100"}) ||
		!slices.Equal(report.Surplus.Accounts, []string{"4100", "5100"}) || len(report.Lines) != 4 {
		t.Fatalf("account sources = %+v", report)
	}
	group, leaf := report.Lines[0], report.Lines[2]
	if group.Code != "4000" || group.Level != 2 || group.Amount != report.Revenue.Amount ||
		!slices.Equal(group.Accounts, report.Revenue.Accounts) || leaf.Code != "4100" || leaf.Level != 3 || leaf.Amount != group.Amount {
		t.Fatalf("revenue hierarchy = %+v", report.Lines)
	}
	march := readPerformance(t, p, lastMonth)
	if march.Provisional || march.Revenue.Amount != "899987.66" || march.Surplus.Amount != "859987.66" {
		t.Fatalf("final month = %+v", march)
	}
}
