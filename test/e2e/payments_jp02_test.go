package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/bankfile"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	jp02MainLabel         = "paymentsjp02"
	jp02MT940Label        = "paymentsjp02mt940"
	jp02FirstFilingDay    = "2027-01-05"
	jp02SecondFilingDay   = "2027-02-01"
	jp02ValueDay          = "2027-02-22"
	jp02FirstEntry        = "JP2ENTRY01"
	jp02SecondEntry       = "JP2ENTRY02"
	jp02FirstText         = "Bank transfer for order"
	jp02SecondTextPrefix  = "INV 77 "
	jp02Amount            = "1200.00"
	jp02PartialAmount     = "400.00"
	jp02OpenAmount        = "800.00"
	jp02ZeroAmount        = "0.00"
	jp02ClosingWithSecond = "1600.00"
	jp02Component         = "TAXLB"
	jp02Channel           = "bank_transfer"
	jp02CopyReasonOne     = "taxpayer_request"
	jp02CopyReasonTwo     = "office_error"
	jp02ReceiptNotReady   = "receipt_not_ready"
	jp02ReasonRequired    = "reason_required"
	jp02ReasonPointer     = "/reason"
	jp02AlreadyLoaded     = "statement_already_loaded"
	jp02SupervisorToken   = "supervisor-a"
	jp02VATFields         = `{"box_01_std_sales":"20000.00","box_02_output_vat":"2000.00",` +
		`"box_03_input_vat":"800.00","box_04_import_vat":"0.00","box_05_net_tax_due":"1200.00"}`
	jp02SubmissionBody = `{"acknowledged_warnings":[]}`
)

type jp02CSVLine struct {
	Entry, ValueOn, Amount, Text, Reference string
}

type jp02CSVSpec struct {
	Sequence    int
	StatementOn string
	Opening     string
	Closing     string
	Line        jp02CSVLine
}

type jp02Setup struct {
	a             *app
	fx            approvedTaxpayer
	vatRef        string
	incomeRef     string
	taxpayerRef   string
	vatAccount    string
	incomeAccount string
	firstOrder    paymentsmodule.PaymentOrder
	secondOrder   paymentsmodule.PaymentOrder
}

type jp02Journey struct {
	t               *testing.T
	a               *app
	setup           *jp02Setup
	firstCSV        []byte
	firstStatement  accounting.BankStatement
	secondStatement accounting.BankStatement
	paymentRef      string
	payment         paymentsmodule.Payment
	receipt         paymentsmodule.PaymentReceiptView
	ledgerReceipt   accounting.ReceiptDetail
	cashLine        jp02CashLine
	noticesBefore   map[int64]bool
}

type jp02Liability struct {
	LiabilityReference string `json:"liability_reference"`
	OriginReference    string `json:"origin_reference"`
	PeriodStart        string `json:"period_start"`
	PeriodEnd          string `json:"period_end"`
	Settlement         string `json:"settlement"`
	Assessed           string `json:"assessed"`
	Cleared            string `json:"cleared"`
	Open               string `json:"open"`
}

type jp02CashJournal struct {
	Lines []jp02CashLine `json:"lines"`
}

type jp02CashLine struct {
	Reference     string `json:"line_reference"`
	Journal       string `json:"journal_reference"`
	Side          string `json:"side"`
	Amount        string `json:"amount"`
	BankReference string `json:"bank_reference"`
}

type jp02Journal struct {
	Reference string `json:"journal_reference"`
	Entries   []struct {
		BusinessReference string `json:"business_reference"`
		EffectiveOn       string `json:"effective_on"`
		Lines             []struct {
			Side       string `json:"side"`
			Amount     string `json:"amount"`
			Account    string `json:"account_reference"`
			Liability  string `json:"liability_reference"`
			Component  string `json:"component"`
			Bank       string `json:"bank_account"`
			LedgerCode string `json:"ledger_account"`
		} `json:"lines"`
	} `json:"entries"`
}

type jp02OwnerNotice struct {
	ID      int64  `json:"id"`
	Channel string `json:"channel"`
	State   string `json:"state"`
}

type jp02ReplayState struct {
	Instructions  int
	LedgerReceipt int
	Notices       int
	StatementLine int
	FirstOrder    string
	SecondOrder   string
	Receipt       string
}

func TestJP02PayOneOrderByBankTransferAndGetSignedReceipt(t *testing.T) {
	t.Parallel()
	outcomes := make(chan *jp02Journey, 1)
	t.Run("bank transfer journey", func(t *testing.T) {
		t.Parallel()
		var result *jp02Journey
		defer func() { outcomes <- result }()
		result = jp02RunMainJourney(t)
	})
	t.Run("same statement as MT940", func(t *testing.T) {
		t.Parallel()
		fresh := jp02RunMT940Journey(t)
		main := <-outcomes
		if main == nil {
			t.Fatal("bank transfer journey did not complete")
		}
		jp02AssertMT940Matches(t, main, fresh)
	})
}

func jp02RunMainJourney(t *testing.T) *jp02Journey {
	t.Helper()
	j := jp02StartJourney(t, jp02MainLabel, nil, true)
	j.loadFirstStatement()
	j.matchAndHoldLedgerAnswer()
	j.readAndVerifyReceipt()
	j.assertOwnerNotice()
	j.assertReceiptCopiesAndRefusal()
	j.loadSecondStatement()
	j.assertReplays()
	j.assertLedgerCheck()
	j.assertStoredReceiptTamper()
	return j
}

