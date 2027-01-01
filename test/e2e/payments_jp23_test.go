package e2e

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	jp23Label          = "paymentsjp23"
	jp23Provider       = "example_mobile"
	jp23Secret         = "jp23-callback-secret"
	jp23WrongSecret    = "jp23-not-the-secret"
	jp23Channel        = "mobile_money"
	jp23Successor      = "mobile_money_next"
	jp23Clearing       = "mobile_clearing"
	jp23PayerNumber    = "+254712345678"
	jp23SunsetDay      = "2026-12-31"
	jp23DueDay         = "2026-12-20"
	jp23DayOne         = "2026-12-15"
	jp23DayTwo         = "2026-12-16"
	jp23DayThree       = "2026-12-17"
	jp23DayFour        = "2026-12-18"
	jp23NextMonthDay   = "2027-01-02"
	jp23Zero           = "0.00"
	jp23AmountOrder1   = "1200.00"
	jp23AmountOrder2   = "400.00"
	jp23AmountOrder3   = "350.00"
	jp23AmountReport   = "75.00"
	jp23AmountMissing  = "60.00"
	jp23AmountLate     = "25.00"
	jp23AmountConflict = "1199.00"
	jp23EntryOne       = "MM-1"
	jp23EntryTwo       = "MM-2"
	jp23EntryThree     = "MM-3"
	jp23EntryReport    = "MM-4"
	jp23EntryMissing   = "MM-5"
	jp23EntryLate      = "MM-6"
	jp23ReportText     = "Mobile money report"
	jp23ReasonNoEffect = "channel_not_in_effect"
	jp23StepCallback   = "mobile money callback"
	jp23ProviderField  = "provider_reference"
	jp23ReasonConflict = "payment_reference_conflict"
	jp23SettledState   = "settled"
	jp23MatchedState   = "matched"
	jp23NoticeCountSQL = `SELECT count(*), COALESCE(min(recipient), ''), COALESCE(min(body), '')
		FROM owner_notice WHERE family = 'payment_receipted' AND channel = 'sms'`
	jp23AlertSQL = `SELECT count(*) FROM core.history_record
		WHERE action = 'provider_settlement_alert_raised' AND metadata->>'provider_reference' = $1`
	jp23AlertTotalSQL = `SELECT count(*) FROM core.history_record
		WHERE action = 'provider_settlement_alert_raised'`
	jp23EvidenceSQL = `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1 AND data->>'bank_entry_reference' = $2`
	jp23PaymentRowSQL = `SELECT row_to_json(p)::text || (SELECT COALESCE(string_agg(row_to_json(pt)::text, ''), '')
		FROM payments.payment_part pt WHERE pt.payment_reference = p.reference)
		FROM payments.payment p WHERE p.reference = $1`
	jp23StoredEventsSQL = `SELECT count(*) FROM payments.provider_event`
	jp23PaymentsSQL     = `SELECT count(*) FROM payments.payment`
)

// jp23Callback is one signed provider callback ready to send. A journey sets
// Secret to sign with another key and SignedAt to sign at another instant.
type jp23Callback struct {
	Provider string
	Body     map[string]any
	SignedAt time.Time
	Secret   string
}

type jp23Journey struct {
	t        *testing.T
	a        *app
	party    *a1sParty
	orders   map[string]paymentsmodule.PaymentOrder
	receipts map[string]string
}

// jp23Pack gives the journey its mobile money channel: settled to a clearing
// account of its own with a one day report limit, ending on the 31st and
// replaced by a successor channel that starts that day.
func jp23Pack(pack *countrypack.Pack) {
	clearing := pack.Accounting.BankAccounts[0]
	clearing.Code = jp23Clearing
	pack.Accounting.BankAccounts = append(pack.Accounting.BankAccounts, clearing)
	channels := make([]countrypack.PaymentChannel, 0, len(pack.Payments.Channels)+1)
	for _, channel := range pack.Payments.Channels {
		if channel.Code == "mobile_money_legacy" {
			continue
		}
		if channel.Code == jp23Channel {
			channel.BankAccount = jp23Clearing
			channel.SettlementDays = 1
			channel.SunsetDay = jp23SunsetDay
			channel.Replaces = ""
		}
		channels = append(channels, channel)
	}
	channels = append(channels, countrypack.PaymentChannel{
		Code: jp23Successor, Kind: countrypack.PaymentChannelMobileMoney, Provider: jp23Provider,
		BankAccount: bankFileAccount, CallbackClears: true, EffectiveDay: jp23SunsetDay,
		Replaces: jp23Channel,
	})
	pack.Payments.Channels = channels
}

