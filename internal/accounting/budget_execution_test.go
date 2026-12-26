package accounting

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const (
	executionURL   = "/api/v1/budget-execution?fiscal_year=2026&through_month="
	executionDraft = `{"fiscal_year":2026,"lines":[
		{"month":"2026-02","ledger_account":"4100","tax_type":"vat","office":"A","amount":"100000.00"},
		{"month":"2026-02","ledger_account":"4100","tax_type":"vat","office":"B","amount":"10.00"},
		{"month":"2026-03","ledger_account":"4000","tax_type":"vat","office":"A","amount":"1.00"}]}`
	noBudget    = "budget_not_approved"
	zeroBudget  = "0.00"
	uncollected = "20000.00"
)

func approveExecutionBudget(t *testing.T, f requestFixture, proposal string) {
	t.Helper()
	body := f.call(t, f.maker, budgetURL, proposal, 200, "")
	var draft Request
	if err := json.Unmarshal([]byte(body), &draft); err != nil {
		t.Fatal(err)
	}
	path := RequestsPath + draft.Reference
	f.call(t, f.maker, path+submitPath, revOne, 200, "")
	if proposal == executionDraft {
		f.call(t, f.maker, executionURL+february, "", 409, noBudget)
	}
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
}

func TestBudgetExecutionRequiresApprovedBudgetInScope(t *testing.T) {
	t.Parallel()
	f := budgetSetup(t)
	f.call(t, f.other, executionURL+february, "", 409, noBudget)
	f.call(t, f.other, executionURL+"2026-04", "", 422, "month_outside_year")
	f.call(t, f.other, "/api/v1/budget-execution", "", 422, invalidBudget)
	f.call(t, checker("outsider", "unknown"), executionURL+february, "", 403, "role_missing")
	approveExecutionBudget(t, f, executionDraft)
	outside := f.other
	outside.Office, outside.Offices = "B", []auth.Office{"B"}
	f.call(t, outside, executionURL+february, "", 404, "")
	empty := readExecution(t, f, "2025-04")
	if empty.Lines == nil || len(empty.Lines) != 0 || empty.CompleteThroughJournal != "" {
		t.Fatalf("before first budget line: %+v", empty)
	}
	revision := `{"replaces_version":1,` + strings.Replace(executionDraft[1:], "100000.00", "250.00", 1)
	approveExecutionBudget(t, f, revision)
	current := readExecution(t, f, february)
	if current.BudgetVersion != 2 || len(current.Lines) != 2 || current.Lines[0].CashVariance != "250.00" {
		t.Fatalf("revised budget: %+v", current)
	}
}

