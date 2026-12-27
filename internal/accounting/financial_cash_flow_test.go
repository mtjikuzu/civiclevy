package accounting

import (
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const cashFlowPath = yearPath + "/financial-statements?kind=cash_flow"

func TestCashFlowRequiresClosedCutoff(t *testing.T) {
	t.Parallel()
	p := newPostingFixture(t)
	h := NewPeriodHandler(p.store, p.pack, audit.NewWriter(p.clock))
	actor := accountOfficer()
	getLedgerResource(t, h, actor, cashFlowPath, 404, nil)
	if _, err := p.post(t.Context(), p.payment()); err != nil {
		t.Fatal(err)
	}
	getLedgerResource(t, h, actor, cashFlowPath, 409, nil)
	getLedgerResource(t, h, actor, cashFlowPath+"&period="+february, 409, nil)
}

// JL50. February's receipt belongs to the year but is opening cash for
// March. The payable and its disbursement share a kind. Only one moves cash.
func TestCashFlowReconcilesToPositionAndSeparatesPaidRefunds(t *testing.T) {
	t.Parallel()
	f, p := officerPostingSetup(t, refundKind, TouristRefundKind)
	if _, err := p.post(t.Context(), p.payment()); err != nil {
		t.Fatal(err)
	}
	extendTrialTotals(t, p)
	p.clock = clock.NewFixedClock(time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC))
	f.service.clock = p.clock
	for _, bank := range p.pack.Accounting.BankAccounts {
		addBankReconciliationRequest(t, f, bank.Code, "2026-02-28", marchEnd, completedState)
	}
	monthly := f
	monthly.maker = checker(closeMaker, supervisorRole)
	path := submitClose(t, monthly, febClose, revOne)
	f.call(t, checker(lastSigner, chiefRole), path+decisionPath, approveTwo, 200, "")
	postMarchCash(t, f, p)
	extendTrialTotals(t, p)
	f.service.clock = clock.NewFixedClock(time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC))
	closeStatementYear(t, f)

	h := NewPeriodHandler(p.store, p.pack, audit.NewWriter(f.service.clock))
	var year, month cashFlowStatement
	var position positionStatement
	getLedgerResource(t, h, f.maker, cashFlowPath, 200, &year)
	getLedgerResource(t, h, f.maker, positionPath, 200, &position)
	checkAnnualCash(t, p, year, position)
	checkCashCategories(t, p, year)
	getLedgerResource(t, h, f.maker, cashFlowPath+"&period="+lastMonth, 200, &month)
	if month.OpeningCash.Amount != p.amount.String() || month.NetFlows.Amount != "7.00" ||
		month.ClosingCash.Amount != year.ClosingCash.Amount || len(month.Receipts) != 1 {
		t.Fatalf("March = %+v", month)
	}
}

func postMarchCash(t *testing.T, f requestFixture, p postingFixture) {
	t.Helper()
	var id int64
	err := p.store.QueryRow(t.Context(), `INSERT INTO taxpayer_account
		(registration_reference,taxpayer_reference,tax_type,currency)
		VALUES ('reg-2','tp-1','paye',$1) RETURNING id`, p.pack.Currency).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.store.Exec(t.Context(), acctest.InsertCredit, 8, id); err != nil {
		t.Fatal(err)
	}
	movement := func(kind, ref string, part postingPart) postingEntry {
		return postingEntry{MovementInstruction: MovementInstruction{Kind: kind, Source: testPayments},
			BusinessReference: ref, EffectiveOn: marchEnd, Parts: []postingPart{part}}
	}
	amount := chargeMoney(t, p.pack, 400)
	_, err = p.post(t.Context(),
		movement(paymentKind, "second", postingPart{Amount: chargeMoney(t, p.pack, 800), TaxType: "paye",
			BankAccount: "collections", Credit: postingTarget{AccountID: id, CreditID: 8}}),
		movement(refundKind, "payable", postingPart{Amount: amount, TaxType: "vat", Debit: postingTarget{AccountID: p.account.ID, CreditID: 7}}),
		movement(refundKind, "paid", postingPart{Amount: amount, BankAccount: refundBank}),
		movement(TouristRefundKind, "tourist", postingPart{Amount: chargeMoney(t, p.pack, 200), BankAccount: refundBank}))
	if err != nil {
		t.Fatal(err)
	}
	path := RequestsPath + voucherDraft(t, f, receiptDraft).Reference
	f.call(t, f.maker, path+submitPath, revOne, 200, "")
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
}

func checkAnnualCash(t *testing.T, p postingFixture, year cashFlowStatement, position positionStatement) {
	t.Helper()
	if year.Kind != "cash_flow" || year.FiscalYear != 2026 || year.Period != lastMonth || year.Currency != p.pack.Currency ||
		year.CompleteThroughJournal != position.CompleteThroughJournal || year.CompleteThroughJournal == "" {
		t.Fatalf("cash flow cutoff = %+v", year)
	}
	if year.OpeningCash.Amount != "0.00" || year.NetFlows.Amount != "19.34" || year.ClosingCash.Amount != position.Cash.Amount ||
		year.ClosingCash.Amount != "19.34" || !slices.Equal(year.ClosingCash.Accounts, position.Cash.Accounts) {
		t.Fatalf("cash flow = %+v, position cash = %+v", year, position.Cash)
	}
}

func checkCashCategories(t *testing.T, p postingFixture, year cashFlowStatement) {
	t.Helper()
	if len(year.Receipts) != 2 || year.Receipts[0].TaxType != "paye" || year.Receipts[0].Amount != "8.00" ||
		year.Receipts[1].TaxType != "vat" || year.Receipts[1].Amount != p.amount.String() {
		t.Fatalf("tax receipts = %+v", year.Receipts)
	}
	if year.RefundsPaid.Amount != "-4.00" || year.TouristRefunds.Amount != "-2.00" || year.OtherCashVouchers.Amount != "5.00" {
		t.Fatalf("cash categories = %+v", year)
	}
}