func jp02StartJourney(t *testing.T, label string, adjust func(*countrypack.Pack),
	secondOrder bool) *jp02Journey {
	t.Helper()
	a := startPaymentsApp(t, label, adjust)
	setup := jp02SetupT1(t, a, secondOrder)
	j := &jp02Journey{
		t: t, a: a, setup: setup,
		firstCSV:      jp02CSVStatement(jp02FirstCSVSpec(setup.firstOrder.Reference)),
		noticesBefore: jp02NoticeIDSet(jp02OwnerNotices(t, a)),
	}
	return j
}

func jp02FirstCSVSpec(orderReference string) jp02CSVSpec {
	return jp02CSVSpec{
		Sequence: 1, StatementOn: jp02ValueDay,
		Opening: jp02ZeroAmount, Closing: jp02Amount,
		Line: jp02CSVLine{
			Entry: jp02FirstEntry, ValueOn: jp02ValueDay, Amount: jp02Amount,
			Text: jp02FirstText, Reference: orderReference,
		},
	}
}

func jp02SecondCSVSpec(orderReference string) jp02CSVSpec {
	return jp02CSVSpec{
		Sequence: 2, StatementOn: jp02ValueDay,
		Opening: jp02Amount, Closing: jp02ClosingWithSecond,
		Line: jp02CSVLine{
			Entry: jp02SecondEntry, ValueOn: jp02ValueDay, Amount: jp02PartialAmount,
			Text: jp02SecondTextPrefix + jp02SpacedReference(orderReference),
		},
	}
}

func jp02CSVStatement(spec jp02CSVSpec) []byte {
	return []byte(fmt.Sprintf(
		"sequence_no,statement_on,opening_balance,closing_balance\n%d,%s,%s,%s\n"+
			"entry_reference,value_on,amount,reference_text,reference\n%s,%s,%s,%s,%s\n",
		spec.Sequence, spec.StatementOn, spec.Opening, spec.Closing,
		spec.Line.Entry, spec.Line.ValueOn, spec.Line.Amount, spec.Line.Text, spec.Line.Reference))
}

func jp02SpacedReference(reference string) string {
	var out strings.Builder
	for index := 0; index < len(reference); index += 4 {
		if index > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(reference[index:min(index+4, len(reference))])
	}
	return out.String()
}

func jp02SetupT1(t *testing.T, a *app, secondOrder bool) *jp02Setup {
	t.Helper()
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{Kind: "organisation", Profile: taxVoluntaryProfile()})
	paymentFamilyDrain(t, a)
	vat := activateVAT(t, a, fx, testTokenApplicant1, testTokenCheckerA)
	fx.VAT = vat
	paymentFamilyDrain(t, a)
	income := jp02ActiveType(t, a, fx.TIN, "income_tax")
	if fx.Application.TaxpayerRef == "" {
		t.Fatal("registered company has no taxpayer reference")
	}
	setup := &jp02Setup{
		a: a, fx: fx, vatRef: vat.Reference, incomeRef: income.Reference,
		taxpayerRef:   fx.Application.TaxpayerRef,
		vatAccount:    jp02RegistrationAccount(t, a, vat.Reference),
		incomeAccount: jp02RegistrationAccount(t, a, income.Reference),
	}
	clk := newFilingClock(t, a)
	clk.atLocal(jp02FirstFilingDay, "09:00:00")
	clk.runDailyWork()
	firstObligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	setup.firstOrder = jp02FileReturnAndOrder(t, a, setup.vatAccount, firstObligation)
	if secondOrder {
		clk.atLocal(jp02SecondFilingDay, "09:00:00")
		clk.runDailyWork()
		secondObligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
		if secondObligation.Reference == firstObligation.Reference {
			t.Fatalf("second filing obligation = first %s", firstObligation.Reference)
		}
		setup.secondOrder = jp02FileReturnAndOrder(t, a, setup.vatAccount, secondObligation)
	}
	clk.atLocal(jp02ValueDay, "09:00:00")
	return setup
}

func jp02ActiveType(t *testing.T, a *app, tin, taxType string) typeRegistration {
	t.Helper()
	regs := jp02Get[[]typeRegistration](t, a, "read tax types",
		"/api/v1/taxpayers/"+url.PathEscape(tin)+"/tax-types", testTokenApplicant1)
	for _, reg := range regs {
		if reg.Type == taxType && reg.State == "active" && reg.Reference != "" {
			return reg
		}
	}
	t.Fatalf("taxpayer %s has no active %s registration: %+v", tin, taxType, regs)
	return typeRegistration{}
}

func jp02RegistrationAccount(t *testing.T, a *app, registration string) string {
	t.Helper()
	accounts := jp02Get[[]struct {
		Reference string `json:"account_reference"`
	}](t, a, "read registration accounts",
		jp02Path(accounting.RegistrationAccountsPath, "registration_reference", registration),
		testTokenApplicant1)
	if len(accounts) != 1 || accounts[0].Reference == "" {
		t.Fatalf("registration %s accounts = %+v, want one account", registration, accounts)
	}
	return accounts[0].Reference
}

