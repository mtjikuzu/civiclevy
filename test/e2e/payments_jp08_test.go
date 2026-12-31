package e2e

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp8Label          = "paymentsjp08"
	jp8Day            = "2026-12-15"
	jp8DueDay         = "2026-12-10"
	jp8Period         = "2026-12"
	jp8AdvanceStart   = "2027-01-01"
	jp8AdvanceEnd     = "2027-02-01"
	jp8AdvanceEndAlt  = "2027-03-01"
	jp8RevenueCode    = "fees"
	jp8Channel        = "bank_transfer"
	jp8PayerText      = "JP8 payer"
	jp8AdvanceKey     = "jp8-advance-order"
	jp8CreditText     = "JP8 receipt"
	jp8CancelReason   = "no longer needed"
	jp8OrdersPath     = "/api/v1/payment-orders"
	jp8AccountsPath   = "/api/v1/taxpayer-accounts/"
	jp8ReceiptsPath   = "/api/v1/receipts/"
	jp8LedgerPath     = "/api/v1/ledger-accounts/"
	jp8JournalsPath   = "/api/v1/journals/"
	jp8CancelSuffix   = "/cancellation"
	jp8PaySuffix      = "/payment"
	jp8OrdersSuffix   = "/payment-orders"
	jp8CreditsSuffix  = "/credits"
	jp8ReceiptsSuffix = "/receipts"
	jp8ZeroAmount     = "0.00"
	jp8OpenComponent  = "TAXLB"
)

type jp8Fixture struct {
	a                *app
	owner            string
	party            *a1sParty
	vatAccount       string
	incomeAccount    string
	bankAccount      string
	statementSeq     int
	statementClosing int64
}

type jp8Inquiry struct {
	Journals []struct {
		Reference string `json:"journal_reference"`
	} `json:"journals"`
}

type jp8JournalLine struct {
	LedgerAccount string `json:"ledger_account"`
	Side          string `json:"side"`
	Amount        string `json:"amount"`
	Account       string `json:"account_reference"`
	BankAccount   string `json:"bank_account"`
}

type jp8JournalEntry struct {
	Kind              string           `json:"kind"`
	BusinessReference string           `json:"business_reference"`
	Lines             []jp8JournalLine `json:"lines"`
}

type jp8Journal struct {
	Reference string            `json:"journal_reference"`
	Entries   []jp8JournalEntry `json:"entries"`
}

func TestJP08PartPaymentOverpaymentAdvanceAndNonTaxOrder(t *testing.T) {
	t.Parallel()
	c := jp8Start(t)
	orderRef := jp8SeedLiability(t, c)
	jp8PartPayment(t, c, orderRef)
	jp8Overpayment(t, c, orderRef)
	jp8AdvanceOrder(t, c)
	accountOrderRef := jp8AccountCredit(t, c)
	nonTaxRef := jp8NonTaxOrder(t, c)
	jp8Refusals(t, c, orderRef, accountOrderRef)
	jp8LedgerCheck(t, c, nonTaxRef)
}

func jp8CollectionAccount(a *app) string {
	for _, account := range a.pack.Accounting.BankAccounts {
		if account.Purpose == "collection" {
			return account.Code
		}
	}
	return bankFileAccount
}

func jp8Start(t *testing.T) *jp8Fixture {
	t.Helper()
	a := startPaymentsApp(t, jp8Label, acceptCamtCollections)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{
		Kind: "organisation", Applicant: cast.Taxpayer.Token, Checker: testTokenCheckerA,
	})
	party := a1sNewParty(t, a, fx, cast.Taxpayer.Token)
	income := a1sActivateType(party, a1sIncomeTax, "income_annual")
	c := &jp8Fixture{a: a, owner: cast.Taxpayer.Token, party: party, bankAccount: jp8CollectionAccount(a)}
	c.drain(t)
	c.vatAccount = party.vat.accountRef()
	c.incomeAccount = income.accountRef()
	return c
}

func (c *jp8Fixture) drain(t *testing.T) {
	t.Helper()
	for range 40 {
		result, err := c.a.services.DispatchPass(t.Context())
		if err != nil {
			t.Fatalf("delivery pass: %v", err)
		}
		if result.Failed != 0 || result.DeadLettered != 0 {
			t.Fatalf("delivery result = %+v", result)
		}
		if result.Acknowledged == 0 {
			return
		}
	}
	t.Fatal("delivery did not become quiet")
}

