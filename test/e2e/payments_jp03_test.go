package e2e

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	jp03AppLabel         = "paymentsjp03"
	jp03Day              = "2026-12-15"
	jp03DueDay           = "2026-12-20"
	jp03Channel          = "bank_transfer"
	jp03VAT              = "vat"
	jp03IncomeTax        = "income_tax"
	jp03Zero             = "0.00"
	jp03Thousand         = "1000.00"
	jp03VatAmount        = "700.00"
	jp03IncomeAmount     = "300.00"
	jp03TotalAmount      = jp03Thousand
	jp03SecondVatAmount  = "600.00"
	jp03SecondIncome     = "300.00"
	jp03SecondTotal      = "900.00"
	jp03ExtraVatAmount   = "50.00"
	jp03VatMinor         = int64(70000)
	jp03IncomeMinor      = int64(30000)
	jp03SecondVatMinor   = int64(60000)
	jp03ExtraVatMinor    = int64(5000)
	jp03ExtraReturnType  = "vat_jp03_extra"
	jp03Component        = "TAXLB"
	jp03EntryOne         = "JP03-ENTRY-1"
	jp03EntryTwo         = "JP03-ENTRY-2"
	jp03OrderKey         = "jp03-order"
	jp03SecondOrderKey   = "jp03-second-order"
	jp03V1Reference      = "JP03-V1"
	jp03LineTextTwo      = "Second transfer"
	jp03OpeningOne       = jp03Zero
	jp03ClosingOne       = jp03Thousand
	jp03OpeningTwo       = jp03Thousand
	jp03ClosingTwo       = "2000.00"
	jp03OneText          = "1"
	jp03TwoText          = "2"
	jp03PartOneSuffix    = "-1"
	jp03PartTwoSuffix    = "-2"
	jp03AccountPathPart  = "{account}"
	jp03CallbackStep     = "provider callback"
	jp03LabelVAT         = "jp03-vat"
	jp03LabelIncome      = "jp03-income"
	jp03LabelSecondVAT   = "jp03-second-vat"
	jp03LabelSecondInc   = "jp03-second-income"
	jp03LabelExtraVAT    = "jp03-extra"
	jp03Provider         = "example_bank"
	jp03CallbackSecret   = "jp03-callback-secret"
	jp03CallbackKeysJSON = `{"example_bank":"jp03-callback-secret"}`
	jp03ReasonLineAmount = "line_amount_invalid"
	jp03ReasonUnknown    = "liability_unknown"
	jp03PointerAmount    = "/lines/0/amount"
	jp03PointerLiability = "/lines/0/liability_reference"
	jp03ReceiptApplied   = "applied"
	jp03UnexplainedState = "unexplained"
)

type jp03Taxpayer struct {
	party  *a1sParty
	vat    *a1sRegistration
	income *a1sRegistration
}

type jp03Debts struct {
	taxpayer        jp03Taxpayer
	vatAccount      string
	incomeAccount   string
	vatLiability    string
	incomeLiability string
}

type jp03LiabilityView struct {
	LiabilityReference string `json:"liability_reference"`
	Settlement         string `json:"settlement"`
	Open               string `json:"open"`
}

type jp03CashLine struct {
	Reference     string `json:"line_reference"`
	Journal       string `json:"journal_reference"`
	Side          string `json:"side"`
	Amount        string `json:"amount"`
	BankReference string `json:"bank_reference"`
}

type jp03CashJournal struct {
	Lines []jp03CashLine `json:"lines"`
}

type jp03MessageTarget struct {
	Registration string
	TaxType      string
	Liability    string
}

type jp03MessageSpec struct {
	Reference      string
	Amount         string
	ValueDate      string
	Channel        string
	BankAccount    string
	PayerText      string
	EntryReference string
	Target         jp03MessageTarget
}

type jp03ClearedView struct {
	Payment        paymentsmodule.Payment
	PartOne        paymentsmodule.Instruction
	PartTwo        paymentsmodule.Instruction
	OrderReference string
	Debts          jp03Debts
}

type jp03LedgerReceiptWant struct {
	Account          string
	PaymentReference string
	Amount           string
	Liability        string
}

func jp03Equal(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %q, want %q", what, got, want)
	}
}

func jp03Want(t *testing.T, what string, ok bool) {
	t.Helper()
	if !ok {
		t.Fatalf("%s failed", what)
	}
}

func jp03Sum(t *testing.T, a *app, amounts ...string) string {
	t.Helper()
	var total int64
	for _, raw := range amounts {
		money, err := a.pack.Money(raw)
		if err != nil {
			t.Fatalf("parse amount %q: %v", raw, err)
		}
		total += money.MinorUnits()
	}
	totalMoney, err := domain.NewMoney(a.pack.Currency, a.pack.FractionalDigits, total)
	if err != nil {
		t.Fatalf("format total: %v", err)
	}
	return totalMoney.String()
}

func jp03RegisterBoth(t *testing.T, a *app, setup registrationSetup) jp03Taxpayer {
	t.Helper()
	setup = setupDefaults(setup)
	fx := registerTaxpayerWithVAT(t, a, setup)
	party := a1sNewParty(t, a, fx, setup.Applicant)
	income := a1sActivateType(party, a1sIncomeTax, "income_annual")
	paymentFamilyDrain(t, a)
	return jp03Taxpayer{party: party, vat: party.vat, income: income}
}