func jp02FileReturnAndOrder(t *testing.T, a *app, account string,
	obligation filing.ObligationView) paymentsmodule.PaymentOrder {
	t.Helper()
	opened := filingOpenReturn(t, a, testTokenApplicant1, obligation.Reference)
	saved := journeyCall(t, a, "save 1200 VAT return", http.MethodPut,
		"/api/v1/returns/"+opened.Reference+"/draft", testTokenApplicant1,
		`{"revision":1,"fields":`+jp02VATFields+`}`)
	journeyStatus(t, "save 1200 VAT return", saved, http.StatusOK)
	submitted := a.filingSubmitCall(t, "submit 1200 VAT return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", testTokenApplicant1,
		jp02SubmissionBody, "jp02-return-"+opened.Reference)
	journeyStatus(t, "submit 1200 VAT return", submitted, http.StatusCreated)
	paymentFamilyDrain(t, a)
	order := jp02OrderForObligation(t, a, account, obligation)
	if order.State != paymentsmodule.PaymentOrderStateIssued || order.Amount != jp02Amount ||
		order.OpenByComponent[jp02Component] != jp02Amount {
		t.Fatalf("issued order for %s = %+v, want issued 1200.00 open", obligation.Reference, order)
	}
	return order
}

func jp02OrderForObligation(t *testing.T, a *app, account string,
	obligation filing.ObligationView) paymentsmodule.PaymentOrder {
	t.Helper()
	liabilities := jp02Get[[]jp02Liability](t, a, "read account liabilities",
		jp02Path(accounting.AccountLiabilitiesPath, "account", account), cast.LedgerMaker.Token)
	liability := ""
	for _, item := range liabilities {
		if item.PeriodStart == obligation.PeriodStart && item.PeriodEnd == obligation.PeriodEnd {
			liability = item.LiabilityReference
		}
	}
	if liability == "" {
		t.Fatalf("liabilities %+v have none for period %s to %s",
			liabilities, obligation.PeriodStart, obligation.PeriodEnd)
	}
	for _, order := range jp02AccountOrders(t, a, account) {
		if order.LiabilityReference == liability {
			return order
		}
	}
	t.Fatalf("account %s has no order for liability %s", account, liability)
	return paymentsmodule.PaymentOrder{}
}

func jp02AccountOrders(t *testing.T, a *app, account string) []paymentsmodule.PaymentOrder {
	t.Helper()
	return jp02Get[[]paymentsmodule.PaymentOrder](t, a, "list payment orders",
		jp02Path(paymentsmodule.AccountPaymentOrdersPath, "account", account),
		cast.PaymentsOfficer.Token)
}

func jp02Get[T any](t *testing.T, a *app, step, path, token string) T {
	t.Helper()
	return journeyDecodeResponse[T](t, step,
		journeyCall(t, a, step, http.MethodGet, path, token, ""), http.StatusOK)
}

func jp02Path(pattern, placeholder, value string) string {
	return strings.Replace(pattern, "{"+placeholder+"}", url.PathEscape(value), 1)
}

func (j *jp02Journey) loadFirstStatement() {
	j.t.Helper()
	statement := loadBankFile(j.t, j.a, cast.TreasuryOfficer.Token, bankFileAccount, j.firstCSV)
	if len(statement.Lines) != 1 {
		j.t.Fatalf("first statement lines = %+v, want one", statement.Lines)
	}
	line := statement.Lines[0]
	if line.EntryReference != jp02FirstEntry || line.ValueOn != jp02ValueDay ||
		line.Amount != jp02Amount || line.CreditorReference != j.setup.firstOrder.Reference {
		j.t.Fatalf("first statement line = %+v", line)
	}
	j.firstStatement = statement
}

func (j *jp02Journey) getPayment() paymentsmodule.Payment {
	j.t.Helper()
	return jp02Get[paymentsmodule.Payment](j.t, j.a, "read payment",
		jp02Path(paymentsmodule.PaymentPath, "payment", j.paymentRef), cast.PaymentsOfficer.Token)
}

func (j *jp02Journey) getOrder(order paymentsmodule.PaymentOrder) paymentsmodule.PaymentOrder {
	j.t.Helper()
	return jp02Get[paymentsmodule.PaymentOrder](j.t, j.a, "read payment order",
		jp02Path(paymentsmodule.PaymentOrderPath, "order", order.Reference), cast.PaymentsOfficer.Token)
}

func (j *jp02Journey) matchAndHoldLedgerAnswer() {
	j.t.Helper()
	j.a.dispatchPass(j.t)
	j.paymentRef = jp02PaymentReferenceFromInstructions(j.t, j.a)
	payment := j.getPayment()
	if payment.State != paymentsmodule.PaymentStateCleared || payment.ValueOn != jp02ValueDay ||
		payment.Amount != jp02Amount || payment.Channel != jp02Channel ||
		payment.EntryReference != jp02FirstEntry ||
		payment.PaymentReference != j.setup.firstOrder.Reference ||
		len(payment.Parts) != 1 || payment.Parts[0].Amount != jp02Amount {
		j.t.Fatalf("cleared payment = %+v", payment)
	}
	j.payment = payment
	j.a.dispatchPass(j.t)
	if got := jp02LedgerReceipts(j.t, j.a, j.setup.vatAccount); len(got) != 1 ||
		got[0].PaymentReference != j.paymentRef+"-1" || got[0].ValueOn != jp02ValueDay ||
		got[0].Amount != jp02Amount {
		j.t.Fatalf("ledger receipts while answer held = %+v", got)
	}
	notReady := journeyCall(j.t, j.a, "ask receipt before ledger answer", http.MethodGet,
		jp02Path(paymentsmodule.PaymentReceiptPath, "receipt", j.paymentRef),
		cast.PaymentsOfficer.Token, "")
	journeyConflict(j.t, "ask receipt before ledger answer", notReady, "/receipt", jp02ReceiptNotReady)
	j.a.dispatchPass(j.t)
	order := j.getOrder(j.setup.firstOrder)
	if order.State != paymentsmodule.PaymentOrderStatePaid || order.OpenByComponent[jp02Component] != jp02ZeroAmount {
		j.t.Fatalf("paid order = %+v", order)
	}
}

