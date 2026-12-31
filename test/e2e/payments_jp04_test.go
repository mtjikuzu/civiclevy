package e2e

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp04Amount          = "1200.00"
	jp04Zero            = "0.00"
	jp04RegisterDay     = "2026-12-15"
	jp04FiledDay        = "2027-01-05"
	jp04ValueDay        = "2027-01-05"
	jp04EntryReference  = "JP04-CREDIT-1"
	jp04StatementText   = "Remittance for order"
	jp04SuspenseAccount = "2200"
	jp04VATLedgerCode   = "2100"
	jp04Component       = "TAXLB"
	jp04SuspensePath    = "/api/v1/suspense-items"
	jp04UnmatchedPath   = "/api/v1/unmatched-bank-lines"
	jp04RequestsPath    = "/api/v1/accounting-requests/"
	jp04PaymentsPath    = "/api/v1/payments/"
	jp04ReceiptsPath    = "/api/v1/receipts/"
	jp04PaymentReceipts = "/api/v1/payment-receipts/"
	jp04OrdersPath      = "/api/v1/payment-orders/"
	jp04TrialBalance    = "/trial-balance?final=true"
	jp04StatementHeader = "sequence_no,statement_on,opening_balance,closing_balance\n"
	jp04LineHeader      = "entry_reference,value_on,amount,reference_text,reference\n"
	jp04SuspenseEvent   = "io.civiclevy.accounting.suspense_cleared"
)

type jp04SuspenseItem struct {
	SuspenseReference string `json:"suspense_reference"`
	ReceiptReference  string `json:"receipt_reference"`
	PaymentReference  string `json:"payment_reference"`
	Amount            string `json:"amount"`
	Currency          string `json:"currency"`
	ValueOn           string `json:"value_on"`
	State             string `json:"state"`
	Revision          int    `json:"revision"`
}

type jp04Journal struct {
	Reference     string             `json:"journal_reference"`
	PostingPeriod string             `json:"posting_period"`
	Entries       []jp04JournalEntry `json:"entries"`
}

type jp04JournalEntry struct {
	Kind  string            `json:"kind"`
	Lines []jp04JournalLine `json:"lines"`
}

type jp04JournalLine struct {
	LedgerAccount    string `json:"ledger_account"`
	Side             string `json:"side"`
	Amount           string `json:"amount"`
	AccountReference string `json:"account_reference"`
}

type jp04Fixture struct {
	t               *testing.T
	a               *app
	taxpayerRef     string
	vatRegistration string
	vatAccount      string
	order           paymentsmodule.PaymentOrder
	damagedRef      string
	suspenseRef     string
	ledgerReceipt   string
	partRef         string
	paymentRef      string
	requestPath     string
	period          string
}

func TestJP04UnmatchedBankCreditWaitsInSuspenseAndIsAllocated(t *testing.T) {
	t.Parallel()
	f := jp04Setup(t)
	jp04LoadDamagedStatement(f)
	jp04AssertHeldInSuspense(f)
	jp04AssertUnmatchedQueue(f)
	jp04ClearThroughLedgerRoles(f)
	jp04AssertAllocated(f)
	jp04AssertLedgerZero(f)
	jp04ReplaySuspenseCleared(f)
}

func jp04Setup(t *testing.T) *jp04Fixture {
	t.Helper()
	a := startPaymentsApp(t, "paymentsjp04", nil)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{Kind: "organisation"})
	types := j10eActivateTypes(t, a, fx, jp04RegisterDay)
	drainPaymentsDelivery(t, a)
	status := journeyDecodeResponse[statusView](t, "taxpayer status",
		journeyCall(t, a, "taxpayer status", http.MethodGet,
			"/api/v1/taxpayers/"+fx.TIN+"/status", testTokenApplicant1, ""), http.StatusOK)
	if status.Taxpayer == "" || status.TIN != fx.TIN || status.Status != "active" {
		t.Fatalf("taxpayer status = %+v", status)
	}
	f := &jp04Fixture{
		t: t, a: a, taxpayerRef: status.Taxpayer,
		vatRegistration: types["vat"].Reference,
		vatAccount:      jp04Account(t, a, types["vat"].Reference, testTokenApplicant1),
	}
	jp04Account(t, a, types["income_tax"].Reference, testTokenApplicant1)
	f.order = jp04FileReturnForOrder(f, f.vatRegistration)
	return f
}