func jp03PostDebt(t *testing.T, a *app, reg *a1sRegistration,
	label, returnType string, minor int64,
) {
	t.Helper()
	payload := reg.firstPosting(label, minor, jp03DueDay)
	payload["return_type"] = returnType
	a1sApplyHandoff(t, a, payload)
}

func jp03AccountLiabilities(t *testing.T, a *app, account string) []jp03LiabilityView {
	t.Helper()
	path := strings.Replace(accounting.AccountLiabilitiesPath, jp03AccountPathPart, account, 1)
	resp := journeyCall(t, a, "account liabilities", http.MethodGet, path, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[[]jp03LiabilityView](t, "account liabilities", resp, http.StatusOK)
}

func jp03OpenLiability(t *testing.T, a *app, account, open string) string {
	t.Helper()
	for _, item := range jp03AccountLiabilities(t, a, account) {
		if item.Open == open && item.Settlement == "open" {
			return item.LiabilityReference
		}
	}
	t.Fatalf("no open liability of %s on account %s", open, account)
	return ""
}

func jp03Liability(t *testing.T, a *app, reference string) jp03LiabilityView {
	t.Helper()
	path := strings.Replace(accounting.LiabilityPath, "{liability}", reference, 1)
	resp := journeyCall(t, a, "liability read", http.MethodGet, path, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[jp03LiabilityView](t, "liability read", resp, http.StatusOK)
}

func jp03SeedMain(t *testing.T, a *app, tp jp03Taxpayer) jp03Debts {
	t.Helper()
	jp03PostDebt(t, a, tp.vat, jp03LabelVAT, tp.vat.returnType, jp03VatMinor)
	jp03PostDebt(t, a, tp.income, jp03LabelIncome, tp.income.returnType, jp03IncomeMinor)
	paymentFamilyDrain(t, a)
	vatAccount := tp.vat.accountRef()
	incomeAccount := tp.income.accountRef()
	return jp03Debts{
		taxpayer: tp, vatAccount: vatAccount, incomeAccount: incomeAccount,
		vatLiability:    jp03OpenLiability(t, a, vatAccount, jp03VatAmount),
		incomeLiability: jp03OpenLiability(t, a, incomeAccount, jp03IncomeAmount),
	}
}

func jp03OrderLine(liability, amount string) paymentsmodule.PaymentOrderLineInput {
	return paymentsmodule.PaymentOrderLineInput{LiabilityReference: liability, Amount: amount}
}

func jp03OrderCall(t *testing.T, a *app, raw, key string) httpResult {
	t.Helper()
	resp, err := a.do(t.Context(), http.MethodPost, paymentsmodule.PaymentOrdersPath,
		cast.PaymentsOfficer.Token, raw, key)
	if err != nil {
		t.Fatalf("compose order: %v", err)
	}
	return resp
}

func jp03ComposeAndReplay(t *testing.T, a *app, account, key string,
	lines []paymentsmodule.PaymentOrderLineInput,
) paymentsmodule.PaymentOrder {
	t.Helper()
	body := paymentsmodule.CreatePaymentOrderRequest{
		Kind: paymentsmodule.PaymentOrderKindComposed, Lines: lines,
	}
	raw := journeyBody(t, "compose order", body)
	first := jp03OrderCall(t, a, raw, key)
	order := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "compose order", first, http.StatusCreated)
	second := jp03OrderCall(t, a, raw, key)
	replay := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "replay order", second, http.StatusCreated)
	jp03Equal(t, "replay order reference", replay.Reference, order.Reference)
	jp03Equal(t, "replay order content", string(second.Body), string(first.Body))
	jp03Equal(t, "order kind", order.Kind, paymentsmodule.PaymentOrderKindComposed)
	jp03Equal(t, "order state", order.State, paymentsmodule.PaymentOrderStateIssued)
	jp03Equal(t, "order line count", strconv.Itoa(len(order.Lines)), jp03TwoText)
	amounts := make([]string, 0, len(lines))
	for _, line := range lines {
		amounts = append(amounts, line.Amount)
	}
	jp03Equal(t, "order amount", order.Amount, jp03Sum(t, a, amounts...))
	jp03AssertOneComposedOrder(t, a, account, order.Reference)
	return order
}

func jp03AssertOneComposedOrder(t *testing.T, a *app, account, reference string) {
	t.Helper()
	path := strings.Replace(paymentsmodule.AccountPaymentOrdersPath, jp03AccountPathPart, account, 1)
	resp := journeyCall(t, a, "list account orders", http.MethodGet, path, cast.PaymentsOfficer.Token, "")
	orders := journeyDecodeResponse[[]paymentsmodule.PaymentOrder](t, "list account orders", resp, http.StatusOK)
	count := 0
	for _, item := range orders {
		if item.Kind == paymentsmodule.PaymentOrderKindComposed && item.Reference == reference {
			count++
			jp03Equal(t, "listed composed lines", strconv.Itoa(len(item.Lines)), jp03TwoText)
		}
	}
	jp03Equal(t, "composed order count", strconv.Itoa(count), jp03OneText)
}