func newJP23Journey(t *testing.T) *jp23Journey {
	t.Helper()
	a := startPaymentsAppWithEnv(t, jp23Label, jp23Pack, map[string]string{
		wiring.PaymentProviderCallbackKeysEnv: fmt.Sprintf(`{%q:%q}`, jp23Provider, jp23Secret),
	})
	j := &jp23Journey{
		t: t, a: a, party: a1sRegisterIndividual(t, a),
		orders: map[string]paymentsmodule.PaymentOrder{}, receipts: map[string]string{},
	}
	paymentFamilyDrain(t, a)
	for label, amount := range map[string]string{
		"vat_mobile_one": jp23AmountOrder1, "vat_mobile_two": jp23AmountOrder2,
		"vat_mobile_three": jp23AmountOrder3,
	} {
		j.postLiability(label, amount)
	}
	paymentFamilyDrain(t, a)
	j.readOrders()
	return j
}

func (j *jp23Journey) postLiability(label, amount string) {
	j.t.Helper()
	money, err := j.a.pack.Money(amount)
	if err != nil {
		j.t.Fatalf("parse liability amount %s: %v", amount, err)
	}
	payload := j.party.vat.firstPosting(label, money.MinorUnits(), jp23DueDay)
	payload["return_type"] = label
	a1sApplyHandoff(j.t, j.a, payload)
}

// readOrders reads the issued payment order of each of T1's liabilities
// through the published order list.
func (j *jp23Journey) readOrders() {
	j.t.Helper()
	path := strings.Replace(paymentsmodule.AccountPaymentOrdersPath, "{account}", j.party.vat.accountRef(), 1)
	resp := journeyCall(j.t, j.a, "account payment orders", http.MethodGet, path, cast.PaymentsOfficer.Token, "")
	orders := journeyDecodeResponse[[]paymentsmodule.PaymentOrder](j.t, "account payment orders",
		resp, http.StatusOK)
	for _, order := range orders {
		if order.State == paymentsmodule.PaymentOrderStateIssued {
			j.orders[order.Amount] = order
		}
	}
	for _, amount := range []string{jp23AmountOrder1, jp23AmountOrder2, jp23AmountOrder3} {
		if j.orders[amount].Reference == "" {
			j.t.Fatalf("no issued order of %s in %+v", amount, orders)
		}
	}
}

// jp23Body is the body a provider sends for one mobile money payment.
func jp23Body(entry, amount, order string) map[string]any {
	body := map[string]any{
		jp23ProviderField: entry, "amount": amount, "channel": jp23Channel,
		"payer_reference": jp23PayerNumber,
	}
	if order != "" {
		body["payment_reference"] = order
	}
	return body
}

func (j *jp23Journey) signed(body map[string]any) jp23Callback {
	return jp23Callback{
		Provider: jp23Provider, Body: body, SignedAt: j.a.clock.Now(), Secret: jp23Secret,
	}
}