func jp04Account(t *testing.T, a *app, registration, token string) string {
	t.Helper()
	resp := journeyCall(t, a, "taxpayer accounts", http.MethodGet,
		"/api/v1/registrations/"+registration+"/taxpayer-accounts", token, "")
	accounts := journeyDecodeResponse[[]struct {
		Reference string `json:"account_reference"`
	}](t, "taxpayer accounts", resp, http.StatusOK)
	if len(accounts) != 1 || accounts[0].Reference == "" {
		t.Fatalf("%s accounts = %+v, want one account", registration, accounts)
	}
	return accounts[0].Reference
}

func jp04FileReturnForOrder(f *jp04Fixture, registration string) paymentsmodule.PaymentOrder {
	t := f.t
	clk := newFilingClock(t, f.a)
	clk.atLocal(jp04FiledDay, "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, f.a, testTokenApplicant1, registration)
	opened := filingOpenReturn(t, f.a, testTokenApplicant1, obligation.Reference)
	draft := journeyStepRequest(t, f.a, "save VAT return draft", http.MethodPut,
		"/api/v1/returns/"+opened.Reference+"/draft", testTokenApplicant1, map[string]any{
			"revision": 1,
			"fields": map[string]any{
				"box_01_std_sales":   "12000.00",
				"box_02_output_vat":  jp04Amount,
				"box_03_input_vat":   jp04Zero,
				"box_04_import_vat":  jp04Zero,
				"box_05_net_tax_due": jp04Amount,
			},
		})
	journeyStatus(t, "save VAT return draft", draft, http.StatusOK)
	submitted := f.a.filingSubmitCall(t, "submit VAT return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", testTokenApplicant1,
		`{"acknowledged_warnings":[]}`, "jp04-vat-return")
	journeyStatus(t, "submit VAT return", submitted, http.StatusCreated)
	drainPaymentsDelivery(t, f.a)
	orders := journeyDecodeResponse[[]paymentsmodule.PaymentOrder](t, "payment orders",
		journeyCall(t, f.a, "payment orders", http.MethodGet,
			"/api/v1/taxpayer-accounts/"+f.vatAccount+"/payment-orders", testTokenApplicant1, ""),
		http.StatusOK)
	if len(orders) != 1 {
		t.Fatalf("payment orders = %+v, want one order", orders)
	}
	order := orders[0]
	if order.Reference == "" || order.Kind != paymentsmodule.PaymentOrderKindLiability ||
		order.State != paymentsmodule.PaymentOrderStateIssued || order.Amount != jp04Amount ||
		order.AccountReference != f.vatAccount || order.RegistrationReference != registration ||
		order.TaxType != "vat" || order.LiabilityReference == "" {
		t.Fatalf("order = %+v, want an issued VAT order for %s", order, jp04Amount)
	}
	return order
}

func jp04LoadDamagedStatement(f *jp04Fixture) {
	t := f.t
	f.damagedRef = jp04DamageReference(f.order.Reference)
	statement := loadBankFile(t, f.a, cast.TreasuryOfficer.Token, bankFileAccount, jp04StatementCSV(f))
	if len(statement.Lines) != 1 || statement.Lines[0].Amount != jp04Amount ||
		statement.Lines[0].CreditorReference != f.damagedRef ||
		statement.Lines[0].ValueOn != jp04ValueDay {
		t.Fatalf("loaded statement = %+v", statement)
	}
	drainPaymentsDelivery(t, f.a)
}

func jp04DamageReference(reference string) string {
	damaged := []byte(reference)
	last := len(damaged) - 1
	if damaged[last] == '0' {
		damaged[last] = '1'
	} else {
		damaged[last] = '0'
	}
	return string(damaged)
}

func jp04StatementCSV(f *jp04Fixture) []byte {
	return []byte(jp04StatementHeader +
		"1," + jp04FiledDay + "," + jp04Zero + "," + jp04Amount + "\n" +
		jp04LineHeader +
		jp04EntryReference + "," + jp04ValueDay + "," + jp04Amount + "," +
		jp04StatementText + "," + f.damagedRef + "\n")
}

func jp04AssertHeldInSuspense(f *jp04Fixture) {
	t := f.t
	items := journeyDecodeResponse[[]jp04SuspenseItem](t, "ledger suspense queue",
		journeyCall(t, f.a, "ledger suspense queue", http.MethodGet,
			jp04SuspensePath, cast.LedgerMaker.Token, ""), http.StatusOK)
	if len(items) != 1 {
		t.Fatalf("suspense items = %+v, want one item", items)
	}
	item := items[0]
	if item.Amount != jp04Amount || item.Currency != f.a.pack.Currency ||
		item.ValueOn != jp04ValueDay || item.State != "unallocated" ||
		item.SuspenseReference == "" || item.ReceiptReference == "" ||
		item.PaymentReference == "" || !strings.HasSuffix(item.PaymentReference, "-1") {
		t.Fatalf("suspense item = %+v", item)
	}
	f.suspenseRef, f.ledgerReceipt, f.partRef = item.SuspenseReference, item.ReceiptReference, item.PaymentReference
	f.paymentRef = strings.TrimSuffix(f.partRef, "-1")
	jp04AssertPaymentHeld(f)
	jp04AssertReceiptsUnallocated(f)
}

func jp04AssertPaymentHeld(f *jp04Fixture) {
	t := f.t
	payment := jp04ReadPayment(f)
	if payment.State != paymentsmodule.PaymentStateCleared || payment.Amount != jp04Amount ||
		payment.Reference != f.paymentRef || len(payment.Parts) != 1 {
		t.Fatalf("held payment = %+v, want one cleared part", payment)
	}
	part := payment.Parts[0]
	if part.Reference != f.partRef || part.PartNumber != 1 || part.Amount != jp04Amount ||
		part.State != paymentsmodule.PaymentPartStateHeld || part.AccountReference != "" ||
		part.SuspenseReference != f.suspenseRef || part.JournalReference != "" ||
		len(part.Allocations) != 0 {
		t.Fatalf("held part = %+v, want no account or allocation", part)
	}
}

func jp04AssertReceiptsUnallocated(f *jp04Fixture) {
	t := f.t
	receipt := journeyDecodeResponse[paymentsmodule.PaymentReceiptView](t, "payment receipt",
		journeyCall(t, f.a, "payment receipt", http.MethodGet,
			jp04PaymentReceipts+f.paymentRef, cast.PaymentsOfficer.Token, ""), http.StatusOK)
	if receipt.Allocated || len(receipt.Allocations) != 0 || receipt.Amount != jp04Amount ||
		receipt.PaymentReference != f.paymentRef || receipt.ReferenceNumber != "" ||
		receipt.State != paymentsmodule.PaymentStateCleared {
		t.Fatalf("payment receipt = %+v, want an unallocated receipt", receipt)
	}
	ledger := journeyDecodeResponse[accounting.ReceiptDetail](t, "ledger receipt",
		journeyCall(t, f.a, "ledger receipt", http.MethodGet,
			jp04ReceiptsPath+f.ledgerReceipt, cast.LedgerMaker.Token, ""), http.StatusOK)
	if ledger.State != "suspense" || ledger.AccountReference != "" ||
		ledger.PaymentReference != f.partRef || ledger.Amount != jp04Amount ||
		len(ledger.Allocations) != 0 {
		t.Fatalf("ledger receipt = %+v, want suspense", ledger)
	}
}

func jp04AssertUnmatchedQueue(f *jp04Fixture) {
	t := f.t
	lines := jp04ReadQueue(f, cast.PaymentsOfficer.Token, "payments officer reads unmatched queue")
	if len(lines) != 1 {
		t.Fatalf("unmatched bank lines = %+v, want one line", lines)
	}
	line := lines[0]
	if line.Reason != "payment_reference_invalid" || line.EntryReference != jp04EntryReference ||
		line.Amount != jp04Amount || line.Currency != f.a.pack.Currency ||
		line.PaymentReference != f.paymentRef || line.SuspenseReference != f.suspenseRef ||
		line.ReferenceText != jp04StatementText || line.CreditorReference != f.damagedRef {
		t.Fatalf("unmatched line = %+v", line)
	}
	jp04AssertSuggestedOrder(f, line)
}

func jp04AssertSuggestedOrder(f *jp04Fixture, line paymentsmodule.UnmatchedBankLine) {
	t := f.t
	if len(line.Suggestions) == 0 {
		t.Fatalf("unmatched line has no suggestions: %+v", line)
	}
	first := line.Suggestions[0]
	if first.Kind != "order" || first.Basis != "reference" || first.Reference != f.order.Reference ||
		first.Amount != jp04Amount || first.State != paymentsmodule.PaymentOrderStateIssued ||
		first.AccountReference != f.vatAccount || first.RegistrationReference != f.vatRegistration ||
		first.TaxpayerReference != f.taxpayerRef {
		t.Fatalf("first suggestion = %+v, want order %s", first, f.order.Reference)
	}
}

func jp04ReadQueue(f *jp04Fixture, token, step string) []paymentsmodule.UnmatchedBankLine {
	f.t.Helper()
	return journeyDecodeResponse[[]paymentsmodule.UnmatchedBankLine](f.t, step,
		journeyCall(f.t, f.a, step, http.MethodGet, jp04UnmatchedPath, token, ""), http.StatusOK)
}

func jp04ClearThroughLedgerRoles(f *jp04Fixture) {
	t := f.t
	draft := journeyDecodeResponse[accounting.Request](t, "open suspense clearance",
		journeyStepRequest(t, f.a, "open suspense clearance", http.MethodPost,
			jp04SuspensePath+"/"+f.suspenseRef+"/clearances", cast.LedgerMaker.Token,
			map[string]any{"account_reference": f.vatAccount}), http.StatusOK)
	if draft.Kind != "suspense_clearance" || draft.State != "draft" || draft.Revision != 1 ||
		draft.Amount != jp04Amount || draft.Maker != "principal-accounting-a" || draft.Reference == "" {
		t.Fatalf("clearance draft = %+v", draft)
	}
	f.requestPath = jp04RequestsPath + draft.Reference
	submitted := journeyDecodeResponse[accounting.Request](t, "submit suspense clearance",
		journeyStepRequest(t, f.a, "submit suspense clearance", http.MethodPost,
			f.requestPath+"/submission", cast.LedgerMaker.Token, map[string]any{"revision": 1}),
		http.StatusOK)
	if submitted.State != "pending_approval" || submitted.Revision != 2 || submitted.VoucherNumber == "" {
		t.Fatalf("submitted clearance = %+v", submitted)
	}
	jp04AssertPaymentRefusals(f)
	approved := journeyDecodeResponse[accounting.Request](t, "approve suspense clearance",
		journeyStepRequest(t, f.a, "approve suspense clearance", http.MethodPost,
			f.requestPath+"/decision", cast.LedgerApprover.Token,
			map[string]any{"revision": 2, "decision": "approve"}), http.StatusOK)
	if approved.State != "completed" || approved.Revision != 4 ||
		approved.VoucherNumber != submitted.VoucherNumber {
		t.Fatalf("approved clearance = %+v", approved)
	}
	item := journeyDecodeResponse[jp04SuspenseItem](t, "cleared suspense item",
		journeyCall(t, f.a, "cleared suspense item", http.MethodGet,
			jp04SuspensePath+"/"+f.suspenseRef, cast.LedgerMaker.Token, ""), http.StatusOK)
	if item.State != "cleared" || item.Revision != 3 {
		t.Fatalf("cleared suspense item = %+v", item)
	}
	if held := jp04ReadPayment(f); held.Parts[0].AccountReference != "" {
		t.Fatalf("payment before delivery = %+v, want no account yet", held)
	}
	drainPaymentsDelivery(t, f.a)
}

func jp04AssertPaymentRefusals(f *jp04Fixture) {
	t := f.t
	self := journeyStepRequest(t, f.a, "maker approves own clearance", http.MethodPost,
		f.requestPath+"/decision", cast.LedgerMaker.Token,
		map[string]any{"revision": 2, "decision": "approve"})
	journeyRequireProblemIssue(t, "maker approves own clearance", self,
		http.StatusForbidden, "/maker", "maker_is_approver")
	for _, token := range []string{cast.PaymentsOfficer.Token, cast.PaymentsOfficer2.Token} {
		lines := jp04ReadQueue(f, token, "payments officer reads unmatched queue")
		if len(lines) != 1 {
			t.Fatalf("payments officer %s unmatched lines = %+v", token, lines)
		}
		jp04AssertSuggestedOrder(f, lines[0])
		jp04AssertPaymentsCannotClear(f, token)
	}
	other := jp04ReadQueue(f, cast.AccountingOfficerB.Token, "other office officer reads queue")
	if len(other) != 0 {
		t.Fatalf("other office queue = %+v, want no line", other)
	}
}

func jp04AssertPaymentsCannotClear(f *jp04Fixture, token string) {
	t := f.t
	open := journeyStepRequest(t, f.a, "payments officer opens clearance", http.MethodPost,
		jp04SuspensePath+"/"+f.suspenseRef+"/clearances", token,
		map[string]any{"account_reference": f.vatAccount})
	journeyRequireProblemIssue(t, "payments officer opens clearance", open,
		http.StatusForbidden, "/roles", "role_missing")
	approve := journeyStepRequest(t, f.a, "payments officer approves clearance", http.MethodPost,
		f.requestPath+"/decision", token, map[string]any{"revision": 2, "decision": "approve"})
	journeyRequireProblemIssue(t, "payments officer approves clearance", approve,
		http.StatusForbidden, "/roles", "approval_level_missing")
}

func jp04AssertAllocated(f *jp04Fixture) {
	t := f.t
	payment := jp04ReadPayment(f)
	if payment.State != paymentsmodule.PaymentStateCleared || len(payment.Parts) != 1 {
		t.Fatalf("cleared payment = %+v", payment)
	}
	part := payment.Parts[0]
	if part.Reference != f.partRef || part.State != paymentsmodule.PaymentPartStateAllocated ||
		part.AccountReference != f.vatAccount || part.SuspenseReference != f.suspenseRef ||
		part.JournalReference == "" || part.UnspentCredit != jp04Zero ||
		len(part.Allocations) != 1 || part.Allocations[0].LiabilityReference != f.order.LiabilityReference ||
		part.Allocations[0].Component != jp04Component || part.Allocations[0].Amount != jp04Amount {
		t.Fatalf("allocated part = %+v", part)
	}
	order := jp04ReadOrder(f)
	if order.State != paymentsmodule.PaymentOrderStatePaid || order.Reference != f.order.Reference ||
		order.LiabilityReference != f.order.LiabilityReference || order.AccountReference != f.vatAccount {
		t.Fatalf("paid order = %+v", order)
	}
	jp04AssertLedgerReceipt(f, part.JournalReference)
	jp04AssertJournal(f, part.JournalReference)
	receipts := jp04AccountReceipts(f)
	if len(receipts) != 1 || receipts[0].ReceiptReference != f.ledgerReceipt ||
		receipts[0].PaymentReference != f.partRef || receipts[0].AccountReference != f.vatAccount ||
		receipts[0].Amount != jp04Amount || receipts[0].State != "applied" ||
		receipts[0].ValueOn != jp04ValueDay {
		t.Fatalf("account receipts = %+v, want one applied allocation receipt", receipts)
	}
}

func jp04AssertLedgerReceipt(f *jp04Fixture, journal string) {
	t := f.t
	receipt := jp04ReadLedgerReceipt(f)
	if receipt.State != "applied" || receipt.ReceiptReference != f.ledgerReceipt ||
		receipt.PaymentReference != f.partRef || receipt.AccountReference != f.vatAccount ||
		receipt.Amount != jp04Amount || receipt.Allocated != jp04Amount ||
		receipt.Unspent != jp04Zero || receipt.ValueOn != jp04ValueDay ||
		len(receipt.Allocations) != 1 ||
		receipt.Allocations[0].LiabilityReference != f.order.LiabilityReference ||
		receipt.Allocations[0].Component != jp04Component ||
		receipt.Allocations[0].Amount != jp04Amount ||
		receipt.Allocations[0].JournalReference != journal {
		t.Fatalf("applied ledger receipt = %+v", receipt)
	}
}

func jp04AssertJournal(f *jp04Fixture, reference string) {
	t := f.t
	journal := journeyDecodeResponse[jp04Journal](t, "clearance journal",
		journeyCall(t, f.a, "clearance journal", http.MethodGet,
			"/api/v1/journals/"+reference, cast.LedgerMaker.Token, ""), http.StatusOK)
	if journal.Reference != reference || journal.PostingPeriod == "" {
		t.Fatalf("journal = %+v", journal)
	}
	f.period = journal.PostingPeriod
	if !jp04HasSuspenseClearanceLines(f, journal.Entries) {
		t.Fatalf("clearance journal entries = %+v", journal.Entries)
	}
}

func jp04HasSuspenseClearanceLines(f *jp04Fixture, entries []jp04JournalEntry) bool {
	debitSuspense, creditVAT := false, false
	for _, entry := range entries {
		if entry.Kind != "suspense_clearance" {
			continue
		}
		for _, line := range entry.Lines {
			if jp04IsSuspenseDebit(line) {
				debitSuspense = true
			}
			if jp04IsVATCredit(f, line) {
				creditVAT = true
			}
		}
	}
	return debitSuspense && creditVAT
}

func jp04IsSuspenseDebit(line jp04JournalLine) bool {
	return line.LedgerAccount == jp04SuspenseAccount && line.Side == "debit" &&
		line.Amount == jp04Amount && line.AccountReference == ""
}

func jp04IsVATCredit(f *jp04Fixture, line jp04JournalLine) bool {
	return line.LedgerAccount == jp04VATLedgerCode && line.Side == "credit" &&
		line.Amount == jp04Amount && line.AccountReference == f.vatAccount
}

func jp04AssertLedgerZero(f *jp04Fixture) {
	t := f.t
	balance := journeyDecodeResponse[accounting.ConsolidatedBalance](t, "taxpayer balance",
		journeyCall(t, f.a, "taxpayer balance", http.MethodGet,
			"/api/v1/taxpayers/"+f.taxpayerRef+"/account-balance", cast.LedgerMaker.Token, ""),
		http.StatusOK)
	found := false
	for _, account := range balance.Accounts {
		if account.Reference != f.vatAccount {
			continue
		}
		found = true
		if account.Debit == jp04Zero || account.Debit != account.Credit ||
			account.Amount != jp04Zero || account.Kind != "none" || account.Unpaid ||
			account.AvailableCredit != jp04Zero || account.NotYetDue != jp04Zero {
			t.Fatalf("VAT account balance = %+v, want zero", account)
		}
	}
	if !found {
		t.Fatalf("balance answer names no VAT account: %+v", balance)
	}
	jp04AssertTrialBalanceZero(f)
}

func jp04AssertTrialBalanceZero(f *jp04Fixture) {
	t := f.t
	worker, err := accounting.NewJobWorker(t.Context(), f.a.accountingStore, f.a.clock)
	if err != nil {
		t.Fatalf("build accounting job worker: %v", err)
	}
	if err := worker.ExtendPeriodTotals(t.Context(), f.a.pack); err != nil {
		t.Fatalf("extend period totals: %v", err)
	}
	trial := journeyDecodeResponse[accounting.TrialBalance](t, "trial balance",
		journeyCall(t, f.a, "trial balance", http.MethodGet,
			"/api/v1/accounting-periods/"+f.period+jp04TrialBalance, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	found := false
	for _, account := range trial.Accounts {
		if account.Code != jp04SuspenseAccount {
			continue
		}
		found = true
		if account.Debit != jp04Amount || account.Credit != jp04Amount || account.Balance != jp04Zero {
			t.Fatalf("suspense trial balance = %+v, want zero", account)
		}
	}
	if !found {
		t.Fatalf("trial balance names no suspense account: %+v", trial.Accounts)
	}
}

func jp04ReplaySuspenseCleared(f *jp04Fixture) {
	t := f.t
	payment := jp04ReadPayment(f)
	receipt := jp04ReadLedgerReceipt(f)
	order := jp04ReadOrder(f)
	jp04RedeliverAccountingEvent(f, jp04SuspenseEvent, f.suspenseRef)
	drainPaymentsDelivery(t, f.a)
	replayedPayment := jp04ReadPayment(f)
	replayedReceipt := jp04ReadLedgerReceipt(f)
	replayedOrder := jp04ReadOrder(f)
	if replayedPayment.Revision != payment.Revision ||
		!reflect.DeepEqual(replayedPayment.Parts, payment.Parts) {
		t.Fatalf("replayed payment = %+v, want unchanged %+v", replayedPayment, payment)
	}
	if replayedReceipt.Revision != receipt.Revision || replayedReceipt.State != "applied" ||
		len(replayedReceipt.Allocations) != len(receipt.Allocations) ||
		replayedReceipt.PaymentReference != f.partRef {
		t.Fatalf("replayed ledger receipt = %+v, want unchanged revision %d", replayedReceipt, receipt.Revision)
	}
	if replayedOrder.Revision != order.Revision || replayedOrder.State != paymentsmodule.PaymentOrderStatePaid {
		t.Fatalf("replayed order = %+v, want unchanged %+v", replayedOrder, order)
	}
	if receipts := jp04AccountReceipts(f); len(receipts) != 1 ||
		receipts[0].ReceiptReference != f.ledgerReceipt || receipts[0].Revision != receipt.Revision {
		t.Fatalf("account receipts after replay = %+v, want one allocation receipt", receipts)
	}
}

func jp04RedeliverAccountingEvent(f *jp04Fixture, eventType, subject string) {
	f.t.Helper()
	tag, err := f.a.accountingStore.Exec(f.t.Context(), `UPDATE accounting.event_delivery
		SET state='pending', next_attempt_at=$3, acknowledged_at=NULL, dead_lettered_at=NULL,
		    lease_owner='', lease_token='', lease_expires_at=NULL, last_error='', updated_at=$3
		WHERE event_id = (SELECT event_id FROM accounting.outbox WHERE event_type=$1 AND subject=$2)`,
		eventType, subject, f.a.clock.Now().UTC())
	if err != nil || tag.RowsAffected() != 1 {
		f.t.Fatalf("rewind delivery for %s %s: rows=%d err=%v", eventType, subject, tag.RowsAffected(), err)
	}
}

func jp04ReadPayment(f *jp04Fixture) paymentsmodule.Payment {
	f.t.Helper()
	return journeyDecodeResponse[paymentsmodule.Payment](f.t, "payment read",
		journeyCall(f.t, f.a, "payment read", http.MethodGet,
			jp04PaymentsPath+f.paymentRef, cast.PaymentsOfficer.Token, ""), http.StatusOK)
}

func jp04ReadOrder(f *jp04Fixture) paymentsmodule.PaymentOrder {
	f.t.Helper()
	return journeyDecodeResponse[paymentsmodule.PaymentOrder](f.t, "payment order read",
		journeyCall(f.t, f.a, "payment order read", http.MethodGet,
			jp04OrdersPath+f.order.Reference, cast.PaymentsOfficer.Token, ""), http.StatusOK)
}

func jp04ReadLedgerReceipt(f *jp04Fixture) accounting.ReceiptDetail {
	f.t.Helper()
	return journeyDecodeResponse[accounting.ReceiptDetail](f.t, "ledger receipt read",
		journeyCall(f.t, f.a, "ledger receipt read", http.MethodGet,
			jp04ReceiptsPath+f.ledgerReceipt, cast.LedgerMaker.Token, ""), http.StatusOK)
}

func jp04AccountReceipts(f *jp04Fixture) []accounting.ReceiptSummary {
	f.t.Helper()
	return journeyDecodeResponse[[]accounting.ReceiptSummary](f.t, "account receipts",
		journeyCall(f.t, f.a, "account receipts", http.MethodGet,
			"/api/v1/taxpayer-accounts/"+f.vatAccount+"/receipts", cast.LedgerMaker.Token, ""),
		http.StatusOK)
}
