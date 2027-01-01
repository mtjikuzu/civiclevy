package e2e

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	simulatedpayments "github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

const (
	jp16SimLabel = "paymentsjp16sim"
	jp16ModLabel = "paymentsjp16mod"
	jp16Day      = "2026-12-15"
	jp16DueDay   = "2027-01-20"
	jp16Channel  = "bank_transfer"
	jp16Bank     = "collections"

	jp16OldOne                  = "300.00"
	jp16OldTwo                  = "200.00"
	jp16OldThree                = "100.00"
	jp16Exact                   = "120.00"
	jp16PartLiability           = "120.25"
	jp16PartPayment             = "100.00"
	jp16IncomeLiability         = "100.00"
	jp16TwoTaxVAT               = "20.25"
	jp16TwoTaxIncome            = "79.75"
	jp16TwoTaxTotal             = "100.00"
	jp16OverPayment             = "60.00"
	jp16OverAccount             = "39.75"
	jp16OverTotal               = "60.00"
	jp16AdvanceAmount           = "50.00"
	jp16AdvanceStart            = "2027-01-01"
	jp16AdvanceEnd              = "2027-02-01"
	jp16NoAccountAmount         = "10.00"
	jp16NoAccountEntry          = "JP16-NO-ACCOUNT"
	jp16NoAccountPayer          = "JP16-NO-ACCOUNT"
	jp16DeregAmount             = "1500.00"
	jp16DeregSupport            = "CESS-JP16-PAID"
	jp16ProblemClass            = "unclaimed"
	jp16ProblemSource           = "authority"
	jp16SimulatedApprovedRef    = "REF-JP16-UNRELATED"
	jp16SimulatedApprovedAmount = "1.00"
	jp16ProblemMessageKey       = "jp16-problem-message"
	jp16RefundCreditMinor       = -5000000
	jp16RefundKey               = "jp16-refund-reservation"
	jp16PaidFamily              = "clearing"
	jp16RefundFamily            = "refund"
)

type jp16Taxpayer struct {
	party         *a1sParty
	income        *a1sRegistration
	vatAccount    string
	incomeAccount string
}

type jp16App struct {
	app         *app
	taxpayer    jp16Taxpayer
	statementNo int
	opening     int64
}

type jp16Snapshot struct {
	Receipts    string
	Allocations string
	Balances    string
	Credits     string
	Suspense    string
}

type jp16Liability struct {
	LiabilityReference string `json:"liability_reference"`
	Settlement         string `json:"settlement"`
	Open               string `json:"open"`
}

type jp16Suspense struct {
	Amount    string `json:"amount"`
	Currency  string `json:"currency"`
	ValueOn   string `json:"value_on"`
	PayerText string `json:"payer_text"`
	State     string `json:"state"`
	Revision  int    `json:"revision"`
	Reason    string `json:"reason"`
}

func TestJP16TakeOverPaymentAndRefundFamiliesWithWorkInFlight(t *testing.T) {
	t.Parallel()
	sim := jp16Start(t, jp16SimLabel)
	mod := jp16Start(t, jp16ModLabel)

	jp16PostParityLiabilities(t, sim, mod)
	jp16Parity(t, sim, mod)
	jp16GuardCheckRace(t, sim)
	modIDs := jp16PostOlderLiabilities(t, mod)

	state := jp16WorkInFlightInModule(t, mod)
	jp16PaymentTakeover(t, mod, state, modIDs)
	jp16RefundSwitchAndSettlement(t, mod, state)
	jp16DeregistrationGate(t, mod)
	mod.app.finishDelivery(t)
}

func jp16Start(t *testing.T, label string) *jp16App {
	t.Helper()
	a := startSimulatedPayments(t, label, acceptCamtCollections)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{
		Kind: "organisation", Applicant: cast.Taxpayer.Token, Checker: testTokenCheckerA,
	})
	party := a1sNewParty(t, a, fx, cast.Taxpayer.Token)
	income := a1sActivateType(party, a1sIncomeTax, "income_annual")
	paymentFamilyDrain(t, a)
	for _, family := range jp16Families(t, a) {
		if family.State != paymentsmodule.SenderFamilyStateSimulated || len(family.WorkInFlight) != 0 {
			t.Fatalf("initial sender family = %+v, want simulated without work", family)
		}
	}
	return &jp16App{
		app: a,
		taxpayer: jp16Taxpayer{
			party: party, income: income,
			vatAccount: party.vat.accountRef(), incomeAccount: income.accountRef(),
		},
	}
}

func jp16Post(t *testing.T, a *app, reg *a1sRegistration, label, amount string) {
	t.Helper()
	money, err := a.pack.Money(amount)
	if err != nil || money.MinorUnits() <= 0 {
		t.Fatalf("parse JP16 liability %s: %v", amount, err)
	}
	payload := reg.firstPosting(label, money.MinorUnits(), jp16DueDay)
	payload["return_type"] = label
	a1sApplyHandoff(t, a, payload)
}

type jp16LiabilityIDs struct {
	old     []string
	account string
}