func (c *jp8Fixture) post(t *testing.T, token, path, body, key string) httpResult {
	t.Helper()
	resp, err := c.a.do(t.Context(), http.MethodPost, path, token, body, key)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

func (c *jp8Fixture) get(t *testing.T, step, path, token string) httpResult {
	t.Helper()
	return journeyCall(t, c.a, step, http.MethodGet, path, token, "")
}

func (c *jp8Fixture) order(t *testing.T, reference string) paymentsmodule.PaymentOrder {
	t.Helper()
	resp := c.get(t, "read payment order", jp8OrdersPath+"/"+reference, cast.PaymentsOfficer.Token)
	return journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "read payment order", resp, http.StatusOK)
}

func (c *jp8Fixture) orders(t *testing.T, account string) []paymentsmodule.PaymentOrder {
	t.Helper()
	resp := c.get(t, "list payment orders", jp8AccountsPath+account+jp8OrdersSuffix,
		cast.PaymentsOfficer.Token)
	return journeyDecodeResponse[[]paymentsmodule.PaymentOrder](t, "list payment orders",
		resp, http.StatusOK)
}

func (c *jp8Fixture) credits(t *testing.T, account string) []accounting.CreditSummary {
	t.Helper()
	resp := c.get(t, "account credits", jp8AccountsPath+account+jp8CreditsSuffix,
		cast.LedgerMaker.Token)
	return journeyDecodeResponse[[]accounting.CreditSummary](t, "account credits",
		resp, http.StatusOK)
}

func (c *jp8Fixture) receipts(t *testing.T, account string) []accounting.ReceiptSummary {
	t.Helper()
	resp := c.get(t, "account receipts", jp8AccountsPath+account+jp8ReceiptsSuffix,
		cast.LedgerMaker.Token)
	return journeyDecodeResponse[[]accounting.ReceiptSummary](t, "account receipts",
		resp, http.StatusOK)
}

func (c *jp8Fixture) receipt(t *testing.T, reference string) accounting.ReceiptDetail {
	t.Helper()
	resp := c.get(t, "receipt detail", jp8ReceiptsPath+reference, cast.LedgerMaker.Token)
	return journeyDecodeResponse[accounting.ReceiptDetail](t, "receipt detail",
		resp, http.StatusOK)
}

func (c *jp8Fixture) journal(t *testing.T, reference string) jp8Journal {
	t.Helper()
	resp := c.get(t, "journal detail", jp8JournalsPath+reference, cast.LedgerMaker.Token)
	return journeyDecodeResponse[jp8Journal](t, "journal detail", resp, http.StatusOK)
}

func (c *jp8Fixture) credit(t *testing.T, amountMinor int64, orderRef string) {
	t.Helper()
	c.statementSeq++
	line := paymentFileLine{
		Reference: fmt.Sprintf("JP8-S%d", c.statementSeq), ValueOn: jp8Day,
		AmountMinor: amountMinor, Text: jp8CreditText, CreditorReference: orderRef,
	}
	file := camt053Statement(c.a.pack, camt053Spec{
		SequenceNo: c.statementSeq, StatementOn: jp8Day,
		OpeningMinor: c.statementClosing, Lines: []paymentFileLine{line},
	})
	loadBankFile(t, c.a, cast.TreasuryOfficer.Token, c.bankAccount, file)
	c.statementClosing += amountMinor
	c.drain(t)
}

func jp8SeedLiability(t *testing.T, c *jp8Fixture) string {
	t.Helper()
	a1sApplyHandoff(t, c.a, c.party.vat.firstPosting("jp8-order", 120000, jp8DueDay))
	c.drain(t)
	var orders []paymentsmodule.PaymentOrder
	for _, order := range c.orders(t, c.vatAccount) {
		if order.Kind == paymentsmodule.PaymentOrderKindLiability {
			orders = append(orders, order)
		}
	}
	if len(orders) != 1 {
		t.Fatalf("liability orders = %+v, want one", orders)
	}
	order := orders[0]
	if order.State != paymentsmodule.PaymentOrderStateIssued || order.Amount != "1200.00" ||
		order.OpenByComponent[jp8OpenComponent] != "1200.00" ||
		order.AccountReference != c.vatAccount {
		t.Fatalf("standing order = %+v", order)
	}
	return order.Reference
}

func jp8PartPayment(t *testing.T, c *jp8Fixture, orderRef string) {
	t.Helper()
	c.credit(t, 40000, orderRef)
	order := c.order(t, orderRef)
	if order.State != paymentsmodule.PaymentOrderStatePartPaid || order.Amount != "800.00" ||
		order.OpenByComponent[jp8OpenComponent] != "800.00" {
		t.Fatalf("part-paid order = %+v, want part_paid with 800.00 open", order)
	}
}