func (j *jp23Journey) post(cb jp23Callback) httpResult {
	j.t.Helper()
	raw := journeyBody(j.t, jp23StepCallback, cb.Body)
	timestamp := strconv.FormatInt(cb.SignedAt.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(cb.Secret))
	mac.Write([]byte(timestamp + "." + raw))
	path := strings.Replace(paymentsmodule.ProviderCallbacksPath, "{provider}", cb.Provider, 1)
	req, err := http.NewRequestWithContext(j.t.Context(), http.MethodPost, j.a.baseURL+path,
		strings.NewReader(raw))
	if err != nil {
		j.t.Fatalf("build mobile money callback: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(paymentsmodule.CallbackTimestampHeader, timestamp)
	req.Header.Set(paymentsmodule.CallbackSignatureHeader, hex.EncodeToString(mac.Sum(nil)))
	resp, err := j.a.client.Do(req)
	if err != nil {
		j.t.Fatalf("post mobile money callback: %v", err)
	}
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		j.t.Fatalf("read mobile money callback answer: %v / %v", readErr, closeErr)
	}
	return httpResult{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: data}
}

// accept sends a callback and requires the provider's receipt for it.
func (j *jp23Journey) accept(entry, amount, order string) httpResult {
	j.t.Helper()
	resp := j.post(j.signed(jp23Body(entry, amount, order)))
	receipt := journeyDecodeResponse[paymentsmodule.ProviderCallbackReceipt](j.t, jp23StepCallback,
		resp, http.StatusOK)
	if receipt.Provider != jp23Provider || receipt.ProviderReference != entry ||
		receipt.State != paymentsmodule.ProviderEventRecorded {
		j.t.Fatalf("callback receipt for %s = %+v", entry, receipt)
	}
	return resp
}

func (j *jp23Journey) requireProblem(step string, resp httpResult, status int, reason, pointer string) {
	j.t.Helper()
	problem := journeyProblemResponse(j.t, step, resp, status)
	for _, issue := range problem.Errors {
		if issue.Reason == reason && (pointer == "" || issue.Pointer == pointer) {
			return
		}
	}
	j.t.Fatalf("%s: errors = %+v, want reason %q pointer %q", step, problem.Errors, reason, pointer)
}

func (j *jp23Journey) count(query string, args ...any) int64 {
	j.t.Helper()
	return readJSONCount(j.t, j.a.services.PaymentsStore, query, args...)
}

// clearedPayments reads every cleared evidence message Payments has sent and
// the payment each one belongs to, keyed by provider reference.
func (j *jp23Journey) clearedPayments() map[string]paymentsmodule.Payment {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "payment instructions", http.MethodGet,
		paymentsmodule.InstructionsPath, cast.PaymentsOfficer.Token, "")
	items := journeyDecodeResponse[[]paymentsmodule.Instruction](j.t, "payment instructions",
		resp, http.StatusOK)
	out := map[string]paymentsmodule.Payment{}
	for _, item := range items {
		if item.Message != paymentsmodule.ActionPaymentCleared {
			continue
		}
		base := item.Reference[:strings.LastIndex(item.Reference, "-")]
		path := strings.Replace(paymentsmodule.PaymentPath, "{payment}", base, 1)
		payment := journeyDecodeResponse[paymentsmodule.Payment](j.t, "read payment",
			journeyCall(j.t, j.a, "read payment", http.MethodGet, path, cast.PaymentsOfficer.Token, ""),
			http.StatusOK)
		key := payment.ProviderReference
		if key == "" {
			key = payment.EntryReference
		}
		out[key] = payment
	}
	return out
}

func (j *jp23Journey) requirePayment(entry, amount string) paymentsmodule.Payment {
	j.t.Helper()
	payment, ok := j.clearedPayments()[entry]
	if !ok {
		j.t.Fatalf("no cleared payment for %s", entry)
	}
	if payment.State != paymentsmodule.PaymentStateCleared || payment.Amount != amount ||
		payment.Channel != jp23Channel || payment.BankAccount != jp23Clearing {
		j.t.Fatalf("payment %s = %+v, want cleared %s", entry, payment, amount)
	}
	return payment
}

// TestJP23PayByMobileMoney follows one mobile money channel from a signed
// callback to the provider's daily report.
func TestJP23PayByMobileMoney(t *testing.T) {
	t.Parallel()
	j := newJP23Journey(t)
	j.clearOnSignedCallback()
	j.issueReceiptAndSMS()
	j.moreCallbacks()
	j.reportReconcilesCallbacks()
	j.reportCreatesOnePayment()
	j.watchNamesMissingCallback()
	j.channelSunset()
	j.ledgerAgreesWithPayments()
}