func jp02PaymentReferenceFromInstructions(t *testing.T, a *app) string {
	t.Helper()
	instructions := jp02Get[[]paymentsmodule.Instruction](t, a, "list payment instructions",
		paymentsmodule.InstructionsPath, cast.PaymentsOfficer.Token)
	for _, instruction := range instructions {
		if instruction.Message != paymentsmodule.ActionPaymentCleared {
			continue
		}
		reference, ok := strings.CutSuffix(instruction.Reference, "-1")
		if ok && reference != "" {
			return reference
		}
	}
	t.Fatalf("no payment_cleared instruction with an evidence reference: %+v", instructions)
	return ""
}

func (j *jp02Journey) readAndVerifyReceipt() {
	j.t.Helper()
	receipt := jp02Get[paymentsmodule.PaymentReceiptView](j.t, j.a, "read payment receipt",
		jp02Path(paymentsmodule.PaymentReceiptPath, "receipt", j.paymentRef),
		cast.PaymentsOfficer.Token)
	jp02AssertReceipt(j.t, receipt, j.setup.firstOrder, j.paymentRef)
	j.receipt = receipt
	jp02AssertReceiptVerification(j.t, j.a, receipt, j.setup.firstOrder.Reference)
}

func jp02AssertReceipt(t *testing.T, receipt paymentsmodule.PaymentReceiptView,
	order paymentsmodule.PaymentOrder, paymentRef string) {
	t.Helper()
	if receipt.Number == "" || receipt.PaymentReference != paymentRef ||
		receipt.ReferenceNumber != order.Reference || receipt.Channel != jp02Channel ||
		receipt.ValueDate != jp02ValueDay || receipt.Amount != jp02Amount ||
		receipt.Currency != order.Currency || !receipt.Allocated ||
		len(receipt.Allocations) != 1 ||
		receipt.Allocations[0] != (paymentsmodule.PaymentReceiptAllocation{
			LiabilityReference: order.LiabilityReference, Component: jp02Component, Amount: jp02Amount,
		}) || receipt.State != paymentsmodule.PaymentStateCleared || len(receipt.Copies) != 0 {
		t.Fatalf("payment receipt = %+v", receipt)
	}
}

func jp02AssertReceiptVerification(t *testing.T, a *app,
	receipt paymentsmodule.PaymentReceiptView, orderReference string) {
	t.Helper()
	path := jp02Path(paymentsmodule.PaymentReceiptVerificationPath, "receipt", receipt.Number)
	verified := jp02Get[paymentsmodule.PaymentReceiptVerification](t, a, "verify payment receipt",
		path+"?document_sha256="+receipt.DocumentSHA256, "")
	if !verified.Valid || !verified.SignatureValid || verified.Status != "valid" ||
		verified.Number != receipt.Number || verified.ReferenceNumber != orderReference ||
		verified.Amount != jp02Amount || verified.ValueDate != jp02ValueDay ||
		verified.DocumentSHA256 != receipt.DocumentSHA256 || verified.Allocated == nil ||
		!*verified.Allocated || len(verified.Allocations) != 1 ||
		verified.Allocations[0] != receipt.Allocations[0] {
		t.Fatalf("receipt verification = %+v", verified)
	}
}

func (j *jp02Journey) assertOwnerNotice() {
	j.t.Helper()
	paymentFamilyDrain(j.t, j.a)
	after := jp02OwnerNotices(j.t, j.a)
	added := jp02AddedNotice(j.noticesBefore, after)
	if len(added) != 1 {
		j.t.Fatalf("owner notices added for receipt = %+v, want one", added)
	}
	for _, notice := range after {
		if notice.ID == added[0] {
			if notice.Channel != "email" || notice.State != "sent" {
				j.t.Fatalf("payment_receipted owner notice = %+v, want one sent email", notice)
			}
			return
		}
	}
	j.t.Fatalf("new owner notice %d disappeared from %+v", added[0], after)
}

func jp02OwnerNotices(t *testing.T, a *app) []jp02OwnerNotice {
	t.Helper()
	return jp02Get[[]jp02OwnerNotice](t, a, "list owner notices",
		"/api/v1/owner-notices", jp02SupervisorToken)
}

func jp02NoticeIDSet(notices []jp02OwnerNotice) map[int64]bool {
	set := make(map[int64]bool, len(notices))
	for _, notice := range notices {
		set[notice.ID] = true
	}
	return set
}