func jp8Overpayment(t *testing.T, c *jp8Fixture, orderRef string) {
	t.Helper()
	c.credit(t, 100000, orderRef)
	order := c.order(t, orderRef)
	if order.State != paymentsmodule.PaymentOrderStatePaid || order.Amount != jp8ZeroAmount ||
		order.OpenByComponent[jp8OpenComponent] != jp8ZeroAmount {
		t.Fatalf("paid order = %+v, want paid with nothing open", order)
	}
	credit, ok := jp8FindCredit(c.credits(t, c.vatAccount), func(credit accounting.CreditSummary) bool {
		return credit.Origin == "payment" && credit.Granted == "200.00"
	})
	if !ok || credit.Spent != jp8ZeroAmount || credit.Unspent != "200.00" {
		t.Fatalf("vat overpayment credit = %+v (found %t), want 200.00 unspent", credit, ok)
	}
}

func jp8FindCredit(credits []accounting.CreditSummary,
	match func(accounting.CreditSummary) bool,
) (accounting.CreditSummary, bool) {
	for _, credit := range credits {
		if match(credit) {
			return credit, true
		}
	}
	return accounting.CreditSummary{}, false
}

func jp8AdvanceOrder(t *testing.T, c *jp8Fixture) {
	t.Helper()
	body := paymentsmodule.CreatePaymentOrderRequest{
		Kind: paymentsmodule.PaymentOrderKindAdvance, AccountReference: c.vatAccount,
		PeriodStart: jp8AdvanceStart, PeriodEnd: jp8AdvanceEnd,
	}
	raw := journeyBody(t, "create advance order", body)
	path := jp8OrdersPath
	created := c.post(t, c.owner, path, raw, jp8AdvanceKey)
	order := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "create advance order",
		created, http.StatusCreated)
	if order.Kind != paymentsmodule.PaymentOrderKindAdvance ||
		order.State != paymentsmodule.PaymentOrderStateIssued ||
		order.AccountReference != c.vatAccount || order.RegistrationReference != c.party.vat.reference ||
		order.TaxType != a1sVAT || order.PeriodStart != jp8AdvanceStart ||
		order.PeriodEnd != jp8AdvanceEnd || order.ValidUntil != "" {
		t.Fatalf("advance order = %+v", order)
	}
	replayed := c.post(t, c.owner, path, raw, jp8AdvanceKey)
	again := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "replay advance order",
		replayed, http.StatusCreated)
	if again.Reference != order.Reference {
		t.Fatalf("replayed advance order = %s, want %s", again.Reference, order.Reference)
	}
	changed := body
	changed.PeriodEnd = jp8AdvanceEndAlt
	conflict := c.post(t, c.owner, path, journeyBody(t, "changed advance order", changed), jp8AdvanceKey)
	journeyConflict(t, "changed advance order", conflict, "/idempotency_key", "idempotency_key_conflict")
	jp8AssertOneAdvance(t, c, order.Reference)
	c.credit(t, 50000, order.Reference)
	jp8AssertAdvanceCredit(t, c)
}

func jp8AssertOneAdvance(t *testing.T, c *jp8Fixture, reference string) {
	t.Helper()
	var advances []paymentsmodule.PaymentOrder
	for _, order := range c.orders(t, c.vatAccount) {
		if order.Kind == paymentsmodule.PaymentOrderKindAdvance {
			advances = append(advances, order)
		}
	}
	if len(advances) != 1 || advances[0].Reference != reference {
		t.Fatalf("advance orders = %+v, want one %s", advances, reference)
	}
}

func jp8AssertAdvanceCredit(t *testing.T, c *jp8Fixture) {
	t.Helper()
	credit, ok := jp8FindCredit(c.credits(t, c.vatAccount), func(credit accounting.CreditSummary) bool {
		return credit.Origin == "advance"
	})
	if !ok || credit.Granted != "500.00" || credit.Spent != jp8ZeroAmount ||
		credit.Unspent != "500.00" || credit.PeriodStart != jp8AdvanceStart ||
		credit.PeriodEnd != jp8AdvanceEnd {
		t.Fatalf("advance credit = %+v (found %t), want 500.00 earmarked for %s to %s",
			credit, ok, jp8AdvanceStart, jp8AdvanceEnd)
	}
}