func jp16RegisterOther(t *testing.T, a *app, index int) *a1sParty {
	t.Helper()
	profile := validIndividualProfile()
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "3 North Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	profile["contact"] = map[string]any{
		"email": fmt.Sprintf("other%d@example.test", index), "phone": "+12345679",
	}
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{
		Applicant: cast.Taxpayer.Token, Profile: profile,
	})
	return a1sNewParty(t, a, fx, cast.Taxpayer.Token)
}

func jp16PostOlderLiabilities(t *testing.T, mod *jp16App) jp16LiabilityIDs {
	t.Helper()
	account := mod.taxpayer.incomeAccount
	labels := []string{"jp16_old_one", "jp16_old_two", "jp16_old_three"}
	amounts := []string{jp16OldOne, jp16OldTwo, jp16OldThree}
	for index, label := range labels {
		jp16Post(t, mod.app, mod.taxpayer.income, label, amounts[index])
	}
	paymentFamilyDrain(t, mod.app)
	ids := jp16LiabilityIDs{account: account}
	for _, amount := range amounts {
		ids.old = append(ids.old, jp16OpenLiability(t, mod.app, account, amount))
	}
	return ids
}

func jp16PostParityLiabilities(t *testing.T, sim, mod *jp16App) {
	t.Helper()
	jp16Post(t, sim.app, sim.taxpayer.party.vat, "jp16_exact", jp16Exact)
	jp16Post(t, mod.app, mod.taxpayer.party.vat, "jp16_exact", jp16Exact)
	jp16Post(t, sim.app, sim.taxpayer.party.vat, "jp16_part", jp16PartLiability)
	jp16Post(t, mod.app, mod.taxpayer.party.vat, "jp16_part", jp16PartLiability)
	jp16Post(t, sim.app, sim.taxpayer.income, "jp16_taxes", jp16IncomeLiability)
	jp16Post(t, mod.app, mod.taxpayer.income, "jp16_taxes", jp16IncomeLiability)
	paymentFamilyDrain(t, sim.app)
	paymentFamilyDrain(t, mod.app)
}