// Step 1, with the refusals and the replay of the first callback.
func (j *jp23Journey) clearOnSignedCallback() {
	j.t.Helper()
	first := j.accept(jp23EntryOne, jp23AmountOrder1, j.orders[jp23AmountOrder1].Reference)
	events := j.count(jp23StoredEventsSQL)
	for range 2 {
		again := j.post(j.signed(jp23Body(jp23EntryOne, jp23AmountOrder1,
			j.orders[jp23AmountOrder1].Reference)))
		journeyStatus(j.t, "replayed callback", again, http.StatusOK)
		if string(again.Body) != string(first.Body) {
			j.t.Fatalf("replayed answer = %s, want %s", again.Body, first.Body)
		}
	}
	paymentFamilyDrain(j.t, j.a)
	requireJourneyEqual(j.t, "stored events after replays", j.count(jp23StoredEventsSQL), events)
	requireJourneyEqual(j.t, "payments after replays", j.count(jp23PaymentsSQL), int64(1))
	requireJourneyEqual(j.t, "evidence messages carrying MM-1",
		j.count(jp23EvidenceSQL, paymentsmodule.PaymentClearedType, jp23EntryOne), int64(1))
	payment := j.requirePayment(jp23EntryOne, jp23AmountOrder1)
	requireJourneyEqual(j.t, "MM-1 clearing account", payment.BankAccount, jp23Clearing)
	requireJourneyEqual(j.t, "MM-1 channel", payment.Channel, jp23Channel)
	j.assertRefusals()
}

func (j *jp23Journey) assertRefusals() {
	j.t.Helper()
	events := j.count(jp23StoredEventsSQL)
	order := j.orders[jp23AmountOrder1].Reference

	forged := j.signed(jp23Body("MM-FORGED", jp23AmountOrder1, order))
	forged.Secret = jp23WrongSecret
	j.requireProblem("wrong signature", j.post(forged), http.StatusForbidden,
		string(domain.ReasonSignatureInvalid), "")

	stale := j.signed(jp23Body("MM-STALE", jp23AmountOrder1, order))
	stale.SignedAt = j.a.clock.Now().Add(-10 * time.Minute)
	j.requireProblem("stale callback", j.post(stale), http.StatusForbidden,
		string(domain.ReasonCallbackReplayed), "")

	conflict := j.post(j.signed(jp23Body(jp23EntryOne, jp23AmountConflict, order)))
	j.requireProblem("changed amount", conflict, http.StatusConflict, jp23ReasonConflict, "/"+jp23ProviderField)

	unknown := j.signed(jp23Body("MM-UNKNOWN", jp23AmountOrder1, order))
	unknown.Provider = "example_unknown"
	journeyProblem(j.t, "unknown provider", j.post(unknown), http.StatusNotFound)

	requireJourneyEqual(j.t, "stored events after refusals", j.count(jp23StoredEventsSQL), events)
	requireJourneyEqual(j.t, "payments after refusals", j.count(jp23PaymentsSQL), int64(1))
}