func jp02AddedNotice(before map[int64]bool, after []jp02OwnerNotice) []int64 {
	var added []int64
	for _, notice := range after {
		if !before[notice.ID] {
			added = append(added, notice.ID)
		}
	}
	return added
}

func (j *jp02Journey) assertReceiptCopiesAndRefusal() {
	j.t.Helper()
	copiesPath := jp02Path(paymentsmodule.PaymentReceiptCopiesPath, "receipt", j.receipt.Number)
	first := jp02IssueCopy(j.t, j.a, copiesPath, jp02CopyReasonOne)
	second := jp02IssueCopy(j.t, j.a, copiesPath, jp02CopyReasonTwo)
	jp02AssertCopy(j.t, first, j.receipt.Number, 1, jp02CopyReasonOne, j.a.clock.Now().UTC())
	jp02AssertCopy(j.t, second, j.receipt.Number, 2, jp02CopyReasonTwo, j.a.clock.Now().UTC())
	refused := journeyCall(j.t, j.a, "issue copy without reason", http.MethodPost,
		copiesPath, cast.PaymentsOfficer.Token, "{}")
	journeyRequireProblemIssue(j.t, "issue copy without reason", refused,
		http.StatusUnprocessableEntity, jp02ReasonPointer, jp02ReasonRequired)
	after := jp02Get[paymentsmodule.PaymentReceiptView](j.t, j.a, "read receipt copies",
		jp02Path(paymentsmodule.PaymentReceiptPath, "receipt", j.receipt.Number),
		cast.PaymentsOfficer.Token)
	if len(after.Copies) != 2 || after.Copies[0] != first || after.Copies[1] != second {
		j.t.Fatalf("receipt copies = %+v, want %+v then %+v", after.Copies, first, second)
	}
	beforeOriginal := j.receipt
	beforeOriginal.Copies = nil
	afterOriginal := after
	afterOriginal.Copies = nil
	if !reflect.DeepEqual(beforeOriginal, afterOriginal) {
		j.t.Fatalf("original receipt changed: before=%+v after=%+v", beforeOriginal, afterOriginal)
	}
}

func jp02IssueCopy(t *testing.T, a *app, path, reason string) paymentsmodule.PaymentReceiptCopyView {
	t.Helper()
	resp := journeyCall(t, a, "issue receipt copy "+reason, http.MethodPost, path,
		cast.PaymentsOfficer.Token, journeyBody(t, "issue receipt copy", map[string]any{"reason": reason}))
	return journeyDecodeResponse[paymentsmodule.PaymentReceiptCopyView](t, "issue receipt copy", resp, http.StatusOK)
}

func jp02AssertCopy(t *testing.T, copyView paymentsmodule.PaymentReceiptCopyView, receipt string,
	number int, reason string, issuedAt time.Time) {
	t.Helper()
	if copyView.ReceiptNumber != receipt || !copyView.Copy || copyView.CopyNumber != number ||
		copyView.Reason != reason || copyView.Actor != "principal-"+cast.PaymentsOfficer.Token ||
		!copyView.IssuedAt.Equal(issuedAt) {
		t.Fatalf("receipt copy = %+v", copyView)
	}
}

func (j *jp02Journey) loadSecondStatement() {
	j.t.Helper()
	statement := loadBankFile(j.t, j.a, cast.TreasuryOfficer.Token, bankFileAccount,
		jp02CSVStatement(jp02SecondCSVSpec(j.setup.secondOrder.Reference)))
	line := statement.Lines[0]
	if len(statement.Lines) != 1 || line.EntryReference != jp02SecondEntry ||
		line.CreditorReference != "" || line.ReferenceText != jp02SecondTextPrefix+
		jp02SpacedReference(j.setup.secondOrder.Reference) {
		j.t.Fatalf("second statement = %+v", statement)
	}
	j.secondStatement = statement
	paymentFamilyDrain(j.t, j.a)
	order := j.getOrder(j.setup.secondOrder)
	if order.State != paymentsmodule.PaymentOrderStatePartPaid || order.Amount != jp02OpenAmount ||
		order.OpenByComponent[jp02Component] != jp02OpenAmount {
		j.t.Fatalf("part paid order = %+v, want part_paid 800.00 open", order)
	}
}

func (j *jp02Journey) assertReplays() {
	j.t.Helper()
	before := j.replayState()
	refused := uploadBankFile(j.t, j.a, cast.TreasuryOfficer.Token, bankFileAccount, j.firstCSV, http.StatusConflict)
	journeyConflict(j.t, "reload first statement", refused, "/file", jp02AlreadyLoaded)
	if after := j.replayState(); after != before {
		j.t.Fatalf("reload changed state: before=%+v after=%+v", before, after)
	}
	if err := j.a.services.PaymentsJobs.RunEvent(j.t.Context(),
		paymentsmodule.BankStatementLoadedEventType, j.a.clock.Now().UTC()); err != nil {
		j.t.Fatalf("rerun bank line matching: %v", err)
	}
	paymentFamilyDrain(j.t, j.a)
	if after := j.replayState(); after != before {
		j.t.Fatalf("job rerun changed state: before=%+v after=%+v", before, after)
	}
}

