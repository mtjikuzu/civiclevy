package accounting

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const (
	positionPath = yearPath + "/financial-statements?kind=position"
	marchEnd     = "2026-03-31"
)

func TestPositionRequiresClosedCutoff(t *testing.T) {
	t.Parallel()
	p := newPostingFixture(t)
	h := NewPeriodHandler(p.store, p.pack, audit.NewWriter(p.clock))
	actor := accountOfficer()
	getLedgerResource(t, h, actor, positionPath, 404, nil)
	getLedgerResource(t, h, actor, positionPath+"&period=2026-13", 422, nil)
	if _, err := p.post(t.Context(), p.entry("open")); err != nil {
		t.Fatal(err)
	}
	getLedgerResource(t, h, actor, positionPath+"&period=2026-04", 404, nil)
	for _, path := range []string{positionPath, positionPath + "&period=" + february} {
		var problem api.Problem
		getLedgerResource(t, h, actor, path, 409, &problem)
		if len(problem.Errors) != 1 || problem.Errors[0].Reason != "periods_not_closed" {
			t.Fatal(problem)
		}
	}
}

// JL50. Use an actual bank approval for the cash leaf and close the year
// before the projection has counted its transfer to accumulated surplus.
func TestPositionBalancesAndSurvivesNextYearWriteOff(t *testing.T) {
	t.Parallel()
	f, p := officerPostingSetup(t, impairmentKind)
	p.clock = clock.NewFixedClock(time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC))
	f.service.clock = p.clock
	impairment := postingEntry{
		MovementInstruction: MovementInstruction{Kind: impairmentKind, Source: accountingSource},
		BusinessReference:   "allowance", EffectiveOn: marchEnd,
		Parts: []postingPart{{Amount: chargeMoney(t, p.pack, 234)}},
	}
	payment := p.payment()
	payment.EffectiveOn = impairment.EffectiveOn
	if _, err := p.post(t.Context(), p.entry("assessment"), payment, impairment); err != nil {
		t.Fatal(err)
	}
	extendTrialTotals(t, p)
	file := statementCSV(1, marchEnd, "0.00", p.amount.String(), statementLineCSV(matchEntryRef, marchEnd, p.amount.String(), ""))
	book := approvePositionCash(t, f, p, marchEnd, file)
	p.clock = clock.NewFixedClock(time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC))
	f.service.clock = p.clock
	closeStatementYear(t, f)

	h := NewPeriodHandler(p.store, p.pack, audit.NewWriter(p.clock))
	var original json.RawMessage
	getLedgerResource(t, h, f.maker, positionPath, 200, &original)
	checkYearPosition(t, p, original, book)
	extendTrialTotals(t, p)
	var after json.RawMessage
	getLedgerResource(t, h, f.maker, positionPath, 200, &after)
	if !bytes.Equal(original, after) {
		t.Fatalf("counting the closing journal changed the position: %s", after)
	}
	draft := saveWriteOff(t, f, `{"tier":"W1"}`)
	path := RequestsPath + draft.Reference
	f.call(t, f.maker, path+submitPath, revOne, 200, "")
	f.call(t, checker(closeMaker, supervisorRole), path+decisionPath, approveTwo, 200, "")
	extendTrialTotals(t, p)
	getLedgerResource(t, h, f.maker, positionPath, 200, &after)
	if !bytes.Equal(original, after) {
		t.Fatalf("next year's write-off changed the position: %s", after)
	}
	checkAprilPosition(t, f, p)
}

func closeStatementYear(t *testing.T, f requestFixture) {
	t.Helper()
	maker, chief := checker(closeMaker, supervisorRole), checker(lastSigner, chiefRole)
	var y yearRead
	if err := json.Unmarshal([]byte(f.call(t, maker, yearCloses, startYearClose, 200, "")), &y); err != nil {
		t.Fatal(err)
	}
	f.call(t, maker, yearCloses, acceptPreClose, 200, "")
	f.call(t, maker, yearCloses, acceptAdjustments, 200, "")
	f.call(t, chief, RequestsPath+y.Reference+decisionPath, approveTwo, 200, "")
}