func jp8AccountCredit(t *testing.T, c *jp8Fixture) string {
	t.Helper()
	body := paymentsmodule.CreatePaymentOrderRequest{
		Kind: paymentsmodule.PaymentOrderKindAccount, AccountReference: c.incomeAccount,
	}
	resp := c.post(t, c.owner, jp8OrdersPath, journeyBody(t, "create account order", body), "")
	order := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "create account order",
		resp, http.StatusCreated)
	if order.Kind != paymentsmodule.PaymentOrderKindAccount ||
		order.State != paymentsmodule.PaymentOrderStateIssued ||
		order.AccountReference != c.incomeAccount {
		t.Fatalf("account order = %+v", order)
	}
	c.credit(t, 15000, order.Reference)
	jp8AssertAccountCredit(t, c)
	return order.Reference
}

func jp8AssertAccountCredit(t *testing.T, c *jp8Fixture) {
	t.Helper()
	credits := c.credits(t, c.incomeAccount)
	matching, ok := jp8FindCredit(credits, func(credit accounting.CreditSummary) bool {
		return credit.Origin == "payment" && credit.Granted == "150.00"
	})
	if !ok || matching.Spent != jp8ZeroAmount || matching.Unspent != "150.00" {
		t.Fatalf("income tax credits = %+v (found %t), want 150.00 unspent", credits, ok)
	}
	var receipt accounting.ReceiptSummary
	for _, item := range c.receipts(t, c.incomeAccount) {
		if item.Amount == "150.00" {
			receipt = item
			break
		}
	}
	if receipt.ReceiptReference == "" {
		t.Fatal("income tax account has no 150.00 receipt")
	}
	detail := c.receipt(t, receipt.ReceiptReference)
	if detail.AccountReference != c.incomeAccount || detail.Amount != "150.00" ||
		len(detail.Allocations) != 0 || detail.Allocated != jp8ZeroAmount ||
		detail.Unspent != "150.00" {
		t.Fatalf("account receipt detail = %+v, want ordinary policy leaving 150.00 unspent", detail)
	}
}

func jp8NonTaxOrder(t *testing.T, c *jp8Fixture) string {
	t.Helper()
	beforeVAT := c.credits(t, c.vatAccount)
	beforeIncome := c.credits(t, c.incomeAccount)
	create := paymentsmodule.CreatePaymentOrderRequest{
		Kind: paymentsmodule.PaymentOrderKindNonTax, RevenueCode: jp8RevenueCode,
		PayerText: jp8PayerText, Amount: "50.00",
	}
	resp := c.post(t, cast.PaymentsOfficer.Token, jp8OrdersPath,
		journeyBody(t, "create non-tax order", create), "")
	order := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "create non-tax order",
		resp, http.StatusCreated)
	if order.Kind != paymentsmodule.PaymentOrderKindNonTax ||
		order.State != paymentsmodule.PaymentOrderStateIssued || order.Amount != "50.00" ||
		order.RevenueCode != jp8RevenueCode || order.AccountReference != "" ||
		order.RegistrationReference != "" || order.TaxType != "" || order.LiabilityReference != "" {
		t.Fatalf("non-tax order = %+v", order)
	}
	pay := paymentsmodule.PayPaymentOrderRequest{
		Channel: jp8Channel, BankAccount: c.bankAccount, ValueDate: jp8Day,
	}
	paidResp := c.post(t, cast.PaymentsOfficer.Token, jp8OrdersPath+"/"+order.Reference+jp8PaySuffix,
		journeyBody(t, "pay non-tax order", pay), "")
	paid := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "pay non-tax order",
		paidResp, http.StatusOK)
	if paid.State != paymentsmodule.PaymentOrderStatePaid || paid.RevenueCode != jp8RevenueCode ||
		paid.AccountReference != "" || paid.RegistrationReference != "" || paid.TaxType != "" {
		t.Fatalf("paid non-tax order = %+v", paid)
	}
	c.drain(t)
	if !reflect.DeepEqual(beforeVAT, c.credits(t, c.vatAccount)) ||
		!reflect.DeepEqual(beforeIncome, c.credits(t, c.incomeAccount)) {
		t.Fatal("non-tax payment changed a taxpayer credit")
	}
	return order.Reference
}