func (j *jp02Journey) replayState() jp02ReplayState {
	j.t.Helper()
	instructions := jp02Get[[]paymentsmodule.Instruction](j.t, j.a, "replay instructions",
		paymentsmodule.InstructionsPath, cast.PaymentsOfficer.Token)
	receipts := jp02LedgerReceipts(j.t, j.a, j.setup.vatAccount)
	statement := jp02Get[accounting.BankStatement](j.t, j.a, "replay statement",
		jp02Path(accounting.BankStatementPath, "statement", j.firstStatement.Reference),
		cast.TreasuryOfficer.Token)
	receipt := jp02Get[paymentsmodule.PaymentReceiptView](j.t, j.a, "replay receipt",
		jp02Path(paymentsmodule.PaymentReceiptPath, "receipt", j.receipt.Number),
		cast.PaymentsOfficer.Token)
	return jp02ReplayState{
		Instructions:  len(instructions),
		LedgerReceipt: len(receipts),
		Notices:       len(jp02OwnerNotices(j.t, j.a)),
		StatementLine: len(statement.Lines),
		FirstOrder:    jp02OrderSummary(j.getOrder(j.setup.firstOrder)),
		SecondOrder:   jp02OrderSummary(j.getOrder(j.setup.secondOrder)),
		Receipt: fmt.Sprintf("%s|%s|%s|%d", receipt.Number, receipt.DocumentSHA256,
			receipt.Serial, len(receipt.Copies)),
	}
}

func jp02OrderSummary(order paymentsmodule.PaymentOrder) string {
	return fmt.Sprintf("%s|%s|%s", order.State, order.Amount, order.OpenByComponent[jp02Component])
}

func jp02LedgerReceipts(t *testing.T, a *app, account string) []accounting.ReceiptSummary {
	t.Helper()
	return jp02Get[[]accounting.ReceiptSummary](t, a, "read ledger receipts",
		jp02Path(accounting.AccountReceiptsPath, "account", account), cast.LedgerMaker.Token)
}

func (j *jp02Journey) assertLedgerCheck() {
	j.t.Helper()
	jp02AssertFirstLiabilitySettled(j.t, j.a, j.setup.firstOrder)
	j.ledgerReceipt = jp02AssertLedgerReceipt(j.t, j.a, j)
	j.cashLine = jp02AssertReceiptCashLine(j.t, j.a, j)
	jp02AssertReceiptJournal(j.t, j.a, j)
	jp02AssertStatementMatched(j.t, j.a, j.firstStatement, j.cashLine.Reference, jp02FirstEntry)
	jp02AssertStatementMatched(j.t, j.a, j.secondStatement, "", jp02SecondEntry)
	queue := jp02Get[[]paymentsmodule.UnmatchedBankLine](j.t, j.a, "unmatched bank lines",
		paymentsmodule.UnmatchedBankLinesPath, cast.LedgerMaker.Token)
	if len(queue) != 0 {
		j.t.Fatalf("unmatched bank lines left for an officer = %+v", queue)
	}
	jp02AssertLedgerMatchesPayments(j.t, j.a, j)
}

func jp02AssertFirstLiabilitySettled(t *testing.T, a *app, order paymentsmodule.PaymentOrder) {
	t.Helper()
	liability := jp02Get[jp02Liability](t, a, "read first liability",
		jp02Path(accounting.LiabilityPath, "liability", order.LiabilityReference),
		cast.LedgerMaker.Token)
	if liability.Settlement != "settled" || liability.Assessed != jp02Amount ||
		liability.Cleared != jp02Amount || liability.Open != jp02ZeroAmount {
		t.Fatalf("first liability = %+v, want settled 1200.00", liability)
	}
}

func jp02AssertLedgerReceipt(t *testing.T, a *app, j *jp02Journey) accounting.ReceiptDetail {
	t.Helper()
	var summary *accounting.ReceiptSummary
	for _, item := range jp02LedgerReceipts(t, a, j.setup.vatAccount) {
		if item.Amount == jp02Amount {
			itemCopy := item
			summary = &itemCopy
		}
	}
	if summary == nil || summary.PaymentReference != j.paymentRef+"-1" ||
		summary.ValueOn != jp02ValueDay || summary.Channel != jp02Channel ||
		summary.BankAccount != bankFileAccount || summary.State != "applied" {
		t.Fatalf("ledger receipt summary = %+v", summary)
	}
	detail := jp02Get[accounting.ReceiptDetail](t, a, "read ledger receipt",
		jp02Path(accounting.ReceiptPath, "receipt", summary.ReceiptReference),
		cast.LedgerMaker.Token)
	if detail.ValueOn != jp02ValueDay || detail.Amount != jp02Amount ||
		detail.Allocated != jp02Amount || detail.Unspent != jp02ZeroAmount ||
		detail.PayerText != j.setup.firstOrder.Reference || len(detail.Allocations) != 1 ||
		detail.Allocations[0].LiabilityReference != j.setup.firstOrder.LiabilityReference ||
		detail.Allocations[0].Component != jp02Component ||
		detail.Allocations[0].Amount != jp02Amount ||
		detail.Allocations[0].JournalReference == "" {
		t.Fatalf("ledger receipt = %+v", detail)
	}
	return detail
}