func jp03AssertOrderRefusals(t *testing.T, a *app, debts jp03Debts) {
	t.Helper()
	step := "order refusal"
	tooLarge := journeyStepRequest(t, a, step, http.MethodPost, paymentsmodule.PaymentOrdersPath,
		cast.PaymentsOfficer.Token, paymentsmodule.CreatePaymentOrderRequest{
			Kind: paymentsmodule.PaymentOrderKindComposed,
			Lines: []paymentsmodule.PaymentOrderLineInput{
				jp03OrderLine(debts.vatLiability, "800.00"),
			},
		})
	journeyAssertIssue(t, step, tooLarge, jp03PointerAmount, jp03ReasonLineAmount, "")
	unknown := journeyStepRequest(t, a, step, http.MethodPost, paymentsmodule.PaymentOrdersPath,
		cast.PaymentsOfficer.Token, paymentsmodule.CreatePaymentOrderRequest{
			Kind: paymentsmodule.PaymentOrderKindComposed,
			Lines: []paymentsmodule.PaymentOrderLineInput{
				jp03OrderLine("LIAB-JP03-UNKNOWN", "1.00"),
			},
		})
	journeyAssertIssue(t, step, unknown, jp03PointerLiability, jp03ReasonUnknown, "")
}

func jp03AssertSettledRefusal(t *testing.T, a *app, debts jp03Debts) {
	t.Helper()
	step := "settled liability refusal"
	resp := journeyStepRequest(t, a, step, http.MethodPost, paymentsmodule.PaymentOrdersPath,
		cast.PaymentsOfficer.Token, paymentsmodule.CreatePaymentOrderRequest{
			Kind: paymentsmodule.PaymentOrderKindComposed,
			Lines: []paymentsmodule.PaymentOrderLineInput{
				jp03OrderLine(debts.vatLiability, "1.00"),
			},
		})
	journeyConflict(t, step, resp, jp03PointerLiability, string(domain.ReasonLiabilityNotOpen))
}