func jp8Refusals(t *testing.T, c *jp8Fixture, paidOrder, accountOrder string) {
	t.Helper()
	unknownCode := paymentsmodule.CreatePaymentOrderRequest{
		Kind: paymentsmodule.PaymentOrderKindNonTax, RevenueCode: "missing_code",
		PayerText: jp8PayerText, Amount: "50.00",
	}
	resp := c.post(t, cast.PaymentsOfficer.Token, jp8OrdersPath,
		journeyBody(t, "unknown revenue code", unknownCode), "")
	journeyAssertIssue(t, "unknown revenue code", resp, "/revenue_code", "revenue_code_unknown", "")

	unknownKind := paymentsmodule.CreatePaymentOrderRequest{Kind: "missing_kind"}
	resp = c.post(t, cast.PaymentsOfficer.Token, jp8OrdersPath,
		journeyBody(t, "unknown order kind", unknownKind), "")
	journeyAssertIssue(t, "unknown order kind", resp, "/kind", "order_kind_unknown", "")

	cancel := paymentsmodule.CancelPaymentOrderRequest{Reason: jp8CancelReason}
	resp = c.post(t, c.owner, jp8OrdersPath+"/"+paidOrder+jp8CancelSuffix,
		journeyBody(t, "cancel paid order", cancel), "")
	journeyConflict(t, "cancel paid order", resp, "/state", "order_closed")

	resp = c.post(t, c.owner, jp8OrdersPath+"/"+accountOrder+jp8CancelSuffix,
		journeyBody(t, "cancel without reason", paymentsmodule.CancelPaymentOrderRequest{}), "")
	journeyAssertIssue(t, "cancel without reason", resp, "/reason", "reason_required", "")
}

func jp8LedgerCheck(t *testing.T, c *jp8Fixture, nonTaxRef string) {
	t.Helper()
	credit, ok := jp8FindCredit(c.credits(t, c.vatAccount), func(credit accounting.CreditSummary) bool {
		return credit.Origin == "payment" && credit.Granted == "200.00"
	})
	if !ok || credit.Unspent != "200.00" {
		t.Fatalf("vat account credit = %+v (found %t), want 200.00 from the overpayment", credit, ok)
	}
	revenueAccount, ok := c.a.pack.RevenueAccount(jp8RevenueCode)
	if !ok {
		t.Fatalf("pack maps no revenue account for %s", jp8RevenueCode)
	}
	journal := jp8FindJournal(t, c, revenueAccount, nonTaxRef)
	if len(journal.Entries) != 1 {
		t.Fatalf("non-tax journal entries = %+v, want one", journal.Entries)
	}
	entry := journal.Entries[0]
	if entry.Kind != accounting.NonTaxReceiptKind || entry.BusinessReference != nonTaxRef ||
		len(entry.Lines) != 2 {
		t.Fatalf("non-tax entry = %+v", entry)
	}
	bankChart := jp8BankChartAccount(t, c)
	jp8AssertNonTaxLine(t, "debit", entry.Lines[0], bankChart, c.bankAccount, "50.00")
	jp8AssertNonTaxLine(t, "credit", entry.Lines[1], revenueAccount, c.bankAccount, "50.00")
}

func jp8BankChartAccount(t *testing.T, c *jp8Fixture) string {
	t.Helper()
	for _, account := range c.a.pack.Accounting.BankAccounts {
		if account.Code == c.bankAccount {
			return account.ChartAccount
		}
	}
	t.Fatalf("pack has no bank account %s", c.bankAccount)
	return ""
}

func jp8FindJournal(t *testing.T, c *jp8Fixture, revenueAccount, reference string) jp8Journal {
	t.Helper()
	worker, err := accounting.NewJobWorker(t.Context(), c.a.accountingStore, c.a.clock)
	if err != nil {
		t.Fatalf("accounting job worker: %v", err)
	}
	if err := worker.ExtendPeriodTotals(t.Context(), c.a.pack); err != nil {
		t.Fatalf("period totals: %v", err)
	}
	path := jp8LedgerPath + revenueAccount + "/ledger?period=" + jp8Period + "&journals=true"
	resp := c.get(t, "revenue ledger", path, cast.LedgerMaker.Token)
	inquiry := journeyDecodeResponse[jp8Inquiry](t, "revenue ledger", resp, http.StatusOK)
	for _, item := range inquiry.Journals {
		journal := c.journal(t, item.Reference)
		for _, entry := range journal.Entries {
			if entry.BusinessReference == reference {
				return journal
			}
		}
	}
	t.Fatalf("no journal in %+v holds entry %s", inquiry.Journals, reference)
	return jp8Journal{}
}

func jp8AssertNonTaxLine(t *testing.T, side string, line jp8JournalLine,
	ledgerAccount, bankAccount, amount string,
) {
	t.Helper()
	if line.Side != side || line.LedgerAccount != ledgerAccount || line.Amount != amount ||
		line.Account != "" || line.BankAccount != bankAccount {
		t.Fatalf("non-tax %s line = %+v, want account %s bank %q amount %s and no taxpayer",
			side, line, ledgerAccount, bankAccount, amount)
	}
}