func jp16OpenLiability(t *testing.T, a *app, account, open string) string {
	t.Helper()
	path := strings.Replace(accounting.AccountLiabilitiesPath, "{account}", account, 1)
	items := journeyDecodeResponse[[]jp16Liability](t, "account liabilities",
		journeyCall(t, a, "account liabilities", http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	for _, item := range items {
		if item.Open == open && item.Settlement == "open" {
			return item.LiabilityReference
		}
	}
	t.Fatalf("open liability of %s not found on %s: %+v", open, account, items)
	return ""
}

func jp16Orders(t *testing.T, a *app, account string) []paymentsmodule.PaymentOrder {
	t.Helper()
	path := strings.Replace(paymentsmodule.AccountPaymentOrdersPath, "{account}", account, 1)
	return journeyDecodeResponse[[]paymentsmodule.PaymentOrder](t, "account orders",
		journeyCall(t, a, "account orders", http.MethodGet, path, cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
}

func jp16LiabilityOrder(t *testing.T, a *app, account, liability string) string {
	t.Helper()
	for _, order := range jp16Orders(t, a, account) {
		if order.Kind == paymentsmodule.PaymentOrderKindLiability && order.LiabilityReference == liability {
			return order.Reference
		}
	}
	t.Fatalf("no payment order for liability %s on %s", liability, account)
	return ""
}

func jp16CreateComposedOrder(t *testing.T, a *app, key string,
	lines []paymentsmodule.PaymentOrderLineInput,
) paymentsmodule.PaymentOrder {
	t.Helper()
	body := journeyBody(t, "compose order", paymentsmodule.CreatePaymentOrderRequest{
		Kind: paymentsmodule.PaymentOrderKindComposed, Lines: lines,
	})
	resp, err := a.do(t.Context(), http.MethodPost, paymentsmodule.PaymentOrdersPath,
		cast.PaymentsOfficer.Token, body, key)
	if err != nil {
		t.Fatalf("compose order: %v", err)
	}
	return journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "compose order", resp, http.StatusCreated)
}

func jp16CreateAdvanceOrder(t *testing.T, a *app, account, key string) paymentsmodule.PaymentOrder {
	t.Helper()
	body := journeyBody(t, "create advance order", paymentsmodule.CreatePaymentOrderRequest{
		Kind: paymentsmodule.PaymentOrderKindAdvance, AccountReference: account,
		PeriodStart: jp16AdvanceStart, PeriodEnd: jp16AdvanceEnd,
	})
	resp, err := a.do(t.Context(), http.MethodPost, paymentsmodule.PaymentOrdersPath,
		cast.PaymentsOfficer.Token, body, key)
	if err != nil {
		t.Fatalf("create advance order: %v", err)
	}
	return journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "create advance order", resp, http.StatusCreated)
}

func jp16Statement(t *testing.T, m *jp16App, lines []paymentFileLine) {
	t.Helper()
	m.statementNo++
	statement := camt053Statement(m.app.pack, camt053Spec{
		SequenceNo: m.statementNo, StatementOn: jp16Day, OpeningMinor: m.opening, Lines: lines,
	})
	for _, line := range lines {
		m.opening += line.AmountMinor
	}
	loadBankFile(t, m.app, cast.TreasuryOfficer.Token, jp16Bank, statement)
	paymentFamilyDrain(t, m.app)
}

func jp16Simulated(t *testing.T, a *app, key, reference, amount, payer string, target map[string]any) {
	t.Helper()
	fields := map[string]any{
		"payment_reference": reference, "amount": amount, "currency": a.pack.Currency,
		"value_date": jp16Day, "channel": jp16Channel, "bank_account": jp16Bank,
		"payer_text": payer,
	}
	if target != nil {
		fields["target"] = target
	}
	sendPaymentsMessage(t, a, key, paymentMessage(paymentsmodule.ActionPaymentCleared, fields))
}

func jp16Target(reg, taxType, liability string) map[string]any {
	target := map[string]any{"registration_reference": reg, "tax_type": taxType}
	if liability != "" {
		target["liability_reference"] = liability
	}
	return target
}

func jp16Line(reference string, minor int64, remittance, text string) paymentFileLine {
	return paymentFileLine{
		Reference: reference, ValueOn: jp16Day, AmountMinor: minor,
		CreditorReference: remittance, Text: text,
	}
}

func jp16Parity(t *testing.T, sim, mod *jp16App) {
	t.Helper()
	exactSim := jp16OpenLiability(t, sim.app, sim.taxpayer.vatAccount, jp16Exact)
	partSim := jp16OpenLiability(t, sim.app, sim.taxpayer.vatAccount, jp16PartLiability)
	taxesSim := jp16OpenLiability(t, sim.app, sim.taxpayer.incomeAccount, jp16IncomeLiability)
	exactMod := jp16OpenLiability(t, mod.app, mod.taxpayer.vatAccount, jp16Exact)
	partMod := jp16OpenLiability(t, mod.app, mod.taxpayer.vatAccount, jp16PartLiability)
	taxesMod := jp16OpenLiability(t, mod.app, mod.taxpayer.incomeAccount, jp16IncomeLiability)
	exactOrder := jp16LiabilityOrder(t, mod.app, mod.taxpayer.vatAccount, exactMod)
	partOrder := jp16LiabilityOrder(t, mod.app, mod.taxpayer.vatAccount, partMod)
	overOrder := jp16LiabilityOrder(t, mod.app, mod.taxpayer.incomeAccount, taxesMod)
	composed := jp16CreateComposedOrder(t, mod.app, "jp16-composed", []paymentsmodule.PaymentOrderLineInput{
		{LiabilityReference: partMod, Amount: jp16TwoTaxVAT},
		{LiabilityReference: taxesMod, Amount: jp16TwoTaxIncome},
	})
	advance := jp16CreateAdvanceOrder(t, mod.app, mod.taxpayer.vatAccount, "jp16-advance")
	jp16Statement(t, mod, []paymentFileLine{
		jp16Line("JP16-EXACT", 12000, exactOrder, "Exact payment"),
		jp16Line("JP16-PART", 10000, partOrder, "Part payment"),
		jp16Line("JP16-TAXES", 10000, composed.Reference, "Two taxes"),
		jp16Line("JP16-OVER", 6000, overOrder, "Overpayment"),
		jp16Line("JP16-ADVANCE", 5000, advance.Reference, "Advance payment"),
		jp16Line(jp16NoAccountEntry, 1000, "", "Unidentified payer"),
	})

	jp16Simulated(t, sim.app, "jp16-sim-exact", "JP16-SIM-EXACT", jp16Exact, exactOrder,
		jp16Target(sim.taxpayer.party.vat.reference, a1sVAT, exactSim))
	jp16Simulated(t, sim.app, "jp16-sim-part", "JP16-SIM-PART", jp16PartPayment, partOrder,
		jp16Target(sim.taxpayer.party.vat.reference, a1sVAT, partSim))
	jp16Simulated(t, sim.app, "jp16-sim-vat-part", "JP16-SIM-TAXES-VAT", jp16TwoTaxVAT, composed.Reference,
		jp16Target(sim.taxpayer.party.vat.reference, a1sVAT, partSim))
	jp16Simulated(t, sim.app, "jp16-sim-income-part", "JP16-SIM-TAXES-INC", jp16TwoTaxIncome, composed.Reference,
		jp16Target(sim.taxpayer.income.reference, a1sIncomeTax, taxesSim))
	jp16Simulated(t, sim.app, "jp16-sim-over", "JP16-SIM-OVER", jp16OverPayment, overOrder,
		jp16Target(sim.taxpayer.income.reference, a1sIncomeTax, taxesSim))
	advanceTarget := map[string]any{
		"registration_reference": sim.taxpayer.party.vat.reference, "tax_type": a1sVAT,
		"period_start": jp16AdvanceStart, "period_end": jp16AdvanceEnd,
		"purpose": paymentcontract.PurposeAdvance,
	}
	jp16Simulated(t, sim.app, "jp16-sim-advance", "JP16-SIM-ADVANCE", jp16AdvanceAmount, advance.Reference, advanceTarget)
	jp16Simulated(t, sim.app, "jp16-sim-noaccount", "JP16-SIM-NOACCOUNT", jp16NoAccountAmount, jp16NoAccountPayer, nil)
	paymentFamilyDrain(t, sim.app)

	simSnap := jp16SnapshotLedger(t, sim.app, sim.taxpayer)
	modSnap := jp16SnapshotLedger(t, mod.app, mod.taxpayer)
	for _, pair := range []struct{ label, got, want string }{
		{"receipts", simSnap.Receipts, modSnap.Receipts},
		{"allocations", simSnap.Allocations, modSnap.Allocations},
		{"balances", simSnap.Balances, modSnap.Balances},
		{"credits", simSnap.Credits, modSnap.Credits},
		{"suspense", simSnap.Suspense, modSnap.Suspense},
	} {
		if pair.got != pair.want {
			t.Fatalf("JP16 parity %s differ:\nsimulated:\n%s\nmodule:\n%s", pair.label, pair.got, pair.want)
		}
	}
}

func jp16SnapshotLedger(t *testing.T, a *app, tp jp16Taxpayer) jp16Snapshot {
	t.Helper()
	receipts, allocations := jp16ReceiptProjections(t, a, []jp16AccountReceipt{
		{label: a1sVAT, account: tp.vatAccount}, {label: a1sIncomeTax, account: tp.incomeAccount},
	})
	return jp16Snapshot{
		Receipts: receipts, Allocations: allocations,
		Balances: jp16Balances(t, a, tp.party.taxpayerRef),
		Credits: jp16Credits(t, a, []jp16AccountReceipt{
			{label: a1sVAT, account: tp.vatAccount}, {label: a1sIncomeTax, account: tp.incomeAccount},
		}),
		Suspense: jp16SuspenseProjection(t, a),
	}
}

type jp16AccountReceipt struct {
	label, account string
}

func jp16ReceiptProjections(t *testing.T, a *app, accounts []jp16AccountReceipt) (string, string) {
	t.Helper()
	var receipts, allocations []string
	for _, item := range accounts {
		path := strings.Replace(accounting.AccountReceiptsPath, "{account}", item.account, 1)
		summaries := journeyDecodeResponse[[]accounting.ReceiptSummary](t, "account receipts",
			journeyCall(t, a, "account receipts", http.MethodGet, path, cast.LedgerMaker.Token, ""),
			http.StatusOK)
		for _, summary := range summaries {
			detailPath := strings.Replace(accounting.ReceiptPath, "{receipt}", summary.ReceiptReference, 1)
			detail := journeyDecodeResponse[accounting.ReceiptDetail](t, "receipt detail",
				journeyCall(t, a, "receipt detail", http.MethodGet, detailPath, cast.LedgerMaker.Token, ""),
				http.StatusOK)
			allocationLines := make([]string, 0, len(detail.Allocations))
			for _, allocation := range detail.Allocations {
				allocationLines = append(allocationLines, strings.Join([]string{
					allocation.LiabilityReference, allocation.Component, allocation.Amount,
				}, "|"))
			}
			sort.Strings(allocationLines)
			receipts = append(receipts, strings.Join([]string{
				item.label, detail.Amount, detail.Currency, detail.ValueOn, detail.Channel,
				detail.BankAccount, detail.Purpose, detail.State, detail.Source, detail.TaxType,
				detail.LiabilityReference, detail.PayerText, detail.Allocated, detail.Unspent,
			}, "|"))
			allocations = append(allocations, fmt.Sprintf("%s=[%s]", item.label, strings.Join(allocationLines, ",")))
		}
	}
	sort.Strings(receipts)
	sort.Strings(allocations)
	return strings.Join(receipts, "\n"), strings.Join(allocations, "\n")
}

func jp16Balances(t *testing.T, a *app, taxpayer string) string {
	t.Helper()
	path := strings.Replace(accounting.AccountBalancePath, "{taxpayer_reference}", taxpayer, 1)
	balance := journeyDecodeResponse[accounting.ConsolidatedBalance](t, "balance answer",
		journeyCall(t, a, "balance answer", http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	var out strings.Builder
	fmt.Fprintf(&out, "%s|%s|%s|%s|%s|%t|%s",
		balance.Currency, balance.Balance, balance.CollectableArrears, balance.DisputedAmount,
		balance.RefundableNetCredit, balance.JournalLockHeld, balance.JournalLockRequest)
	accounts := make([]string, 0, len(balance.Accounts))
	for _, account := range balance.Accounts {
		accounts = append(accounts, strings.Join([]string{
			account.TaxType, account.Currency, fmt.Sprint(account.Revision), account.Debit,
			account.Credit, account.ReservedCredit, account.AvailableCredit, account.Amount,
			account.Kind, account.PaymentNoticeDate, fmt.Sprint(account.Unpaid), account.NotYetDue,
			account.ActivePlan,
		}, "|"))
	}
	sort.Strings(accounts)
	return out.String() + "\n" + strings.Join(accounts, "\n")
}

func jp16Credits(t *testing.T, a *app, accounts []jp16AccountReceipt) string {
	t.Helper()
	var lines []string
	for _, item := range accounts {
		path := strings.Replace(accounting.AccountCreditsPath, "{account}", item.account, 1)
		credits := journeyDecodeResponse[[]accounting.CreditSummary](t, "account credits",
			journeyCall(t, a, "account credits", http.MethodGet, path, cast.LedgerMaker.Token, ""),
			http.StatusOK)
		for _, credit := range credits {
			lines = append(lines, strings.Join([]string{
				item.label, credit.Origin, credit.EffectiveOn, credit.PeriodStart, credit.PeriodEnd,
				credit.Earmark, fmt.Sprint(credit.Swept), credit.Granted, credit.Spent, credit.Unspent,
			}, "|"))
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func jp16SuspenseProjection(t *testing.T, a *app) string {
	t.Helper()
	items := journeyDecodeResponse[[]jp16Suspense](t, "suspense items",
		journeyCall(t, a, "suspense items", http.MethodGet, accounting.SuspenseItemsPath,
			cast.LedgerMaker.Token, ""),
		http.StatusOK)
	lines := make([]string, 0, len(items))
	for _, item := range items {
		lines = append(lines, strings.Join([]string{
			item.Amount, item.Currency, item.ValueOn, item.PayerText, item.State,
			fmt.Sprint(item.Revision), item.Reason,
		}, "|"))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func jp16GuardCheckRace(t *testing.T, sim *jp16App) {
	t.Helper()
	paymentFamilyBackfill(t, sim.app)
	paymentFamilyDrain(t, sim.app)
	admin, err := pgx.Connect(t.Context(), sim.app.dbURL)
	if err != nil {
		t.Fatalf("guard check connect: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(t.Context()) })
	tx, err := admin.Begin(t.Context())
	if err != nil {
		t.Fatalf("guard check begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(t.Context()) })
	// Guard check: hold the family row so the takeover waits while the
	// simulated intake appends its message under the compatible share lock.
	if _, err := tx.Exec(t.Context(), `SELECT family FROM payments.sender_family
		WHERE family = $1 FOR SHARE`, jp16PaidFamily); err != nil {
		t.Fatalf("guard check lock family: %v", err)
	}
	type result struct {
		resp httpResult
		err  error
	}
	start := make(chan struct{})
	takeoverCh := make(chan result, 1)
	messageCh := make(chan result, 1)
	takeoverBody := ""
	messageFields := paymentMessage(paymentsmodule.ActionPaymentCleared, map[string]any{
		"payment_reference": "JP16-RACE-PAY", "amount": "5.00", "currency": sim.app.pack.Currency,
		"value_date": jp16Day, "channel": jp16Channel, "bank_account": jp16Bank, "payer_text": "Race payer",
	})
	messageBody := journeyBody(t, "guard race message", messageFields)
	go func() {
		<-start
		resp, callErr := sim.app.do(t.Context(), http.MethodPost,
			paymentsmodule.SenderFamiliesPath+"/"+jp16PaidFamily+"/takeover",
			cast.TillSupervisor.Token, takeoverBody, "jp16-guard-takeover")
		takeoverCh <- result{resp: resp, err: callErr}
	}()
	go func() {
		<-start
		resp, callErr := sim.app.do(t.Context(), http.MethodPost,
			simulatedpayments.Path, testTokenService, messageBody, "jp16-guard-message")
		messageCh <- result{resp: resp, err: callErr}
	}()
	close(start)
	message := <-messageCh
	if message.err != nil {
		t.Fatalf("guard race message: %v", message.err)
	}
	journeyStatus(t, "guard race message", message.resp, http.StatusCreated)
	var appended, state string
	if err := tx.QueryRow(t.Context(), `SELECT
		(SELECT count(*)::text FROM payments.outbox WHERE event_type = $1 AND subject = $2),
		(SELECT state FROM payments.sender_family WHERE family = $3)`,
		paymentsmodule.PaymentClearedType, "JP16-RACE-PAY", jp16PaidFamily).Scan(&appended, &state); err != nil {
		t.Fatalf("guard check read: %v", err)
	}
	if appended != "1" || state != paymentsmodule.SenderFamilyStateSimulated {
		t.Fatalf("guard race before switch: outbox=%s state=%s, want 1 simulated", appended, state)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatalf("guard check release: %v", err)
	}
	takeover := <-takeoverCh
	if takeover.err != nil {
		t.Fatalf("guard race takeover: %v", takeover.err)
	}
	family := journeyDecodeResponse[paymentsmodule.SenderFamily](t, "guard race takeover",
		takeover.resp, http.StatusOK)
	if family.Family != jp16PaidFamily || family.State != paymentsmodule.SenderFamilyStateReal {
		t.Fatalf("guard race takeover = %+v, want real", family)
	}
	paymentFamilyDrain(t, sim.app)
}

type jp16ModuleState struct {
	problemRef     string
	reserveBody    string
	reserveEventID string
}

func jp16WorkInFlightInModule(t *testing.T, mod *jp16App) jp16ModuleState {
	t.Helper()
	path := strings.Replace(accounting.AccountReceiptsPath, "{account}", mod.taxpayer.vatAccount, 1)
	summaries := journeyDecodeResponse[[]accounting.ReceiptSummary](t, "parity receipts",
		journeyCall(t, mod.app, "parity receipts", http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	problemPayment := ""
	for _, summary := range summaries {
		if summary.Amount == jp16Exact {
			problemPayment = summary.PaymentReference
			break
		}
	}
	if problemPayment == "" {
		t.Fatalf("module receipts = %+v, want exact payment", summaries)
	}
	sendPaymentsMessage(t, mod.app, jp16ProblemMessageKey, paymentMessage("payment_problem_reported", map[string]any{
		"payment_reference": problemPayment, "class": jp16ProblemClass, "source_party": jp16ProblemSource,
	}))
	paymentFamilyDrain(t, mod.app)

	a1sApplyHandoff(t, mod.app, mod.taxpayer.party.vat.firstPosting("jp16_refund_credit",
		jp16RefundCreditMinor, refundCutoverDueDay))
	paymentFamilyDrain(t, mod.app)
	verifyClosurePayout(t, mod.app, mod.taxpayer.party.taxpayerRef)
	reserveRaw := journeyBody(t, "reserve refund", paymentMessage("refund_reservation_requested", map[string]any{
		"refund_reference": refundCutoverReference, "account_reference": mod.taxpayer.vatAccount,
		"amount": refundCutoverAmount,
	}))
	reserveResp, err := mod.app.do(t.Context(), http.MethodPost, simulatedpayments.Path,
		testTokenService, reserveRaw, jp16RefundKey)
	if err != nil {
		t.Fatalf("reserve refund: %v", err)
	}
	journeyStatus(t, "reserve refund", reserveResp, http.StatusCreated)
	paymentFamilyDrain(t, mod.app)
	ledger := refundLedger(t, mod.app, refundCutoverReference)
	if ledger.Reservation == nil || ledger.Reservation.State != "active" ||
		ledger.Reservation.Amount != refundCutoverAmount || ledger.Payable != nil {
		t.Fatalf("reserved refund ledger = %+v, want active %s without payable", ledger, refundCutoverAmount)
	}
	families := jp16Families(t, mod.app)
	blocked := jp16Family(t, families, jp16PaidFamily)
	if blocked.State != paymentsmodule.SenderFamilyStateSimulated || len(blocked.WorkInFlight) != 1 ||
		blocked.WorkInFlight[0].Kind != "problem" || blocked.WorkInFlight[0].Reference == "" {
		t.Fatalf("clearing family work in flight = %+v", blocked)
	}
	refund := jp16Family(t, families, jp16RefundFamily)
	if refund.State != paymentsmodule.SenderFamilyStateSimulated || len(refund.WorkInFlight) != 1 ||
		refund.WorkInFlight[0].Kind != "refund" ||
		refund.WorkInFlight[0].Reference != refundCutoverReference {
		t.Fatalf("refund family work in flight = %+v", refund)
	}
	var reserved struct {
		EventID string `json:"event_id"`
	}
	journeyDecode(t, "reserve refund", reserveResp, &reserved)
	return jp16ModuleState{
		problemRef: blocked.WorkInFlight[0].Reference, reserveBody: reserveRaw,
		reserveEventID: reserved.EventID,
	}
}

func jp16Families(t *testing.T, a *app) []paymentsmodule.SenderFamily {
	t.Helper()
	return journeyDecodeResponse[[]paymentsmodule.SenderFamily](t, "sender families",
		journeyCall(t, a, "sender families", http.MethodGet, paymentsmodule.SenderFamiliesPath,
			cast.TillSupervisor.Token, ""), http.StatusOK)
}

func jp16Family(t *testing.T, families []paymentsmodule.SenderFamily, family string) paymentsmodule.SenderFamily {
	t.Helper()
	for _, item := range families {
		if item.Family == family {
			return item
		}
	}
	t.Fatalf("sender families = %+v, want %s", families, family)
	return paymentsmodule.SenderFamily{}
}

func jp16RequireConflict(t *testing.T, step string, resp httpResult, reason, needle string) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, http.StatusConflict)
	for _, issue := range problem.Errors {
		if issue.Pointer == "/" && issue.Reason == reason &&
			(needle == "" || strings.Contains(issue.Detail, needle)) {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want / %s containing %q", step, problem.Errors, reason, needle)
}

func jp16TakeoverCall(t *testing.T, a *app, family, key string) httpResult {
	t.Helper()
	resp, err := a.do(t.Context(), http.MethodPost,
		paymentsmodule.SenderFamiliesPath+"/"+family+"/takeover",
		cast.TillSupervisor.Token, "", key)
	if err != nil {
		t.Fatalf("takeover %s: %v", family, err)
	}
	return resp
}

func jp16Takeover(t *testing.T, a *app, family, key string, want int) httpResult {
	t.Helper()
	resp := jp16TakeoverCall(t, a, family, key)
	journeyStatus(t, "takeover "+family, resp, want)
	return resp
}

func jp16PaymentTakeover(t *testing.T, mod *jp16App, state jp16ModuleState, ids jp16LiabilityIDs) {
	t.Helper()
	jp16RequireConflict(t, "clearing takeover with open problem",
		jp16TakeoverCall(t, mod.app, jp16PaidFamily, ""),
		"work_in_flight", state.problemRef)
	body := journeyBody(t, "close problem", map[string]any{
		"decision": "close", "revision": 1, "reason": "custody resolved", "evidence": "EVIDENCE-JP16",
	})
	journeyStatus(t, "close problem", journeyCall(t, mod.app, "close problem", http.MethodPost,
		accounting.ProblemPaymentsPath+state.problemRef+"/verification", cast.LedgerApprover.Token, body),
		http.StatusOK)
	paymentFamilyDrain(t, mod.app)
	jp16RequireConflict(t, "clearing takeover before backfill",
		jp16TakeoverCall(t, mod.app, jp16PaidFamily, ""),
		"backfill_incomplete", "")
	paymentFamilyBackfill(t, mod.app)
	paymentFamilyDrain(t, mod.app)
	for _, liability := range ids.old {
		order := jp16LiabilityOrder(t, mod.app, ids.account, liability)
		open := jp16LiabilityOpen(t, mod.app, liability)
		orderView := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "read old order",
			journeyCall(t, mod.app, "read old order", http.MethodGet,
				paymentsmodule.PaymentOrdersPath+"/"+order, cast.PaymentsOfficer.Token, ""),
			http.StatusOK)
		if orderView.LiabilityReference != liability || orderView.Amount != open ||
			orderView.State != paymentsmodule.PaymentOrderStateIssued {
			t.Fatalf("backfilled order %s = %+v, want issued %s", order, orderView, open)
		}
	}
	taken := journeyDecodeResponse[paymentsmodule.SenderFamily](t, "clearing takeover",
		jp16Takeover(t, mod.app, jp16PaidFamily, "jp16-clearing-takeover", http.StatusOK),
		http.StatusOK)
	if taken.Family != jp16PaidFamily || taken.State != paymentsmodule.SenderFamilyStateReal {
		t.Fatalf("clearing takeover = %+v, want real", taken)
	}
	jp16RequireStatusReason(t, "clearing already real",
		jp16TakeoverCall(t, mod.app, jp16PaidFamily, ""), http.StatusConflict,
		"/state", "family_already_real")
}

func jp16LiabilityOpen(t *testing.T, a *app, liability string) string {
	t.Helper()
	path := strings.Replace(accounting.LiabilityPath, "{liability}", liability, 1)
	view := journeyDecodeResponse[jp16Liability](t, "read liability",
		journeyCall(t, a, "read liability", http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	if view.Open == "" {
		t.Fatalf("liability %s open = %q", liability, view.Open)
	}
	return view.Open
}

func jp16RefundSwitchAndSettlement(t *testing.T, mod *jp16App, state jp16ModuleState) {
	t.Helper()
	simulatedCleared := journeyBody(t, "simulated cleared after switch",
		paymentMessage(paymentsmodule.ActionPaymentCleared, map[string]any{
			"payment_reference": "JP16-AFTER-SWITCH", "amount": "10.00", "currency": mod.app.pack.Currency,
			"value_date": jp16Day, "channel": jp16Channel, "bank_account": jp16Bank,
			"payer_text": "After switch",
		}))
	beforeCleared := jp16OutboxCount(t, mod.app, paymentsmodule.PaymentClearedType)
	resp, err := mod.app.do(t.Context(), http.MethodPost, simulatedpayments.Path,
		testTokenService, simulatedCleared, "jp16-after-switch")
	if err != nil {
		t.Fatalf("simulated cleared after switch: %v", err)
	}
	refusal := journeyProblemResponse(t, "simulated cleared after switch", resp, http.StatusForbidden)
	if len(refusal.Errors) != 1 || refusal.Errors[0].Reason != "family_switched" ||
		refusal.Errors[0].Pointer != "/family" {
		t.Fatalf("simulated cleared after switch = %+v", refusal.Errors)
	}
	if after := jp16OutboxCount(t, mod.app, paymentsmodule.PaymentClearedType); after != beforeCleared {
		t.Fatalf("simulated cleared after switch appended %d events", after-beforeCleared)
	}
	sendPaymentsMessage(t, mod.app, "jp16-simulated-refund-approved", paymentMessage("refund_approved",
		map[string]any{"refund_reference": jp16SimulatedApprovedRef, "amount": jp16SimulatedApprovedAmount}))
	paymentFamilyDrain(t, mod.app)
	adoptBody := journeyBody(t, "adopt before refund switch", map[string]any{"reference": refundCutoverReference})
	resp = journeyCall(t, mod.app, "adopt before refund switch", http.MethodPost,
		paymentsmodule.SenderFamiliesPath+"/"+jp16RefundFamily+"/adoptions",
		cast.TillSupervisor.Token, adoptBody)
	jp16RequireStatusReason(t, "adopt before refund switch", resp, http.StatusConflict,
		"/state", "family_not_switched")

	refundTaken := journeyDecodeResponse[paymentsmodule.SenderFamily](t, "refund takeover",
		jp16Takeover(t, mod.app, jp16RefundFamily, "jp16-refund-takeover", http.StatusOK),
		http.StatusOK)
	if refundTaken.Family != jp16RefundFamily || refundTaken.State != paymentsmodule.SenderFamilyStateReal {
		t.Fatalf("refund takeover = %+v, want real", refundTaken)
	}
	adoption := journeyDecodeResponse[paymentsmodule.SenderFamilyAdoption](t, "adopt reserved refund",
		journeyCall(t, mod.app, "adopt reserved refund", http.MethodPost,
			paymentsmodule.SenderFamiliesPath+"/"+jp16RefundFamily+"/adoptions",
			cast.TillSupervisor.Token, adoptBody), http.StatusCreated)
	if adoption.Family != jp16RefundFamily || adoption.Reference != refundCutoverReference {
		t.Fatalf("refund adoption = %+v", adoption)
	}
	claim := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read adopted claim",
		journeyCall(t, mod.app, "read adopted claim", http.MethodGet,
			"/api/v1/refund-claims/"+refundCutoverReference, cast.RefundOfficer.Token, ""), http.StatusOK)
	if claim.State != "reserved" || claim.Amount != refundCutoverAmount {
		t.Fatalf("adopted claim = %+v, want reserved %s", claim, refundCutoverAmount)
	}
	approveRefundCutoverClaim(t, mod.app)
	payRefundCutoverClaim(t, mod.app)
	claim = journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read paid claim",
		journeyCall(t, mod.app, "read paid claim", http.MethodGet,
			"/api/v1/refund-claims/"+refundCutoverReference, cast.RefundOfficer.Token, ""), http.StatusOK)
	if claim.State != "paid" {
		t.Fatalf("paid claim = %+v, want paid", claim)
	}
	assertRefundCutoverSimulatedRefused(t, mod.app)
	jp16ReplaySimulatedReservation(t, mod.app, state)
	jp16AssertRefundSettlementOnce(t, mod.app, mod.taxpayer.vatAccount)
}

func jp16RequireStatusReason(t *testing.T, step string, resp httpResult, status int, pointer, reason string) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, status)
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want %s %s", step, problem.Errors, pointer, reason)
}

func jp16OutboxCount(t *testing.T, a *app, eventType string) int64 {
	t.Helper()
	return readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type = $1`, eventType)
}

func jp16ReplaySimulatedReservation(t *testing.T, a *app, state jp16ModuleState) {
	t.Helper()
	before := jp16OutboxCount(t, a, paymentcontract.TypePrefix+"refund_reservation_requested")
	resp, err := a.do(t.Context(), http.MethodPost, simulatedpayments.Path,
		testTokenService, state.reserveBody, jp16RefundKey)
	if err != nil {
		t.Fatalf("replay simulated reservation: %v", err)
	}
	if resp.Status != http.StatusCreated {
		t.Fatalf("replayed reservation = %d %s", resp.Status, resp.Body)
	}
	var replay struct {
		EventID string `json:"event_id"`
	}
	journeyDecode(t, "replay simulated reservation", resp, &replay)
	if replay.EventID != state.reserveEventID {
		t.Fatalf("replayed reservation = %+v, want event %s", replay, state.reserveEventID)
	}
	if after := jp16OutboxCount(t, a, paymentcontract.TypePrefix+"refund_reservation_requested"); after != before {
		t.Fatalf("replayed reservation appended %d events", after-before)
	}
	redeliverOutboxEvent(t, a, a.services.PaymentsStore, "payments.event_delivery", state.reserveEventID)
	paymentFamilyDrain(t, a)
	ledger := refundLedger(t, a, refundCutoverReference)
	if ledger.Reservation == nil || ledger.Reservation.State != "consumed" {
		t.Fatalf("refund ledger after replay = %+v, want consumed reservation", ledger)
	}
}

func jp16AssertRefundSettlementOnce(t *testing.T, a *app, vatAccount string) {
	t.Helper()
	path := strings.Replace(accounting.TaxpayerAccountStatementPath, "{account}", vatAccount, 1) +
		"?from=" + jp16Day + "&to=2027-12-31"
	statement := journeyDecodeResponse[accounting.AccountStatement](t, "account statement",
		journeyCall(t, a, "account statement", http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	count := 0
	for _, line := range statement.Lines {
		if line.BusinessReference == refundCutoverReference && line.Kind == "refund" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("ledger refund settlement lines for %s = %d, want 1", refundCutoverReference, count)
	}
}

func jp16DeregistrationGate(t *testing.T, mod *jp16App) {
	t.Helper()
	party := jp16RegisterOther(t, mod.app, 2)
	paymentFamilyDrain(t, mod.app)
	a1sApplyHandoff(t, mod.app, party.vat.firstPosting("jp16_dereg", 150000, jp16DueDay))
	paymentFamilyDrain(t, mod.app)
	account := party.vat.accountRef()
	liability := jp16OpenLiability(t, mod.app, account, jp16DeregAmount)
	order := jp16LiabilityOrder(t, mod.app, account, liability)
	jp16Statement(t, mod, []paymentFileLine{
		jp16Line("JP16-DEREG", 150000, order, "Deregistration payment"),
	})
	balance := epConsolidatedBalance(t, mod.app, party.taxpayerRef)
	if balance.Balance != "0.00" || balance.RefundableNetCredit != "0.00" {
		t.Fatalf("paid taxpayer balance = %+v, want zero", balance)
	}
	recordClosurePayout(t, mod.app, party.taxpayerRef, "PAYOUT000016",
		paymentsmodule.PayoutAccountStateVerified)
	_, clearance := a1tProposeDeregistration(t, mod.app, party.tin, jp16DeregSupport)
	assertPaymentFamilyZeroGate(t, jp16DeregSupport, a1tBalanceGate(t, clearance))
}