func approvePositionCash(t *testing.T, f requestFixture, p postingFixture, day string, file []byte) string {
	t.Helper()
	treasury := checker(matchTreasuryID, treasuryRole)
	bank := bankFixture{handler: NewBankStatementHandler(p.store, p.pack, p.clock), store: p.store}
	bank.upload(t, treasury, "cash", file, 200, "", "")
	body := fmt.Sprintf(`{"bank_account":"cash","from_on":%q,"to_on":%q}`, day, day)
	b := decodeReconciliation(t, f.call(t, treasury, reconciliationPath, body, 200, ""))
	path := RequestsPath + b.RequestReference
	f.call(t, treasury, path+submitPath, revOne, 200, "")
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	for _, account := range p.pack.Accounting.BankAccounts {
		if account.Code != "cash" {
			addBankReconciliationRequest(t, f, account.Code, day, day, completedState)
		}
	}
	locked := decodeReconciliation(t, f.call(t, treasury, reconciliationPath+"/"+b.Reference, "", 200, ""))
	if locked.State != "approved_locked" || locked.BookBalance != p.amount.String() {
		t.Fatal(locked)
	}
	return locked.BookBalance
}

func checkYearPosition(t *testing.T, p postingFixture, raw json.RawMessage, book string) {
	t.Helper()
	var year positionStatement
	if err := json.Unmarshal(raw, &year); err != nil {
		t.Fatal(err)
	}
	if year.Kind != "position" || year.FiscalYear != 2026 || year.Period != lastMonth ||
		year.Currency != p.pack.Currency || year.CompleteThroughJournal == "" {
		t.Fatal(year)
	}
	checkPositionBalances(t, year, book)
	performance := readPerformance(t, p, "")
	if year.OpeningNetAssets.Amount != "0.00" || year.ChangeInNetAssets.Amount != performance.Surplus.Amount ||
		!slices.Equal(year.NetAssets.Accounts, []string{"3100"}) {
		t.Fatalf("net assets = %s, surplus = %+v", raw, performance.Surplus)
	}
}

func checkPositionBalances(t *testing.T, year positionStatement, book string) {
	t.Helper()
	if year.GrossReceivables.Amount != "12.34" || year.ImpairmentAllowance.Amount != "2.34" ||
		year.NetReceivables.Amount != "10.00" || !slices.Equal(year.NetReceivables.Accounts, []string{"1100", "1180"}) {
		t.Fatalf("receivables = %+v", year)
	}
	if year.Cash.Amount != book || !slices.Equal(year.Cash.Accounts, []string{"1030"}) ||
		year.Assets.Amount != "22.34" || year.Liabilities.Amount != "12.34" || year.NetAssets.Amount != "10.00" {
		t.Fatalf("balance = %+v, cash book = %s", year, book)
	}
}

func checkAprilPosition(t *testing.T, f requestFixture, p postingFixture) {
	t.Helper()
	f.service.clock = clock.NewFixedClock(time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC))
	const day = "2026-04-30"
	book := approvePositionCash(t, f, p, day, statementCSV(2, day, p.amount.String(), p.amount.String()))
	f.maker = checker(closeMaker, supervisorRole)
	path := submitClose(t, f, "/api/v1/accounting-periods/2026-04/closes", revOne)
	f.call(t, checker(lastSigner, chiefRole), path+decisionPath, approveTwo, 200, "")
	var month positionStatement
	h := NewPeriodHandler(p.store, p.pack, audit.NewWriter(f.service.clock))
	const april = "/api/v1/fiscal-years/2027/financial-statements?period=2026-04&kind="
	getLedgerResource(t, h, f.maker, april+"position", 200, &month)
	var flow cashFlowStatement
	getLedgerResource(t, h, f.maker, april+"cash_flow", 200, &flow)
	if flow.OpeningCash.Amount != book || flow.NetFlows.Amount != "0.00" || flow.ClosingCash.Amount != book ||
		flow.Receipts == nil || len(flow.Receipts) != 0 {
		t.Fatalf("April cash flow = %+v", flow)
	}
	if month.GrossReceivables.Amount != "0.00" || month.Cash.Amount != book ||
		month.OpeningNetAssets.Amount != "10.00" || month.ChangeInNetAssets.Amount != "-12.34" || month.NetAssets.Amount != "-2.34" {
		t.Fatalf("April position = %+v", month)
	}
}