func jp02AssertReceiptCashLine(t *testing.T, a *app, j *jp02Journey) jp02CashLine {
	t.Helper()
	journal := strings.Replace(accounting.CashJournalPath, "{bank_account}", bankFileAccount, 1)
	cash := jp02Get[jp02CashJournal](t, a, "read collections cash journal", journal, cast.LedgerMaker.Token)
	for _, line := range cash.Lines {
		if line.Journal == j.ledgerReceipt.Allocations[0].JournalReference &&
			line.Side == "debit" && line.Amount == jp02Amount {
			if line.BankReference != jp02FirstEntry {
				t.Fatalf("receipt cash line bank reference = %q, want %q", line.BankReference, jp02FirstEntry)
			}
			return line
		}
	}
	t.Fatalf("cash journal has no receipt cash line: %+v", cash.Lines)
	return jp02CashLine{}
}

func jp02AssertReceiptJournal(t *testing.T, a *app, j *jp02Journey) {
	t.Helper()
	journalRef := j.ledgerReceipt.Allocations[0].JournalReference
	journal := jp02Get[jp02Journal](t, a, "read receipt journal",
		jp02Path(accounting.JournalPath, "journal_reference", journalRef), cast.LedgerMaker.Token)
	if journal.Reference != journalRef || len(journal.Entries) == 0 {
		t.Fatalf("receipt journal = %+v", journal)
	}
	for _, entry := range journal.Entries {
		for _, line := range entry.Lines {
			if line.Liability == j.setup.firstOrder.LiabilityReference &&
				line.Component == jp02Component && line.Amount == jp02Amount &&
				line.Account == j.setup.vatAccount && entry.EffectiveOn == jp02ValueDay {
				return
			}
		}
	}
	t.Fatalf("receipt journal %s has no allocation line: %+v", journalRef, journal.Entries)
}

func jp02AssertStatementMatched(t *testing.T, a *app, statement accounting.BankStatement,
	cashLine, entryReference string) {
	t.Helper()
	read := jp02Get[accounting.BankStatement](t, a, "read matched statement",
		jp02Path(accounting.BankStatementPath, "statement", statement.Reference),
		cast.TreasuryOfficer.Token)
	if len(read.Lines) != 1 || read.Lines[0].EntryReference != entryReference ||
		read.Lines[0].State != "matched" || len(read.Lines[0].LedgerLines) != 1 {
		t.Fatalf("matched statement = %+v", read)
	}
	if cashLine != "" && read.Lines[0].LedgerLines[0] != cashLine {
		t.Fatalf("statement ledger lines = %v, want receipt cash line %s", read.Lines[0].LedgerLines, cashLine)
	}
}

func jp02AssertLedgerMatchesPayments(t *testing.T, a *app, j *jp02Journey) {
	t.Helper()
	payment := j.getPayment()
	j.payment = payment
	if payment.State != paymentsmodule.PaymentStateCleared || payment.ValueOn != jp02ValueDay ||
		payment.Amount != jp02Amount || payment.EntryReference != jp02FirstEntry ||
		len(payment.Parts) != 1 || payment.Parts[0].State != paymentsmodule.PaymentPartStateAllocated ||
		payment.Parts[0].AccountReference != j.setup.vatAccount ||
		payment.Parts[0].JournalReference != j.ledgerReceipt.Allocations[0].JournalReference ||
		len(payment.Parts[0].Allocations) != 1 ||
		payment.Parts[0].Allocations[0].LiabilityReference != j.setup.firstOrder.LiabilityReference ||
		payment.Parts[0].Allocations[0].Amount != jp02Amount {
		t.Fatalf("payment compared with ledger = %+v", payment)
	}
	balance := jp02Get[accounting.ConsolidatedBalance](t, a, "read taxpayer balance",
		jp02Path(accounting.AccountBalancePath, "taxpayer_reference", j.setup.taxpayerRef),
		cast.LedgerMaker.Token)
	if balance.Balance != jp02OpenAmount || balance.CollectableArrears != jp02OpenAmount {
		t.Fatalf("taxpayer balance = %+v, want 800.00 open", balance)
	}
	found := false
	for _, account := range balance.Accounts {
		if account.Reference != j.setup.vatAccount {
			continue
		}
		found = true
		if account.Kind != "debit" || account.Amount != jp02OpenAmount {
			t.Fatalf("VAT ledger account = %+v, want debit 800.00", account)
		}
	}
	if !found {
		t.Fatalf("balance names no VAT account: %+v", balance.Accounts)
	}
	first, second := j.getOrder(j.setup.firstOrder), j.getOrder(j.setup.secondOrder)
	if jp02OrderSummary(first) != "paid|0.00|0.00" ||
		jp02OrderSummary(second) != "part_paid|800.00|800.00" {
		t.Fatalf("payments orders = first %+v second %+v", first, second)
	}
}

func jp02RunMT940Journey(t *testing.T) *jp02Journey {
	t.Helper()
	fresh := jp02StartJourney(t, jp02MT940Label, jp02MT940Pack, false)
	file := jp02MT940Statement(t, fresh.setup.firstOrder.Reference)
	statement := loadBankFile(t, fresh.a, cast.TreasuryOfficer.Token, bankFileAccount, file)
	paymentFamilyDrain(t, fresh.a)
	fresh.paymentRef = jp02PaymentReferenceFromInstructions(t, fresh.a)
	fresh.payment = fresh.getPayment()
	fresh.receipt = jp02Get[paymentsmodule.PaymentReceiptView](t, fresh.a, "read MT940 receipt",
		jp02Path(paymentsmodule.PaymentReceiptPath, "receipt", fresh.paymentRef),
		cast.PaymentsOfficer.Token)
	jp02AssertReceipt(t, fresh.receipt, fresh.setup.firstOrder, fresh.paymentRef)
	if len(statement.Lines) != 1 || statement.Lines[0].ValueOn != jp02ValueDay ||
		statement.Lines[0].Amount != jp02Amount ||
		statement.Lines[0].CreditorReference != fresh.setup.firstOrder.Reference {
		t.Fatalf("MT940 statement = %+v", statement)
	}
	return fresh
}