func readExecution(t *testing.T, f requestFixture, month string) BudgetExecution {
	t.Helper()
	body := f.call(t, f.maker, executionURL+month, "", 200, "")
	var report BudgetExecution
	if err := json.Unmarshal([]byte(body), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

// JL52 uses cleared credit and the actual allocation journal shape. A receipt
// alone must not count as cash applied to the budgeted tax.
func TestBudgetExecutionReconcilesAllocatedCash(t *testing.T) {
	t.Parallel()
	f, p := officerPostingSetup(t, "allocation", "allocation_reversal")
	approveExecutionBudget(t, f, executionDraft)
	ctx := t.Context()
	p.amount = chargeMoney(t, p.pack, 9000000)
	entry := p.entry("current")
	p.amount = chargeMoney(t, p.pack, 8000000)
	first, err := p.post(ctx, entry, p.payment())
	if err != nil {
		t.Fatal(err)
	}
	extendTrialTotals(t, p)
	second := postBudgetMovement(t, p, p.allocationEntry(t, "part", 7000000))
	checkFebruary(t, f, first.Reference, zeroBudget, "100000.00", "90000.00")
	extendTrialTotals(t, p)
	checkFebruary(t, f, second.Reference, "70000.00", "30000.00", uncollected)
	checkLaterCollections(t, f, p, second.Reference)

	// The individual movements fit in minor units but the variance does not.
	if _, err := p.store.Exec(ctx, `UPDATE period_total SET debit_minor=9223372036854775807
		WHERE ledger_account='4100' AND period=$1`, february); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, executionURL+february, "", 500, "")
}

func checkLaterCollections(t *testing.T, f requestFixture, p postingFixture, februaryJournal string) {
	t.Helper()
	const march = "2026-03"
	p.clock = clock.NewFixedClock(p.clock.Now().AddDate(0, 0, 31))
	later := p.allocationEntry(t, "later", 1000000)
	third := postBudgetMovement(t, p, later)
	extendTrialTotals(t, p)
	checkFebruary(t, f, februaryJournal, "70000.00", "30000.00", uncollected)
	full := readExecution(t, f, march)
	if len(full.Lines) != 3 || full.Lines[2].CashVariance != "-9999.00" || full.Reconciliation != (BudgetReconciliation{"10000.00", zeroBudget}) {
		t.Fatalf("later collection on a budgeted parent: %+v", full)
	}

	later.Kind = "allocation_reversal"
	later.ReversesEntryID = &third.EntryIDs[0]
	part := &later.Parts[0]
	part.Debit, part.Credit = part.Credit, part.Debit
	postBudgetMovement(t, p, later)
	extendTrialTotals(t, p)
	reversed := readExecution(t, f, march)
	if reversed.Lines[2].CashCollected != zeroBudget || reversed.Reconciliation.RecognisedNotCollected != uncollected {
		t.Fatalf("reversal: %+v", reversed)
	}

	// The same liability now predates the new fiscal year. Its collection
	// must not reduce the uncollected amount of this year's assessments.
	approveExecutionBudget(t, f, `{"fiscal_year":2027,"lines":[
		{"month":"2026-04","ledger_account":"4100","tax_type":"vat","office":"A","amount":"40000.00"}]}`)
	p.clock = clock.NewFixedClock(p.clock.Now().AddDate(0, 1, 0))
	postBudgetMovement(t, p, p.allocationEntry(t, "next-year", 1000000))
	extendTrialTotals(t, p)
	body := f.call(t, f.maker, "/api/v1/budget-execution?fiscal_year=2027&through_month=2026-04", "", 200, "")
	var next BudgetExecution
	if err := json.Unmarshal([]byte(body), &next); err != nil || next.Reconciliation != (BudgetReconciliation{zeroBudget, "10000.00"}) {
		t.Fatal(body)
	}
}

func (p postingFixture) allocationEntry(t *testing.T, ref string, minor int64) postingEntry {
	t.Helper()
	entry := p.entry(ref)
	entry.MovementInstruction = MovementInstruction{Kind: "allocation", Source: accountingSource}
	part := &entry.Parts[0]
	part.Amount = chargeMoney(t, p.pack, minor)
	part.Credit = part.Debit
	part.Debit = postingTarget{AccountID: p.account.ID, CreditID: 7}
	return entry
}

func postBudgetMovement(t *testing.T, p postingFixture, entry postingEntry) postedJournal {
	t.Helper()
	j, err := p.post(t.Context(), entry)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func checkFebruary(t *testing.T, f requestFixture, journal, cash, variance, open string) {
	t.Helper()
	report := readExecution(t, f, february)
	if report.BudgetVersion != 1 || report.CompleteThroughJournal != journal || len(report.Lines) != 2 {
		t.Fatalf("cutoff: %+v", report)
	}
	a, b := report.Lines[0], report.Lines[1]
	if a.Amount != "100000.00" || a.AccruedRevenue != "90000.00" || a.CashCollected != cash || a.AccrualVariance != "10000.00" || a.CashVariance != variance {
		t.Fatalf("actuals: %+v", a)
	}
	if b.Office != "B" || b.AccruedRevenue != zeroBudget || b.CashCollected != zeroBudget || report.Reconciliation != (BudgetReconciliation{open, zeroBudget}) {
		t.Fatalf("office and reconciliation: %+v", report)
	}
}