func jp03StatementCSV(sequence int, opening, closing string, lines ...string) []byte {
	var out strings.Builder
	fmt.Fprintf(&out, "sequence_no,statement_on,opening_balance,closing_balance\n%d,%s,%s,%s\n",
		sequence, jp03Day, opening, closing)
	out.WriteString("entry_reference,value_on,amount,reference_text\n")
	for _, line := range lines {
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return []byte(out.String())
}

func jp03CreditLine(entry, amount, text string) string {
	return entry + "," + jp03Day + "," + amount + "," + text
}

func jp03LoadStatement(t *testing.T, a *app, sequence int, opening, closing string,
	lines ...string,
) accounting.BankStatement {
	t.Helper()
	return loadBankFile(t, a, cast.TreasuryOfficer.Token, bankFileAccount,
		jp03StatementCSV(sequence, opening, closing, lines...))
}

func jp03ReadStatement(t *testing.T, a *app, reference string) accounting.BankStatement {
	t.Helper()
	path := strings.Replace(accounting.BankStatementPath, "{statement}", reference, 1)
	resp := journeyCall(t, a, "read statement", http.MethodGet, path, cast.TreasuryOfficer.Token, "")
	return journeyDecodeResponse[accounting.BankStatement](t, "read statement", resp, http.StatusOK)
}

func jp03AssertStatementUnexplained(t *testing.T, a *app, reference string) {
	t.Helper()
	statement := jp03ReadStatement(t, a, reference)
	jp03Equal(t, "statement line count", strconv.Itoa(len(statement.Lines)), jp03OneText)
	line := statement.Lines[0]
	jp03Equal(t, "statement line state", line.State, jp03UnexplainedState)
	jp03Equal(t, "statement line matches", strconv.Itoa(len(line.LedgerLines)), "0")
}

func jp03AnsweredCleared(t *testing.T, a *app) []paymentsmodule.Instruction {
	t.Helper()
	path := paymentsmodule.InstructionsPath + "?state=answered"
	resp := journeyCall(t, a, "payment instructions", http.MethodGet, path, cast.PaymentsOfficer.Token, "")
	items := journeyDecodeResponse[[]paymentsmodule.Instruction](t, "payment instructions", resp, http.StatusOK)
	out := make([]paymentsmodule.Instruction, 0)
	for _, item := range items {
		if item.Message == paymentsmodule.ActionPaymentCleared {
			out = append(out, item)
		}
	}
	return out
}

func jp03ReadPayment(t *testing.T, a *app, reference string) paymentsmodule.Payment {
	t.Helper()
	path := strings.Replace(paymentsmodule.PaymentPath, "{payment}", reference, 1)
	resp := journeyCall(t, a, "read payment", http.MethodGet, path, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.Payment](t, "read payment", resp, http.StatusOK)
}

func jp03ReadClearedPayment(t *testing.T, a *app) (paymentsmodule.Payment,
	paymentsmodule.Instruction, paymentsmodule.Instruction,
) {
	t.Helper()
	items := jp03AnsweredCleared(t, a)
	if len(items) != 2 {
		t.Fatalf("cleared message count = %d, want 2: %+v", len(items), items)
	}
	var first, second paymentsmodule.Instruction
	for _, item := range items {
		if strings.HasSuffix(item.Reference, jp03PartOneSuffix) {
			first = item
		} else if strings.HasSuffix(item.Reference, jp03PartTwoSuffix) {
			second = item
		}
	}
	base := strings.TrimSuffix(first.Reference, jp03PartOneSuffix)
	jp03Equal(t, "second part reference", second.Reference, base+jp03PartTwoSuffix)
	jp03Equal(t, "first instruction state", first.State, paymentsmodule.InstructionStateAnswered)
	jp03Equal(t, "second instruction state", second.State, paymentsmodule.InstructionStateAnswered)
	return jp03ReadPayment(t, a, base), first, second
}

func jp03PaymentPath(reference string) string {
	return strings.Replace(paymentsmodule.PaymentPath, "{payment}", reference, 1)
}

func jp03MessageHash(t *testing.T, a *app, spec jp03MessageSpec) string {
	t.Helper()
	payload, issues := paymentcontract.BuildPaymentCleared(paymentcontract.Message{
		Message: paymentcontract.ActionPaymentCleared,
		Evidence: paymentcontract.Evidence{
			PaymentReference: spec.Reference, Amount: spec.Amount,
			Currency: a.pack.Currency, ValueDate: spec.ValueDate,
			Channel: spec.Channel, BankAccount: spec.BankAccount,
			PayerText: spec.PayerText,
			Target: &paymentcontract.Target{
				RegistrationReference: spec.Target.Registration,
				TaxType:               spec.Target.TaxType,
				LiabilityReference:    spec.Target.Liability,
			},
		},
	}, a.pack.FractionalDigits)
	jp03Equal(t, "message issues", strconv.Itoa(len(issues)), "0")
	payload.SchemaVersion = 2
	payload.BankEntryReference = spec.EntryReference
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal cleared message: %v", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func jp03PartAllocation(t *testing.T, part paymentsmodule.PaymentPart, liability, amount string) {
	t.Helper()
	jp03Equal(t, "part state", part.State, paymentsmodule.PaymentPartStateAllocated)
	jp03Equal(t, "part allocation count", strconv.Itoa(len(part.Allocations)), jp03OneText)
	allocation := part.Allocations[0]
	jp03Equal(t, "part liability", allocation.LiabilityReference, liability)
	jp03Equal(t, "part component", allocation.Component, jp03Component)
	jp03Equal(t, "part allocated amount", allocation.Amount, amount)
	jp03Want(t, "part journal present", part.JournalReference != "")
}

func jp03AssertClearedView(t *testing.T, a *app, view jp03ClearedView) {
	t.Helper()
	payment := view.Payment
	jp03Equal(t, "payment state", payment.State, paymentsmodule.PaymentStateCleared)
	jp03Equal(t, "payment amount", payment.Amount, jp03TotalAmount)
	jp03Equal(t, "payment reference number", payment.PaymentReference, view.OrderReference)
	jp03Equal(t, "payment entry reference", payment.EntryReference, jp03EntryOne)
	jp03Equal(t, "payment channel", payment.Channel, jp03Channel)
	jp03Equal(t, "payment bank account", payment.BankAccount, bankFileAccount)
	jp03Equal(t, "payment value day", payment.ValueOn, jp03Day)
	jp03Equal(t, "payment part count", strconv.Itoa(len(payment.Parts)), jp03TwoText)
	first, second := payment.Parts[0], payment.Parts[1]
	jp03Equal(t, "first part reference", first.Reference, payment.Reference+jp03PartOneSuffix)
	jp03Equal(t, "second part reference", second.Reference, payment.Reference+jp03PartTwoSuffix)
	jp03Equal(t, "first part amount", first.Amount, jp03VatAmount)
	jp03Equal(t, "second part amount", second.Amount, jp03IncomeAmount)
	jp03Equal(t, "payment part total", jp03Sum(t, a, first.Amount, second.Amount), payment.Amount)
	jp03PartAllocation(t, first, view.Debts.vatLiability, jp03VatAmount)
	jp03PartAllocation(t, second, view.Debts.incomeLiability, jp03IncomeAmount)
	jp03Equal(t, "first instruction reference", view.PartOne.Reference, payment.Reference+jp03PartOneSuffix)
	jp03Equal(t, "second instruction reference", view.PartTwo.Reference, payment.Reference+jp03PartTwoSuffix)
	baseSpec := jp03MessageSpec{
		ValueDate: jp03Day, Channel: jp03Channel, BankAccount: bankFileAccount,
		PayerText: view.OrderReference, EntryReference: jp03EntryOne,
	}
	firstSpec := baseSpec
	firstSpec.Reference, firstSpec.Amount = view.PartOne.Reference, jp03VatAmount
	firstSpec.Target = jp03MessageTarget{
		Registration: view.Debts.taxpayer.vat.reference, TaxType: jp03VAT,
		Liability: view.Debts.vatLiability,
	}
	jp03Equal(t, "first message content", view.PartOne.ContentSHA256, jp03MessageHash(t, a, firstSpec))
	secondSpec := baseSpec
	secondSpec.Reference, secondSpec.Amount = view.PartTwo.Reference, jp03IncomeAmount
	secondSpec.Target = jp03MessageTarget{
		Registration: view.Debts.taxpayer.income.reference, TaxType: jp03IncomeTax,
		Liability: view.Debts.incomeLiability,
	}
	jp03Equal(t, "second message content", view.PartTwo.ContentSHA256, jp03MessageHash(t, a, secondSpec))
}

func jp03ReadPaymentReceipt(t *testing.T, a *app, paymentReference string) paymentsmodule.PaymentReceiptView {
	t.Helper()
	path := strings.Replace(paymentsmodule.PaymentReceiptPath, "{receipt}", paymentReference, 1)
	resp := journeyCall(t, a, "payment receipt", http.MethodGet, path, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.PaymentReceiptView](
		t, "payment receipt", resp, http.StatusOK)
}

func jp03ReceiptAllocation(t *testing.T, allocations []paymentsmodule.PaymentReceiptAllocation,
	liability string,
) string {
	t.Helper()
	for _, item := range allocations {
		if item.LiabilityReference == liability {
			jp03Equal(t, "receipt allocation component", item.Component, jp03Component)
			return item.Amount
		}
	}
	t.Fatalf("payment receipt has no allocation for %s", liability)
	return ""
}

func jp03AssertPaymentsReceipt(t *testing.T, a *app, receipt paymentsmodule.PaymentReceiptView,
	paymentReference, orderReference string, debts jp03Debts,
) {
	t.Helper()
	jp03Want(t, "receipt number present", receipt.Number != "")
	jp03Equal(t, "receipt payment reference", receipt.PaymentReference, paymentReference)
	jp03Equal(t, "receipt reference number", receipt.ReferenceNumber, orderReference)
	jp03Equal(t, "receipt amount", receipt.Amount, jp03TotalAmount)
	jp03Want(t, "receipt allocated", receipt.Allocated)
	jp03Equal(t, "receipt state", receipt.State, paymentsmodule.PaymentStateCleared)
	jp03Equal(t, "receipt allocation count", strconv.Itoa(len(receipt.Allocations)), jp03TwoText)
	vat := jp03ReceiptAllocation(t, receipt.Allocations, debts.vatLiability)
	income := jp03ReceiptAllocation(t, receipt.Allocations, debts.incomeLiability)
	jp03Equal(t, "receipt vat allocation", vat, jp03VatAmount)
	jp03Equal(t, "receipt income allocation", income, jp03IncomeAmount)
	jp03Equal(t, "receipt allocation total", jp03Sum(t, a, vat, income), receipt.Amount)
}

func jp03AccountReceipts(t *testing.T, a *app, account string) []accounting.ReceiptSummary {
	t.Helper()
	path := strings.Replace(accounting.AccountReceiptsPath, jp03AccountPathPart, account, 1)
	resp := journeyCall(t, a, "account receipts", http.MethodGet, path, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[[]accounting.ReceiptSummary](
		t, "account receipts", resp, http.StatusOK)
}

func jp03LedgerReceipt(t *testing.T, a *app, reference string) accounting.ReceiptDetail {
	t.Helper()
	path := strings.Replace(accounting.ReceiptPath, "{receipt}", reference, 1)
	resp := journeyCall(t, a, "ledger receipt", http.MethodGet, path, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[accounting.ReceiptDetail](t, "ledger receipt", resp, http.StatusOK)
}

func jp03AssertLedgerReceipt(t *testing.T, a *app,
	want jp03LedgerReceiptWant,
) accounting.ReceiptDetail {
	t.Helper()
	summaries := jp03AccountReceipts(t, a, want.Account)
	jp03Equal(t, "account receipt count", strconv.Itoa(len(summaries)), jp03OneText)
	summary := summaries[0]
	jp03Equal(t, "ledger receipt payment reference", summary.PaymentReference, want.PaymentReference)
	jp03Equal(t, "ledger receipt amount", summary.Amount, want.Amount)
	jp03Equal(t, "ledger receipt state", summary.State, jp03ReceiptApplied)
	detail := jp03LedgerReceipt(t, a, summary.ReceiptReference)
	jp03Equal(t, "ledger receipt detail amount", detail.Amount, want.Amount)
	jp03Equal(t, "ledger receipt allocated", detail.Allocated, want.Amount)
	jp03Equal(t, "ledger receipt unspent", detail.Unspent, jp03Zero)
	jp03Equal(t, "ledger allocation count", strconv.Itoa(len(detail.Allocations)), jp03OneText)
	allocation := detail.Allocations[0]
	jp03Equal(t, "ledger allocation liability", allocation.LiabilityReference, want.Liability)
	jp03Equal(t, "ledger allocation component", allocation.Component, jp03Component)
	jp03Equal(t, "ledger allocation amount", allocation.Amount, want.Amount)
	jp03Want(t, "ledger allocation journal present", allocation.JournalReference != "")
	return detail
}

func jp03AssertReceiptMatchesLedger(t *testing.T,
	receipt paymentsmodule.PaymentReceiptView, details ...accounting.ReceiptDetail,
) {
	t.Helper()
	for _, detail := range details {
		jp03Equal(t, "ledger receipt allocation count", strconv.Itoa(len(detail.Allocations)), jp03OneText)
		allocation := detail.Allocations[0]
		paymentsAmount := jp03ReceiptAllocation(t, receipt.Allocations, allocation.LiabilityReference)
		jp03Equal(t, "receipt matches ledger", paymentsAmount, allocation.Amount)
	}
}

func jp03CashJournalRead(t *testing.T, a *app) jp03CashJournal {
	t.Helper()
	path := strings.Replace(accounting.CashJournalPath, "{bank_account}", bankFileAccount, 1)
	resp := journeyCall(t, a, "cash journal", http.MethodGet, path, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[jp03CashJournal](t, "cash journal", resp, http.StatusOK)
}

func jp03CashLinesFor(t *testing.T, a *app, bankReference string) []jp03CashLine {
	t.Helper()
	journal := jp03CashJournalRead(t, a)
	out := make([]jp03CashLine, 0)
	for _, line := range journal.Lines {
		if line.BankReference == bankReference {
			out = append(out, line)
		}
	}
	return out
}

func jp03CashReferences(lines []jp03CashLine) []string {
	references := make([]string, 0, len(lines))
	for _, line := range lines {
		references = append(references, line.Reference)
	}
	slices.Sort(references)
	return references
}

func jp03CashHasJournal(lines []jp03CashLine, journal string) bool {
	for _, line := range lines {
		if line.Journal == journal {
			return true
		}
	}
	return false
}

func jp03AssertStatementMatched(t *testing.T, a *app, statementReference, entryReference string,
	details ...accounting.ReceiptDetail,
) {
	t.Helper()
	statement := jp03ReadStatement(t, a, statementReference)
	jp03Equal(t, "statement line count", strconv.Itoa(len(statement.Lines)), jp03OneText)
	line := statement.Lines[0]
	jp03Equal(t, "statement line entry", line.EntryReference, entryReference)
	jp03Equal(t, "statement line amount", line.Amount, jp03TotalAmount)
	jp03Equal(t, "statement line state", line.State, "matched")
	jp03Equal(t, "statement ledger line count", strconv.Itoa(len(line.LedgerLines)), jp03TwoText)
	cashLines := jp03CashLinesFor(t, a, entryReference)
	jp03Equal(t, "cash line count", strconv.Itoa(len(cashLines)), jp03TwoText)
	amounts := make([]string, 0, len(cashLines))
	for _, cash := range cashLines {
		jp03Equal(t, "cash line side", cash.Side, "debit")
		amounts = append(amounts, cash.Amount)
	}
	jp03Equal(t, "cash line total", jp03Sum(t, a, amounts...), line.Amount)
	got := slices.Clone(line.LedgerLines)
	slices.Sort(got)
	jp03Equal(t, "matched cash lines", strings.Join(got, ","),
		strings.Join(jp03CashReferences(cashLines), ","))
	for _, detail := range details {
		jp03Equal(t, "ledger receipt allocation count", strconv.Itoa(len(detail.Allocations)), jp03OneText)
		jp03Want(t, "cash line for allocation journal",
			jp03CashHasJournal(cashLines, detail.Allocations[0].JournalReference))
	}
}

func jp03ReplayMatchingJob(t *testing.T, a *app, paymentReference, statementReference string) {
	t.Helper()
	before := journeyCall(t, a, "payment before job replay", http.MethodGet,
		jp03PaymentPath(paymentReference), cast.PaymentsOfficer.Token, "")
	messages := jp03AnsweredCleared(t, a)
	err := a.services.PaymentsJobs.RunEvent(t.Context(),
		paymentsmodule.BankStatementLoadedEventType, a.clock.Now())
	if err != nil {
		t.Fatalf("run matching job again: %v", err)
	}
	after := journeyCall(t, a, "payment after job replay", http.MethodGet,
		jp03PaymentPath(paymentReference), cast.PaymentsOfficer.Token, "")
	jp03Equal(t, "payment after replay", string(after.Body), string(before.Body))
	repeated := jp03AnsweredCleared(t, a)
	jp03Equal(t, "cleared messages after replay", strconv.Itoa(len(repeated)), strconv.Itoa(len(messages)))
	statement := jp03ReadStatement(t, a, statementReference)
	jp03Equal(t, "statement matches after replay", strconv.Itoa(len(statement.Lines[0].LedgerLines)), jp03TwoText)
}

func jp03AssertSettledBalances(t *testing.T, a *app, debts jp03Debts) {
	t.Helper()
	for _, reference := range []string{debts.vatLiability, debts.incomeLiability} {
		liability := jp03Liability(t, a, reference)
		jp03Equal(t, "liability settlement", liability.Settlement, "settled")
		jp03Equal(t, "liability open", liability.Open, jp03Zero)
	}
	path := strings.Replace(accounting.AccountBalancePath, "{taxpayer_reference}",
		debts.taxpayer.party.taxpayerRef, 1)
	resp := journeyCall(t, a, "balance answer", http.MethodGet, path, cast.LedgerMaker.Token, "")
	balance := journeyDecodeResponse[accounting.ConsolidatedBalance](
		t, "balance answer", resp, http.StatusOK)
	jp03Equal(t, "consolidated balance", balance.Balance, jp03Zero)
	jp03Equal(t, "collectable arrears", balance.CollectableArrears, jp03Zero)
	jp03Equal(t, "refundable net credit", balance.RefundableNetCredit, jp03Zero)
	jp03Equal(t, "taxpayer account count", strconv.Itoa(len(balance.Accounts)), jp03TwoText)
	for _, account := range balance.Accounts {
		jp03Equal(t, "account kind", account.Kind, a1sKindNone)
		jp03Equal(t, "account amount", account.Amount, jp03Zero)
		jp03Equal(t, "account available credit", account.AvailableCredit, jp03Zero)
		jp03Equal(t, "account reserved credit", account.ReservedCredit, jp03Zero)
		jp03Want(t, "account not unpaid", !account.Unpaid)
		jp03Equal(t, "account debit", account.Debit, account.Credit)
	}
}

func jp03SignedCallback(t *testing.T, a *app, body string) {
	t.Helper()
	timestamp := strconv.FormatInt(a.clock.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(jp03CallbackSecret))
	mac.Write([]byte(timestamp + "." + body))
	path := strings.Replace(paymentsmodule.ProviderCallbacksPath, "{provider}", jp03Provider, 1)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, a.baseURL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build provider callback: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(paymentsmodule.CallbackTimestampHeader, timestamp)
	req.Header.Set(paymentsmodule.CallbackSignatureHeader, hex.EncodeToString(mac.Sum(nil)))
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatalf("post provider callback: %v", err)
	}
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read provider callback: %v / %v", readErr, closeErr)
	}
	result := httpResult{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: data}
	journeyStatus(t, jp03CallbackStep, result, http.StatusOK)
	receipt := journeyDecodeResponse[paymentsmodule.ProviderCallbackReceipt](
		t, jp03CallbackStep, result, http.StatusOK)
	jp03Equal(t, "callback provider", receipt.Provider, jp03Provider)
	jp03Equal(t, "callback reference", receipt.ProviderReference, jp03EntryTwo)
}

func jp03SecondSetup() registrationSetup {
	profile := validIndividualProfile()
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "3 North Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	profile["contact"] = map[string]any{"email": "second@example.test", "phone": "+12345679"}
	return registrationSetup{Profile: profile}
}

func jp03RunSecondCase(t *testing.T, a *app) {
	t.Helper()
	tp := jp03RegisterBoth(t, a, jp03SecondSetup())
	jp03PostDebt(t, a, tp.vat, jp03LabelSecondVAT, tp.vat.returnType, jp03SecondVatMinor)
	jp03PostDebt(t, a, tp.income, jp03LabelSecondInc, tp.income.returnType, jp03IncomeMinor)
	jp03PostDebt(t, a, tp.vat, jp03LabelExtraVAT, jp03ExtraReturnType, jp03ExtraVatMinor)
	paymentFamilyDrain(t, a)
	vatAccount := tp.vat.accountRef()
	incomeAccount := tp.income.accountRef()
	secondVat := jp03OpenLiability(t, a, vatAccount, jp03SecondVatAmount)
	secondIncome := jp03OpenLiability(t, a, incomeAccount, jp03SecondIncome)
	extraVat := jp03OpenLiability(t, a, vatAccount, jp03ExtraVatAmount)
	order := jp03ComposeAndReplay(t, a, vatAccount, jp03SecondOrderKey,
		[]paymentsmodule.PaymentOrderLineInput{
			jp03OrderLine(secondVat, jp03SecondVatAmount),
			jp03OrderLine(secondIncome, jp03SecondIncome),
		})
	callback := journeyBody(t, jp03CallbackStep, map[string]any{
		"provider_reference": jp03EntryTwo, "amount": jp03SecondTotal,
		"payment_reference": order.Reference,
	})
	jp03SignedCallback(t, a, callback)
	paymentFamilyDrain(t, a)
	jp03AssertLedgerReceiptsSum(t, a, vatAccount, incomeAccount)
	statement := jp03LoadStatement(t, a, 2, jp03OpeningTwo, jp03ClosingTwo,
		jp03CreditLine(jp03EntryTwo, jp03TotalAmount, jp03LineTextTwo))
	jp03AssertStatementUnexplained(t, a, statement.Reference)
	paymentFamilyDrain(t, a)
	jp03AssertStatementUnexplained(t, a, statement.Reference)
	jp03SendVersionOne(t, a, tp, extraVat)
	jp03AssertVersionOnePosted(t, a, vatAccount, extraVat)
}

func jp03AssertLedgerReceiptsSum(t *testing.T, a *app, vatAccount, incomeAccount string) {
	t.Helper()
	vatReceipts := jp03AccountReceipts(t, a, vatAccount)
	incomeReceipts := jp03AccountReceipts(t, a, incomeAccount)
	jp03Equal(t, "second vat receipts", strconv.Itoa(len(vatReceipts)), jp03OneText)
	jp03Equal(t, "second income receipts", strconv.Itoa(len(incomeReceipts)), jp03OneText)
	jp03Equal(t, "second vat receipt amount", vatReceipts[0].Amount, jp03SecondVatAmount)
	jp03Equal(t, "second income receipt amount", incomeReceipts[0].Amount, jp03SecondIncome)
	amounts := []string{vatReceipts[0].Amount, incomeReceipts[0].Amount}
	jp03Equal(t, "second receipt total", jp03Sum(t, a, amounts...), jp03SecondTotal)
}

func jp03SendVersionOne(t *testing.T, a *app, tp jp03Taxpayer, liability string) {
	t.Helper()
	sendPaymentsMessage(t, a, "jp03-version-one",
		paymentMessage(paymentsmodule.ActionPaymentCleared, map[string]any{
			"payment_reference": jp03V1Reference, "amount": jp03ExtraVatAmount,
			"currency": a.pack.Currency, "value_date": jp03Day,
			"channel": jp03Channel, "bank_account": bankFileAccount,
			"payer_text": "Version one payer",
			"target": map[string]any{
				"registration_reference": tp.vat.reference,
				"tax_type":               jp03VAT,
				"liability_reference":    liability,
			},
		}))
	paymentFamilyDrain(t, a)
}

func jp03AssertVersionOnePosted(t *testing.T, a *app, vatAccount, liability string) {
	t.Helper()
	settled := jp03Liability(t, a, liability)
	jp03Equal(t, "version one liability", settled.Settlement, "settled")
	jp03Equal(t, "version one liability open", settled.Open, jp03Zero)
	var found accounting.ReceiptDetail
	for _, summary := range jp03AccountReceipts(t, a, vatAccount) {
		if summary.PaymentReference == jp03V1Reference {
			found = jp03LedgerReceipt(t, a, summary.ReceiptReference)
		}
	}
	jp03Equal(t, "version one receipt payment", found.PaymentReference, jp03V1Reference)
	jp03Equal(t, "version one receipt amount", found.Amount, jp03ExtraVatAmount)
	jp03Equal(t, "version one receipt allocated", found.Allocated, jp03ExtraVatAmount)
	jp03Equal(t, "version one receipt unspent", found.Unspent, jp03Zero)
	jp03Equal(t, "version one allocation count", strconv.Itoa(len(found.Allocations)), jp03OneText)
	allocation := found.Allocations[0]
	jp03Equal(t, "version one allocation liability", allocation.LiabilityReference, liability)
	jp03Equal(t, "version one allocation amount", allocation.Amount, jp03ExtraVatAmount)
	jp03Equal(t, "version one allocation component", allocation.Component, jp03Component)
}

func TestJP03PayDebtsInTwoTaxesWithOneTransfer(t *testing.T) {
	t.Parallel()
	a := startSimulatedPaymentsWithEnv(t, jp03AppLabel, nil, map[string]string{
		wiring.PaymentProviderCallbackKeysEnv: jp03CallbackKeysJSON,
	})
	t1 := jp03RegisterBoth(t, a, registrationSetup{
		Kind: "organisation", Applicant: testTokenApplicant2,
	})
	debts := jp03SeedMain(t, a, t1)
	order := jp03ComposeAndReplay(t, a, debts.vatAccount, jp03OrderKey,
		[]paymentsmodule.PaymentOrderLineInput{
			jp03OrderLine(debts.vatLiability, jp03VatAmount),
			jp03OrderLine(debts.incomeLiability, jp03IncomeAmount),
		})
	jp03AssertOrderRefusals(t, a, debts)
	statement := jp03LoadStatement(t, a, 1, jp03OpeningOne, jp03ClosingOne,
		jp03CreditLine(jp03EntryOne, jp03TotalAmount, order.Reference))
	paymentFamilyDrain(t, a)
	payment, firstPart, secondPart := jp03ReadClearedPayment(t, a)
	jp03AssertClearedView(t, a, jp03ClearedView{
		Payment: payment, PartOne: firstPart, PartTwo: secondPart,
		OrderReference: order.Reference, Debts: debts,
	})
	receipt := jp03ReadPaymentReceipt(t, a, payment.Reference)
	jp03AssertPaymentsReceipt(t, a, receipt, payment.Reference, order.Reference, debts)
	vatDetail := jp03AssertLedgerReceipt(t, a, jp03LedgerReceiptWant{
		Account: debts.vatAccount, PaymentReference: payment.Reference + jp03PartOneSuffix,
		Amount: jp03VatAmount, Liability: debts.vatLiability,
	})
	incomeDetail := jp03AssertLedgerReceipt(t, a, jp03LedgerReceiptWant{
		Account: debts.incomeAccount, PaymentReference: payment.Reference + jp03PartTwoSuffix,
		Amount: jp03IncomeAmount, Liability: debts.incomeLiability,
	})
	jp03AssertReceiptMatchesLedger(t, receipt, vatDetail, incomeDetail)
	jp03AssertStatementMatched(t, a, statement.Reference, jp03EntryOne, vatDetail, incomeDetail)
	jp03AssertSettledRefusal(t, a, debts)
	jp03ReplayMatchingJob(t, a, payment.Reference, statement.Reference)
	jp03AssertSettledBalances(t, a, debts)
	jp03RunSecondCase(t, a)
}