func jp02AssertMT940Matches(t *testing.T, main, fresh *jp02Journey) {
	t.Helper()
	jp02AssertSameClearedPayment(t, main.payment, fresh.payment, main.setup.firstOrder, fresh.setup.firstOrder)
	jp02AssertSameReceipt(t, main.receipt, fresh.receipt)
}

func jp02MT940Pack(pack *countrypack.Pack) {
	for index := range pack.Accounting.BankAccounts {
		if pack.Accounting.BankAccounts[index].Code == bankFileAccount {
			pack.Accounting.BankAccounts[index].StatementFormat = bankfile.FormatMT940
		}
	}
}

func jp02MT940Statement(t *testing.T, orderReference string) []byte {
	t.Helper()
	day := jp02ValueDayTime(t)
	valueDate, entryDate := day.Format("060102"), day.Format("0102")
	openingDate := day.AddDate(0, 0, -1).Format("060102")
	return []byte(fmt.Sprintf(
		":20:JP2-MT940\n:25:%s\n:28C:1/1\n:60F:C%sEXA0,00\n"+
			":61:%s%sC1200,00NMSC%s//%s\n:86:/REMI/%s/CDTRREF/%s/\n"+
			":62F:C%sEXA1200,00\n-\n",
		bankFileIBAN, openingDate, valueDate, entryDate, jp02FirstEntry, jp02FirstEntry,
		jp02FirstText, orderReference, valueDate))
}

func jp02ValueDayTime(t *testing.T) time.Time {
	t.Helper()
	day, err := time.Parse(time.DateOnly, jp02ValueDay)
	if err != nil {
		t.Fatalf("parse JP02 value day: %v", err)
	}
	return day
}

func jp02AssertSameClearedPayment(t *testing.T, main, fresh paymentsmodule.Payment,
	mainOrder, freshOrder paymentsmodule.PaymentOrder) {
	t.Helper()
	if main.State != fresh.State || main.State != paymentsmodule.PaymentStateCleared ||
		main.Channel != fresh.Channel || main.BankAccount != fresh.BankAccount ||
		main.ValueOn != fresh.ValueOn || main.ValueOn != jp02ValueDay ||
		main.Amount != fresh.Amount || main.Amount != jp02Amount ||
		main.Currency != fresh.Currency || main.EntryReference != fresh.EntryReference ||
		main.EntryReference != jp02FirstEntry || main.PayerReference != fresh.PayerReference ||
		main.PaymentReference != mainOrder.Reference ||
		fresh.PaymentReference != freshOrder.Reference ||
		len(main.Parts) != 1 || len(fresh.Parts) != 1 ||
		main.Parts[0].Amount != fresh.Parts[0].Amount || main.Parts[0].Amount != jp02Amount ||
		main.Parts[0].State != fresh.Parts[0].State ||
		!reflect.DeepEqual(main.Parts[0].Allocations, fresh.Parts[0].Allocations) {
		t.Fatalf("cleared payments differ: main=%+v fresh=%+v", main, fresh)
	}
}

func jp02AssertSameReceipt(t *testing.T, main, fresh paymentsmodule.PaymentReceiptView) {
	t.Helper()
	if main.Number != fresh.Number || main.ReferenceNumber != fresh.ReferenceNumber ||
		main.Channel != fresh.Channel || main.ValueDate != fresh.ValueDate ||
		main.Amount != fresh.Amount || main.Currency != fresh.Currency ||
		main.Allocated != fresh.Allocated || main.State != fresh.State ||
		!reflect.DeepEqual(main.Allocations, fresh.Allocations) {
		t.Fatalf("receipt figures differ: main=%+v fresh=%+v", main, fresh)
	}
}

func (j *jp02Journey) assertStoredReceiptTamper() {
	j.t.Helper()
	admin, err := store.New(j.t.Context(), j.a.dbURL,
		store.WithSchema(paymentsmodule.Schema), store.WithoutRuntimeRole())
	if err != nil {
		j.t.Fatalf("open payments admin store: %v", err)
	}
	j.t.Cleanup(admin.Close)
	if _, err := admin.Exec(j.t.Context(),
		`UPDATE payments.receipt SET amount_minor = amount_minor + 1 WHERE number = $1`,
		j.receipt.Number); err != nil {
		j.t.Fatalf("tamper stored receipt: %v", err)
	}
	path := jp02Path(paymentsmodule.PaymentReceiptVerificationPath, "receipt", j.receipt.Number)
	altered := jp02Get[paymentsmodule.PaymentReceiptVerification](j.t, j.a,
		"verify tampered receipt", path, "")
	if altered.Valid || altered.SignatureValid || altered.Number != "" || altered.Amount != "" {
		j.t.Fatalf("tampered stored receipt verified: %+v", altered)
	}
}