// Step 2: the receipt, the one SMS notice and the guard check on the row.
func (j *jp23Journey) issueReceiptAndSMS() {
	j.t.Helper()
	payment := j.requirePayment(jp23EntryOne, jp23AmountOrder1)
	path := strings.Replace(paymentsmodule.PaymentReceiptPath, "{receipt}", payment.Reference, 1)
	receipt := journeyDecodeResponse[paymentsmodule.PaymentReceiptView](j.t, "payment receipt",
		journeyCall(j.t, j.a, "payment receipt", http.MethodGet, path, cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
	if receipt.Number == "" || receipt.Amount != jp23AmountOrder1 || receipt.Channel != jp23Channel ||
		receipt.PaymentReference != payment.Reference ||
		receipt.ReferenceNumber != j.orders[jp23AmountOrder1].Reference {
		j.t.Fatalf("payment receipt = %+v", receipt)
	}
	j.receipts[jp23EntryOne] = receipt.Number
	// The notice route shows a notice's channel and state only. Its recipient
	// and text are read from the notice record.
	paymentFamilyDrain(j.t, j.a)
	var notices int64
	var recipient, body string
	err := j.a.store.QueryRow(j.t.Context(), jp23NoticeCountSQL).Scan(&notices, &recipient, &body)
	if err != nil || notices != 1 || recipient != jp23PayerNumber {
		j.t.Fatalf("sms notices = %d to %q, %v; want one to the paying number", notices, recipient, err)
	}
	link := "/api/v1/payment-receipts/" + receipt.Number + "/verification"
	for _, want := range []string{receipt.Number, jp23AmountOrder1, receipt.ReferenceNumber, link} {
		if !strings.Contains(body, want) {
			j.t.Fatalf("sms body %q does not contain %q", body, want)
		}
	}
	// Guard check: the stored payment holds the paying number sealed only.
	row := readJSONString(j.t, j.a.services.PaymentsStore, jp23PaymentRowSQL, payment.Reference)
	if strings.Contains(row, jp23PayerNumber) {
		j.t.Fatalf("payment row holds the paying number in clear: %s", row)
	}
}

// Step 3: two more callbacks for two more orders.
func (j *jp23Journey) moreCallbacks() {
	j.t.Helper()
	j.accept(jp23EntryTwo, jp23AmountOrder2, j.orders[jp23AmountOrder2].Reference)
	j.accept(jp23EntryThree, jp23AmountOrder3, j.orders[jp23AmountOrder3].Reference)
	paymentFamilyDrain(j.t, j.a)
	j.requirePayment(jp23EntryTwo, jp23AmountOrder2)
	j.requirePayment(jp23EntryThree, jp23AmountOrder3)
	requireJourneyEqual(j.t, "payments after three callbacks", j.count(jp23PaymentsSQL), int64(3))
}

type jp23Report struct {
	Sequence int
	Day      string
	Opening  string
	Closing  string
	Lines    []jp23ReportLine
}

type jp23ReportLine struct {
	Entry  string
	Day    string
	Amount string
}

// jp23ReportCSV renders the provider's daily report as the clearing account's
// statement.
func jp23ReportCSV(report jp23Report) []byte {
	var out strings.Builder
	fmt.Fprintf(&out, "sequence_no,statement_on,opening_balance,closing_balance\n%d,%s,%s,%s\n",
		report.Sequence, report.Day, report.Opening, report.Closing)
	out.WriteString("entry_reference,value_on,amount,reference_text\n")
	for _, line := range report.Lines {
		fmt.Fprintf(&out, "%s,%s,%s,%s\n", line.Entry, line.Day, line.Amount, jp23ReportText)
	}
	return []byte(out.String())
}

func (j *jp23Journey) loadReport(report jp23Report) accounting.BankStatement {
	j.t.Helper()
	loaded := loadBankFile(j.t, j.a, cast.TreasuryOfficer.Token, jp23Clearing, jp23ReportCSV(report))
	paymentFamilyDrain(j.t, j.a)
	if err := j.a.services.PaymentsJobs.RunEvent(j.t.Context(),
		paymentsmodule.BankStatementLoadedEventType, j.a.clock.Now()); err != nil {
		j.t.Fatalf("run statement matching: %v", err)
	}
	paymentFamilyDrain(j.t, j.a)
	return loaded
}

func (j *jp23Journey) readStatement(reference string) accounting.BankStatement {
	j.t.Helper()
	path := strings.Replace(accounting.BankStatementPath, "{statement}", reference, 1)
	resp := journeyCall(j.t, j.a, "read statement", http.MethodGet, path, cast.TreasuryOfficer.Token, "")
	return journeyDecodeResponse[accounting.BankStatement](j.t, "read statement", resp, http.StatusOK)
}

// Step 4: the report names the three references and creates nothing.
func (j *jp23Journey) reportReconcilesCallbacks() {
	j.t.Helper()
	statement := j.loadReport(jp23Report{
		Sequence: 1, Day: jp23DayOne, Opening: jp23Zero, Closing: "1950.00",
		Lines: []jp23ReportLine{
			{jp23EntryTwo, jp23DayOne, jp23AmountOrder2},
			{jp23EntryOne, jp23DayOne, jp23AmountOrder1},
			{jp23EntryThree, jp23DayOne, jp23AmountOrder3},
		},
	})
	requireJourneyEqual(j.t, "payments after the report", j.count(jp23PaymentsSQL), int64(3))
	requireJourneyEqual(j.t, "evidence messages after the report",
		j.count(`SELECT count(*) FROM payments.outbox WHERE event_type = $1`,
			paymentsmodule.PaymentClearedType), int64(3))
	read := j.readStatement(statement.Reference)
	requireJourneyEqual(j.t, "report lines", len(read.Lines), 3)
	for _, line := range read.Lines {
		requireJourneyEqual(j.t, "report line "+line.EntryReference, line.State, jp23MatchedState)
	}
	body := journeyBody(j.t, "open reconciliation", accounting.BankReconciliationRequest{
		BankAccount: jp23Clearing, From: jp23DayOne, To: jp23DayOne,
	})
	resp, err := j.a.do(j.t.Context(), http.MethodPost, accounting.BankReconciliationsPath,
		cast.TreasuryOfficer.Token, body, "jp23-reconciliation")
	if err != nil {
		j.t.Fatalf("open reconciliation: %v", err)
	}
	result := journeyDecodeResponse[accounting.BankReconciliation](j.t, "open reconciliation",
		resp, http.StatusOK)
	requireJourneyEqual(j.t, "matched report lines", len(result.Matched), 3)
	requireJourneyEqual(j.t, "unexplained", result.Unexplained, jp23Zero)
	requireJourneyEqual(j.t, "book balance", result.BookBalance, "1950.00")
	requireJourneyEqual(j.t, "bank balance", result.BankBalance, "1950.00")
	j.assertLiabilitiesSettled(j.orders[jp23AmountOrder1].LiabilityReference)
}

func (j *jp23Journey) assertLiabilitiesSettled(references ...string) {
	j.t.Helper()
	for _, reference := range references {
		path := strings.Replace(accounting.LiabilityPath, "{liability}", reference, 1)
		liability := journeyDecodeResponse[struct {
			Settlement string `json:"settlement"`
			Open       string `json:"open"`
		}](j.t, "read liability",
			journeyCall(j.t, j.a, "read liability", http.MethodGet, path, cast.LedgerMaker.Token, ""),
			http.StatusOK)
		requireJourneyEqual(j.t, "liability settlement", liability.Settlement, jp23SettledState)
		requireJourneyEqual(j.t, "liability open amount", liability.Open, jp23Zero)
	}
}

// Step 5: a report line no callback announced becomes one payment.
func (j *jp23Journey) reportCreatesOnePayment() {
	j.t.Helper()
	j.a.clock.Set(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	j.loadReport(jp23Report{
		Sequence: 2, Day: jp23DayTwo, Opening: "1950.00", Closing: "2025.00",
		Lines: []jp23ReportLine{{jp23EntryReport, jp23DayTwo, jp23AmountReport}},
	})
	payment := j.requirePayment(jp23EntryReport, jp23AmountReport)
	requireJourneyEqual(j.t, "MM-4 clearing account", payment.BankAccount, jp23Clearing)
	requireJourneyEqual(j.t, "payments after the unannounced line", j.count(jp23PaymentsSQL), int64(4))
	requireJourneyEqual(j.t, "provider events after the unannounced line",
		j.count(jp23StoredEventsSQL), int64(3))
}

func (j *jp23Journey) runWatch() {
	j.t.Helper()
	watch := paymentsmodule.ProviderSettlementWatch{
		Store: j.a.services.PaymentsStore, Pack: j.a.pack, Clock: j.a.clock,
	}
	if err := watch.RunDaily(j.t.Context(), "jp23"); err != nil {
		j.t.Fatalf("run provider settlement watch: %v", err)
	}
}

// Step 6: MM-5 is announced and never reported, so one alert names it.
func (j *jp23Journey) watchNamesMissingCallback() {
	j.t.Helper()
	j.accept(jp23EntryMissing, jp23AmountMissing, "")
	paymentFamilyDrain(j.t, j.a)
	j.requirePayment(jp23EntryMissing, jp23AmountMissing)
	j.a.clock.Set(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	j.loadReport(jp23Report{Sequence: 3, Day: jp23DayThree, Opening: "2025.00", Closing: "2025.00"})
	j.runWatch()
	requireJourneyEqual(j.t, "alerts inside the limit", j.count(jp23AlertTotalSQL), int64(0))
	j.a.clock.Set(time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC))
	j.loadReport(jp23Report{Sequence: 4, Day: jp23DayFour, Opening: "2025.00", Closing: "2025.00"})
	j.runWatch()
	j.runWatch()
	requireJourneyEqual(j.t, "alerts for MM-5", j.count(jp23AlertSQL, jp23EntryMissing), int64(1))
	requireJourneyEqual(j.t, "alerts in all", j.count(jp23AlertTotalSQL), int64(1))
}

type jp23ChannelView struct {
	Code  string `json:"code"`
	State string `json:"state"`
}

// Step 7: a callback after the sunset is kept, held in suspense and named.
func (j *jp23Journey) channelSunset() {
	j.t.Helper()
	j.a.clock.Set(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	j.accept(jp23EntryLate, jp23AmountLate, "")
	paymentFamilyDrain(j.t, j.a)
	payment := j.requirePayment(jp23EntryLate, jp23AmountLate)
	requireJourneyEqual(j.t, "late payment value day", payment.ValueOn, jp23NextMonthDay)
	items := journeyDecodeResponse[[]struct {
		Amount  string `json:"amount"`
		ValueOn string `json:"value_on"`
		Reason  string `json:"reason"`
	}](j.t, "unmatched queue", journeyCall(j.t, j.a, "unmatched queue", http.MethodGet,
		accounting.SuspenseItemsPath, cast.LedgerMaker.Token, ""), http.StatusOK)
	found := 0
	for _, item := range items {
		if item.Reason == jp23ReasonNoEffect {
			found++
			requireJourneyEqual(j.t, "unmatched amount", item.Amount, jp23AmountLate)
			requireJourneyEqual(j.t, "unmatched value day", item.ValueOn, jp23NextMonthDay)
		}
	}
	requireJourneyEqual(j.t, "unmatched items for the ended channel", found, 1)
	channels := journeyDecodeResponse[[]jp23ChannelView](j.t, "payment channels",
		journeyCall(j.t, j.a, "payment channels", http.MethodGet, paymentsmodule.PaymentChannelsPath,
			cast.PaymentsOfficer.Token, ""), http.StatusOK)
	states := map[string]string{}
	for _, channel := range channels {
		states[channel.Code] = channel.State
	}
	requireJourneyEqual(j.t, "ended channel", states[jp23Channel], countrypack.PaymentChannelStateEnded)
	requireJourneyEqual(j.t, "successor channel", states[jp23Successor],
		countrypack.PaymentChannelStateInEffect)
}

// ledgerAgreesWithPayments compares what Payments shows for the clearing
// account with the ledger's cash journal for it, to the cent.
func (j *jp23Journey) ledgerAgreesWithPayments() {
	j.t.Helper()
	paid := map[string]string{
		jp23EntryOne: jp23AmountOrder1, jp23EntryTwo: jp23AmountOrder2, jp23EntryThree: jp23AmountOrder3,
		jp23EntryReport: jp23AmountReport, jp23EntryMissing: jp23AmountMissing, jp23EntryLate: jp23AmountLate,
	}
	shown := j.clearedPayments()
	var amounts []string
	for entry, amount := range paid {
		payment, ok := shown[entry]
		if !ok || payment.Amount != amount {
			j.t.Fatalf("payment for %s = %+v, want %s", entry, payment, amount)
		}
		amounts = append(amounts, payment.Amount)
	}
	path := strings.Replace(accounting.CashJournalPath, "{bank_account}", jp23Clearing, 1)
	journal := journeyDecodeResponse[struct {
		Lines []struct {
			Side          string `json:"side"`
			Amount        string `json:"amount"`
			BankReference string `json:"bank_reference"`
		} `json:"lines"`
	}](j.t, "cash journal", journeyCall(j.t, j.a, "cash journal", http.MethodGet, path,
		cast.LedgerMaker.Token, ""), http.StatusOK)
	var booked []string
	for _, line := range journal.Lines {
		requireJourneyEqual(j.t, "cash line side "+line.BankReference, line.Side, "debit")
		requireJourneyEqual(j.t, "cash line amount "+line.BankReference, line.Amount, paid[line.BankReference])
		booked = append(booked, line.Amount)
	}
	requireJourneyEqual(j.t, "cash lines", len(booked), len(paid))
	requireJourneyEqual(j.t, "ledger total", j.sum(booked), j.sum(amounts))
}

func (j *jp23Journey) sum(amounts []string) string {
	j.t.Helper()
	var total int64
	for _, amount := range amounts {
		money, err := j.a.pack.Money(amount)
		if err != nil {
			j.t.Fatalf("parse %s: %v", amount, err)
		}
		total += money.MinorUnits()
	}
	money, err := domain.NewMoney(j.a.pack.Currency, j.a.pack.FractionalDigits, total)
	if err != nil {
		j.t.Fatalf("format total: %v", err)
	}
	return money.String()
}
