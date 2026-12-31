package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	problemTestReturnLine         = int64(50)
	problemTestUnknownEntry       = "E-UNKNOWN"
	problemTestReturnReason       = "AC01"
	problemTestProblemBody        = `{"class":"dishonoured","source_party":"taxpayer"}`
	problemTestNoSourceBody       = `{"class":"dishonoured"}`
	problemTestBadClassBody       = `{"class":"other","source_party":"taxpayer"}`
	problemTestProblemRef         = "PP-7"
	problemTestJournal            = "JRN-R"
	problemTestZeroAmount         = "0.00"
	problemTestReversedSchema     = "PaymentReversed"
	problemTestClosedSchema       = "PaymentProblemClosed"
	problemTestProblemEventAction = "payment_problem_reported"
)

type returnTestReader struct {
	account string
	lines   []StatementLine
}

func (r *returnTestReader) BookedLines(_ context.Context, account string,
	after int64,
) ([]StatementLine, error) {
	if account != r.account {
		return nil, nil
	}
	out := make([]StatementLine, 0, len(r.lines))
	for _, line := range r.lines {
		if line.ID > after {
			out = append(out, line)
		}
	}
	return out, nil
}

func returnStatementLine(id int64, original string) StatementLine {
	return StatementLine{
		ID: id, EntryReference: fmt.Sprintf("return-%d", id), ValueOn: paymentTestDay,
		AmountMinor: -12525, ReturnReasonCode: problemTestReturnReason,
		OriginalEntryReference: original, Returned: true,
	}
}

func problemTestService(t *testing.T, st *Store) (*PaymentService, *countrypack.Pack, clock.Clock) {
	t.Helper()
	pack, c := paymentTestPack(t)
	return NewPaymentService(PaymentDeps{Store: st, Pack: pack, Clock: c}), pack, c
}

func problemTestJobs(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock, reader StatementReader,
) *JobService {
	t.Helper()
	jobs, err := NewJobService(t.Context(), st, c)
	if err != nil {
		t.Fatal(err)
	}
	if err := jobs.ConfigureBankLines(pack, reader); err != nil {
		t.Fatal(err)
	}
	return jobs
}

func runBankJob(t *testing.T, jobs *JobService, label string) {
	t.Helper()
	if err := jobs.BankLines.RunDaily(t.Context(), label); err != nil {
		t.Fatalf("run %s: %v", label, err)
	}
}

func markOrderPaid(t *testing.T, st *Store) {
	t.Helper()
	if _, err := st.Exec(t.Context(), `UPDATE payments.payment_order
		SET state = $2 WHERE reference = $1`, clearTestPayRef, PaymentOrderStatePaid); err != nil {
		t.Fatalf("set order %s paid: %v", clearTestPayRef, err)
	}
}

func orderState(t *testing.T, st *Store) string {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.payment_order
		WHERE reference = $1`, clearTestPayRef).Scan(&state); err != nil {
		t.Fatalf("read order %s: %v", clearTestPayRef, err)
	}
	return state
}

func reportCount(t *testing.T, st *Store, payment string) int {
	t.Helper()
	return paymentCount(t, st, `SELECT count(*) FROM `+paymentProblemTable+`
		WHERE payment_reference = $1`, payment)
}

func reportState(t *testing.T, st *Store, part string) string {
	t.Helper()
	var state string
	err := st.QueryRow(t.Context(), `SELECT state FROM `+paymentProblemTable+`
		WHERE part_reference = $1`, part).Scan(&state)
	if err != nil {
		t.Fatalf("read report %s state: %v", part, err)
	}
	return state
}

func outboxCount(t *testing.T, st *Store, eventType, subject string) int {
	t.Helper()
	return paymentCount(t, st, `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`, eventType, subject)
}

func instructionCountFor(t *testing.T, st *Store, message, reference string) int {
	t.Helper()
	return paymentCount(t, st, `SELECT count(*) FROM payments.instruction
		WHERE message = $1 AND reference = $2`, message, reference)
}

func reversedProblemEvent(part string) delivery.Event {
	data := fmt.Sprintf(`{"schema_id":%q,"schema_version":1,"payment_reference":%q,
		"class":%q,"penalty_amount":%q,"journal_reference":%q}`,
		problemTestReversedSchema, part, PaymentProblemClassDishonoured,
		problemTestZeroAmount, problemTestJournal)
	return outcomeEvent(PaymentReversedAction, part, data)
}

func closedProblemEvent(part, outcome string) delivery.Event {
	data := fmt.Sprintf(`{"schema_id":%q,"schema_version":1,"payment_reference":%q,
		"problem_reference":%q,"outcome":%q}`,
		problemTestClosedSchema, part, problemTestProblemRef, outcome)
	return outcomeEvent(paymentProblemClosedAction, part, data)
}

func TestBankReturnReportsProblemAndIsIdempotent(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack, c := problemTestService(t, st)
	_, cleared := clearTestPayment(t, svc, paymentTestAmount, "")
	reader := &returnTestReader{account: paymentTestBank,
		lines: []StatementLine{returnStatementLine(problemTestReturnLine, clearTestBank)}}
	jobs := problemTestJobs(t, st, pack, c, reader)
	runBankJob(t, jobs, "return")
	part := cleared.Parts[0]
	assertPaymentStoredState(t, st, cleared.Reference, PaymentStateReturnReported)
	assertProblemReports(t, st, cleared.Reference, []string{part.Reference})
	assertProblemOutbox(t, st, part.Reference, 1)
	assertProblemOutboxLine(t, st, part.Reference, fmt.Sprintf("%d", problemTestReturnLine))
	assertInstructionState(t, st, part.Reference, InstructionStateSent)
	if got := paymentCount(t, st, `SELECT count(*) FROM history_record
		WHERE target = $1 AND action = $2`, cleared.Reference, paymentReturnReportedAction); got != 1 {
		t.Fatalf("return history = %d, want 1", got)
	}
	reader.lines = append(reader.lines, returnStatementLine(problemTestReturnLine+1, clearTestBank))
	runBankJob(t, jobs, "return-again")
	if got := reportCount(t, st, cleared.Reference); got != 1 {
		t.Fatalf("reports after repeat = %d, want 1", got)
	}
	if got := outboxCount(t, st, paymentcontract.TypePrefix+problemTestProblemEventAction, part.Reference); got != 1 {
		t.Fatalf("problem reports after repeat = %d, want 1", got)
	}
	if got := instructionCountFor(t, st, problemTestProblemEventAction, part.Reference); got != 1 {
		t.Fatalf("problem instructions after repeat = %d, want 1", got)
	}
}

func assertProblemReports(t *testing.T, st *Store, payment string, parts []string) {
	t.Helper()
	if got := reportCount(t, st, payment); got != len(parts) {
		t.Fatalf("reports = %d, want %d", got, len(parts))
	}
	for _, part := range parts {
		var class, source, state string
		err := st.QueryRow(t.Context(), `SELECT class, source_party, state FROM `+
			paymentProblemTable+` WHERE part_reference = $1 AND payment_reference = $2`,
			part, payment).Scan(&class, &source, &state)
		if err != nil || class != PaymentProblemClassDishonoured ||
			source != PaymentProblemSourceTaxpayer || state != paymentProblemStateReported {
			t.Fatalf("report %s = %s/%s/%s, %v", part, class, source, state, err)
		}
	}
}

func assertProblemOutbox(t *testing.T, st *Store, part string, want int) {
	t.Helper()
	if got := outboxCount(t, st, paymentcontract.TypePrefix+problemTestProblemEventAction, part); got != want {
		t.Fatalf("problem outbox for %s = %d, want %d", part, got, want)
	}
	var class, source string
	err := st.QueryRow(t.Context(), `SELECT data->>'class', data->>'source_party'
		FROM payments.outbox WHERE event_type = $1 AND subject = $2`,
		paymentcontract.TypePrefix+problemTestProblemEventAction, part).Scan(&class, &source)
	if err != nil || class != PaymentProblemClassDishonoured || source != PaymentProblemSourceTaxpayer {
		t.Fatalf("problem outbox payload = %s/%s, %v", class, source, err)
	}
}

func assertProblemOutboxLine(t *testing.T, st *Store, part, line string) {
	t.Helper()
	var version int
	var gotLine string
	err := st.QueryRow(t.Context(), `SELECT (data->>'schema_version')::int,
		coalesce(data->>'statement_line_reference', '')
		FROM payments.outbox WHERE event_type = $1 AND subject = $2`,
		paymentcontract.TypePrefix+problemTestProblemEventAction, part).Scan(&version, &gotLine)
	if err != nil || version != 2 || gotLine != line {
		t.Fatalf("problem outbox schema = version %d line %q, want version 2 line %q, %v",
			version, gotLine, line, err)
	}
}

func assertManualProblemOutboxV1(t *testing.T, st *Store, part string) {
	t.Helper()
	var version int
	var line string
	err := st.QueryRow(t.Context(), `SELECT (data->>'schema_version')::int,
		coalesce(data->>'statement_line_reference', '')
		FROM payments.outbox WHERE event_type = $1 AND subject = $2`,
		paymentcontract.TypePrefix+problemTestProblemEventAction, part).Scan(&version, &line)
	if err != nil || version != 1 || line != "" {
		t.Fatalf("manual problem outbox schema = version %d line %q, want version 1 without line, %v",
			version, line, err)
	}
}

func assertInstructionState(t *testing.T, st *Store, reference, want string) {
	t.Helper()
	var state string
	err := st.QueryRow(t.Context(), `SELECT state FROM payments.instruction
		WHERE message = $1 AND reference = $2`, problemTestProblemEventAction, reference).Scan(&state)
	if err != nil || state != want {
		t.Fatalf("instruction %s state = %q, %v; want %q", reference, state, err, want)
	}
}

func TestBankReturnTwoPartsReversesOnlyWhenAllReversed(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack, c := problemTestService(t, st)
	insertClearTestOrder(t, st, clearTestOrderSpec{
		Reference: clearTestPayRef, Kind: PaymentOrderKindComposed, Account: clearTestAccount,
		Registration: clearTestRegistration, TaxType: clearTestTaxType,
		Currency: pack.Currency, AmountMinor: 100000,
		Lines: []clearTestLineSpec{
			{Liability: clearTestLiability, Account: clearTestAccount,
				Registration: clearTestRegistration, TaxType: clearTestTaxType, AmountMinor: 70000},
			{Liability: clearTestSecond, Account: "ACC-2", Registration: "REG-2",
				TaxType: "income_tax", AmountMinor: 30000},
		},
	})
	_, cleared := clearTestPayment(t, svc, "1000.00", clearTestPayRef)
	if len(cleared.Parts) != 2 {
		t.Fatalf("cleared parts = %+v", cleared.Parts)
	}
	markOrderPaid(t, st)
	reader := &returnTestReader{account: paymentTestBank,
		lines: []StatementLine{returnStatementLine(problemTestReturnLine, clearTestBank)}}
	jobs := problemTestJobs(t, st, pack, c, reader)
	runBankJob(t, jobs, "return")
	parts := []string{cleared.Parts[0].Reference, cleared.Parts[1].Reference}
	assertPaymentStoredState(t, st, cleared.Reference, PaymentStateReturnReported)
	assertProblemReports(t, st, cleared.Reference, parts)
	for _, part := range parts {
		assertProblemOutboxLine(t, st, part, fmt.Sprintf("%d", problemTestReturnLine))
	}
	consumer := NewPaymentOutcomeConsumer(st, pack, c, nil, nil)
	consumeOutcome(t, consumer, reversedProblemEvent(parts[0]))
	if got := reportState(t, st, parts[0]); got != paymentProblemStateReversed {
		t.Fatalf("first part report state = %q", got)
	}
	assertPaymentStoredState(t, st, cleared.Reference, PaymentStateReturnReported)
	if got := orderState(t, st); got != PaymentOrderStatePaid {
		t.Fatalf("order after first reversal = %q, want paid", got)
	}
	if got := outboxCount(t, st, PaymentReturnNotifiedType, cleared.Reference); got != 0 {
		t.Fatalf("early return notices = %d, want 0", got)
	}
	consumeOutcome(t, consumer, reversedProblemEvent(parts[1]))
	assertPaymentStoredState(t, st, cleared.Reference, PaymentStateReversed)
	if got := orderState(t, st); got != PaymentOrderStateIssued {
		t.Fatalf("order after all reversals = %q, want issued", got)
	}
	assertReturnNotice(t, st, cleared.Reference, 1)
	consumeOutcome(t, consumer, reversedProblemEvent(parts[1]))
	assertReturnNotice(t, st, cleared.Reference, 1)
	consumeOutcome(t, consumer, closedProblemEvent(parts[1], paymentProblemOutcomeReversed))
	if got := reportState(t, st, parts[1]); got != paymentProblemStateClosed {
		t.Fatalf("closed report state = %q", got)
	}
	assertPaymentStoredState(t, st, cleared.Reference, PaymentStateReversed)
}

func assertReturnNotice(t *testing.T, st *Store, payment string, want int) {
	t.Helper()
	if got := outboxCount(t, st, PaymentReturnNotifiedType, payment); got != want {
		t.Fatalf("return notices = %d, want %d", got, want)
	}
	if want == 0 {
		return
	}
	var schemaID, class, source string
	var version int
	err := st.QueryRow(t.Context(), `SELECT data->>'schema_id', (data->>'schema_version')::int,
		data->>'class', data->>'source_party' FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`, PaymentReturnNotifiedType, payment).
		Scan(&schemaID, &version, &class, &source)
	if err != nil || schemaID != SchemaPaymentReturnNotified || version != 1 ||
		class != PaymentProblemClassDishonoured || source != PaymentProblemSourceTaxpayer {
		t.Fatalf("return notice payload = %s/%d/%s/%s, %v", schemaID, version, class, source, err)
	}
}

func TestPaymentReversedReopensSingleOrderAndNotifiesOnce(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack, c := problemTestService(t, st)
	insertClearTestOrder(t, st, clearTestOrderSpec{
		Reference: clearTestPayRef, Kind: PaymentOrderKindLiability,
		Liability: clearTestLiability, Account: clearTestAccount,
		Registration: clearTestRegistration, TaxType: clearTestTaxType,
		Currency: pack.Currency, AmountMinor: 12525,
	})
	_, cleared := clearTestPayment(t, svc, paymentTestAmount, clearTestPayRef)
	markOrderPaid(t, st)
	reader := &returnTestReader{account: paymentTestBank,
		lines: []StatementLine{returnStatementLine(problemTestReturnLine, clearTestBank)}}
	runBankJob(t, problemTestJobs(t, st, pack, c, reader), "return")
	consumer := NewPaymentOutcomeConsumer(st, pack, c, nil, nil)
	part := cleared.Parts[0].Reference
	consumeOutcome(t, consumer, reversedProblemEvent(part))
	assertPaymentStoredState(t, st, cleared.Reference, PaymentStateReversed)
	if got := orderState(t, st); got != PaymentOrderStateIssued {
		t.Fatalf("reopened order = %q, want issued", got)
	}
	assertReturnNotice(t, st, cleared.Reference, 1)
	consumeOutcome(t, consumer, reversedProblemEvent(part))
	assertReturnNotice(t, st, cleared.Reference, 1)
}

func TestPaymentReversedReopensOrderFromLatestSettlementFact(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack, c := problemTestService(t, st)
	insertClearTestOrder(t, st, clearTestOrderSpec{
		Reference: clearTestPayRef, Kind: PaymentOrderKindLiability,
		Liability: clearTestLiability, Account: clearTestAccount,
		Registration: clearTestRegistration, TaxType: clearTestTaxType,
		Currency: pack.Currency, AmountMinor: 12525,
	})
	_, cleared := clearTestPayment(t, svc, paymentTestAmount, clearTestPayRef)
	markOrderPaid(t, st)
	if _, err := st.Exec(t.Context(), `UPDATE payments.payment_order
		SET amount_minor=0, open_by_component='{}'::jsonb WHERE reference=$1`, clearTestPayRef); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.liability_fact
		(liability_reference, account_reference, registration_reference, tax_type,
		 currency, origin, period_start, period_end, due_date, settlement,
		 open_by_component, revision)
		VALUES ($1,$2,$3,$4,$5,'return','2026-01-01','2026-02-01','2026-02-25',
		 'open','{"TAXLB":"125.25"}',3)`,
		clearTestLiability, clearTestAccount, clearTestRegistration, clearTestTaxType, pack.Currency); err != nil {
		t.Fatal(err)
	}
	reader := &returnTestReader{account: paymentTestBank,
		lines: []StatementLine{returnStatementLine(problemTestReturnLine, clearTestBank)}}
	runBankJob(t, problemTestJobs(t, st, pack, c, reader), "return")
	consumer := NewPaymentOutcomeConsumer(st, pack, c, nil, nil)
	consumeOutcome(t, consumer, reversedProblemEvent(cleared.Parts[0].Reference))
	var state, open string
	var amount int64
	var accountRevision, revision int
	err := st.QueryRow(t.Context(), `SELECT state, amount_minor, open_by_component->>'TAXLB',
		account_revision, revision FROM payments.payment_order WHERE reference=$1`, clearTestPayRef).
		Scan(&state, &amount, &open, &accountRevision, &revision)
	if err != nil || state != PaymentOrderStateIssued || amount != 12525 || open != "125.25" ||
		accountRevision != 3 || revision != 2 {
		t.Fatalf("reopened order = %s/%d/%s account=%d revision=%d, %v",
			state, amount, open, accountRevision, revision, err)
	}
}

func TestReopenOrderSkipsMissingReferencesAndNonLiabilityOrders(t *testing.T) {
	t.Parallel()
	if err := reopenPaymentOrders(t.Context(), nil, nil, nil, problemReportCommand{}, " "); err != nil {
		t.Fatalf("blank order reference = %v", err)
	}
	order := storedPaymentOrder{Reference: "RF-ORDER", State: PaymentOrderStatePaid}
	got, changed, err := reopenOrderFromStoredFact(t.Context(), nil, order, nil, historyInstant)
	if err != nil || changed || got.Reference != order.Reference || got.State != order.State {
		t.Fatalf("non-liability reopen = %+v, %t, %v", got, changed, err)
	}
}

func TestPaymentProblemClosedWithoutReversalClearsPayment(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack, c := problemTestService(t, st)
	insertClearTestOrder(t, st, clearTestOrderSpec{
		Reference: clearTestPayRef, Kind: PaymentOrderKindLiability,
		Liability: clearTestLiability, Account: clearTestAccount,
		Registration: clearTestRegistration, TaxType: clearTestTaxType,
		Currency: pack.Currency, AmountMinor: 12525,
	})
	_, cleared := clearTestPayment(t, svc, paymentTestAmount, clearTestPayRef)
	markOrderPaid(t, st)
	reader := &returnTestReader{account: paymentTestBank,
		lines: []StatementLine{returnStatementLine(problemTestReturnLine, clearTestBank)}}
	runBankJob(t, problemTestJobs(t, st, pack, c, reader), "return")
	consumer := NewPaymentOutcomeConsumer(st, pack, c, nil, nil)
	part := cleared.Parts[0].Reference
	consumeOutcome(t, consumer, closedProblemEvent(part, paymentProblemOutcomeNoReversal))
	assertPaymentStoredState(t, st, cleared.Reference, PaymentStateCleared)
	if got := orderState(t, st); got != PaymentOrderStatePaid {
		t.Fatalf("order after no-reversal close = %q, want paid", got)
	}
	if got := reportState(t, st, part); got != paymentProblemStateClosed {
		t.Fatalf("report after no-reversal close = %q", got)
	}
	assertReturnNotice(t, st, cleared.Reference, 0)
	consumeOutcome(t, consumer, closedProblemEvent(part, paymentProblemOutcomeNoReversal))
	assertPaymentStoredState(t, st, cleared.Reference, PaymentStateCleared)
}

func clearedEntryPayment(t *testing.T, svc *PaymentService, entry string) Payment {
	t.Helper()
	req := bankPaymentRequest()
	req.EntryReference = entry
	created := recordPayment(t, svc, req)
	cleared, err := svc.Clear(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference)
	if err != nil {
		t.Fatalf("clear %s: %v", entry, err)
	}
	return cleared
}

func TestManualProblemReportEndpoint(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _, _ := problemTestService(t, st)
	cleared := clearedEntryPayment(t, svc, "E-MANUAL-1")
	handler := NewPaymentHandler(svc)
	path := problemReportURL(cleared.Reference)
	rec := payoutHTTP(t, handler, paymentTestReader(), http.MethodPost, path, problemTestProblemBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("manual report = %d %s", rec.Code, rec.Body)
	}
	var view Payment
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode manual report: %v", err)
	}
	if view.State != PaymentStateReturnReported || view.Reference != cleared.Reference {
		t.Fatalf("manual report view = %+v", view)
	}
	part := cleared.Parts[0].Reference
	assertProblemReports(t, st, cleared.Reference, []string{part})
	assertInstructionState(t, st, part, InstructionStateSent)
	assertProblemOutbox(t, st, part, 1)
	assertManualProblemOutboxV1(t, st, part)
	assertManualReportRefusals(t, st, svc, handler)
}

func problemReportURL(payment string) string {
	return strings.Replace(PaymentProblemReportPath, "{payment}", payment, 1)
}

func assertManualReportRefusals(t *testing.T, st *Store, svc *PaymentService,
	handler http.Handler,
) {
	t.Helper()
	received := recordPayment(t, svc, RecordPaymentRequest{
		Channel: paymentTestChannel, BankAccount: paymentTestBank, ValueOn: paymentTestDay,
		Amount: paymentTestAmount, PayerReference: paymentTestPayer, EntryReference: "E-RECEIVED",
	})
	rec := payoutHTTP(t, handler, paymentTestReader(), http.MethodPost,
		problemReportURL(received.Reference), problemTestProblemBody)
	assertPaymentCancelProblem(t, rec, http.StatusConflict, paymentStatePointer,
		string(domain.ReasonPaymentNotCleared))
	cleared := clearedEntryPayment(t, svc, "E-MANUAL-2")
	path := problemReportURL(cleared.Reference)
	rec = payoutHTTP(t, handler, paymentTestReader(), http.MethodPost, path, problemTestNoSourceBody)
	assertPaymentCancelProblem(t, rec, http.StatusUnprocessableEntity,
		paymentProblemSourcePartyPointer, paymentProblemSourcePartyRequired)
	rec = payoutHTTP(t, handler, paymentTestReader(), http.MethodPost, path, problemTestBadClassBody)
	assertPaymentCancelProblem(t, rec, http.StatusUnprocessableEntity,
		paymentProblemClassPointer, paymentProblemClassUnknown)
	cashier := auth.Principal{ID: "cashier-1", Roles: []auth.Role{RoleCashier}}
	rec = payoutHTTP(t, handler, cashier, http.MethodPost, path, problemTestProblemBody)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "role_missing") {
		t.Fatalf("cashier report = %d %s", rec.Code, rec.Body)
	}
	rec = payoutHTTP(t, handler, paymentTestReader(), http.MethodPost,
		problemReportURL("missing"), problemTestProblemBody)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown report = %d %s", rec.Code, rec.Body)
	}
	if got := reportCount(t, st, cleared.Reference); got != 0 {
		t.Fatalf("refused report created %d rows", got)
	}
}

func TestBankReturnUnknownEntryLeavesNoReport(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack, c := problemTestService(t, st)
	_, cleared := clearTestPayment(t, svc, paymentTestAmount, "")
	reader := &returnTestReader{account: paymentTestBank,
		lines: []StatementLine{returnStatementLine(problemTestReturnLine, problemTestUnknownEntry)}}
	runBankJob(t, problemTestJobs(t, st, pack, c, reader), "unknown-return")
	assertPaymentStoredState(t, st, cleared.Reference, PaymentStateCleared)
	if got := reportCount(t, st, cleared.Reference); got != 0 {
		t.Fatalf("unknown return reports = %d, want 0", got)
	}
	if got := paymentCount(t, st, `SELECT count(*) FROM payments.bank_line
		WHERE outcome = 'return' AND entry_reference = $1`, "return-50"); got != 1 {
		t.Fatalf("unmatched return rows = %d, want 1", got)
	}
}

func TestPaymentProblemRequestValidationAndStateMachine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		req        PaymentProblemReportRequest
		pointer    string
		reason     string
		normalised string
	}{
		{"valid dishonoured", PaymentProblemReportRequest{Class: " dishonoured ", SourceParty: " taxpayer "},
			"", "", "dishonoured/taxpayer"},
		{"valid authority", PaymentProblemReportRequest{Class: "unclaimed", SourceParty: "authority"},
			"", "", "unclaimed/authority"},
		{"unknown class", PaymentProblemReportRequest{Class: "other", SourceParty: "taxpayer"},
			paymentProblemClassPointer, paymentProblemClassUnknown, ""},
		{"missing source", PaymentProblemReportRequest{Class: "dishonoured"},
			paymentProblemSourcePartyPointer, paymentProblemSourcePartyRequired, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := normalizePaymentProblemRequest(tc.req)
			issues := validatePaymentProblemRequest(req)
			if tc.reason == "" {
				if len(issues) != 0 || req.Class+"/"+req.SourceParty != tc.normalised {
					t.Fatalf("validation = %+v, req = %+v", issues, req)
				}
				return
			}
			if len(issues) != 1 || issues[0].Pointer != tc.pointer || issues[0].Reason != tc.reason {
				t.Fatalf("validation = %+v", issues)
			}
		})
	}
	err := paymentNotClearedError()
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) || conflict.Conflict().Reason != domain.ReasonPaymentNotCleared ||
		conflict.Conflict().Pointer != paymentStatePointer {
		t.Fatalf("not-cleared error = %#v", err)
	}
}

func TestProblemReportStateTransitions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		current, desired, next string
		changed                bool
		wantErr                bool
	}{
		{"reported", "reported", "reported", false, false},
		{"reported", "reversed", "reversed", true, false},
		{"reported", "closed", "closed", true, false},
		{"reversed", "closed", "closed", true, false},
		{"closed", "reversed", "closed", false, false},
		{"closed", "closed", "closed", false, false},
		{"reversed", "reported", "reversed", false, true},
	} {
		t.Run(tc.current+"-"+tc.desired, func(t *testing.T) {
			t.Parallel()
			next, changed, err := problemReportNextState(tc.current, tc.desired)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrMalformedPayload) || changed || next != tc.current {
					t.Fatalf("transition = %q/%t/%v, want error", next, changed, err)
				}
				return
			}
			if err != nil || next != tc.next || changed != tc.changed {
				t.Fatalf("transition = %q/%t/%v, want %q/%t", next, changed, err, tc.next, tc.changed)
			}
		})
	}
}

func TestPaymentProblemDecodersRejectMalformedEvents(t *testing.T) {
	t.Parallel()
	validReversed := reversedProblemEvent("part-1")
	if _, err := decodePaymentReversed(validReversed); err != nil {
		t.Fatalf("valid reversed event = %v", err)
	}
	validClosed := closedProblemEvent("part-1", paymentProblemOutcomeNoReversal)
	if _, err := decodeProblemClosed(validClosed); err != nil {
		t.Fatalf("valid closed event = %v", err)
	}
	assertDecoderRefusals(t, decodePaymentReversed, "PaymentReversed", []string{
		`{`,
		`{"schema_id":"Wrong","schema_version":1}`,
		`{"schema_id":"PaymentReversed","schema_version":1,"payment_reference":"other","class":"dishonoured","penalty_amount":"0.00","journal_reference":"JRN-1"}`,
		`{"schema_id":"PaymentReversed","schema_version":1,"payment_reference":"part-1","class":"dishonoured","penalty_amount":"0.00","journal_reference":""}`,
	}, "part-1")
	assertDecoderRefusals(t, decodeProblemClosed, "PaymentProblemClosed", []string{
		`{`,
		`{"schema_id":"Wrong","schema_version":1}`,
		`{"schema_id":"PaymentProblemClosed","schema_version":1,"payment_reference":"other","problem_reference":"PP-1","outcome":"no_reversal"}`,
		`{"schema_id":"PaymentProblemClosed","schema_version":1,"payment_reference":"part-1","problem_reference":"","outcome":"no_reversal"}`,
		`{"schema_id":"PaymentProblemClosed","schema_version":1,"payment_reference":"part-1","problem_reference":"PP-1","outcome":"other"}`,
	}, "part-1")
}

func assertDecoderRefusals[T any](t *testing.T, decode func(delivery.Event) (T, error),
	schema string, bodies []string, subject string,
) {
	t.Helper()
	for _, body := range bodies {
		event := delivery.Event{
			ID: "evt", Source: accountingcontract.Source,
			Type: accountingcontract.EventType("x"), Subject: subject, Data: []byte(body),
		}
		if _, err := decode(event); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("%s decode %s = %v, want malformed", schema, body, err)
		}
	}
}

func TestPaymentProblemConsumerWithoutReport(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack, c := problemTestService(t, st)
	consumer := NewPaymentOutcomeConsumer(st, pack, c, nil, nil)
	cleared := clearedEntryPayment(t, svc, "E-NO-REPORT-1")
	consumeOutcome(t, consumer, reversedProblemEvent(cleared.Parts[0].Reference))
	assertPaymentStoredState(t, st, cleared.Reference, PaymentStateReversed)
	assertReturnNotice(t, st, cleared.Reference, 1)
	closed := clearedEntryPayment(t, svc, "E-NO-REPORT-2")
	consumeOutcome(t, consumer, closedProblemEvent(closed.Parts[0].Reference,
		paymentProblemOutcomeNoReversal))
	assertPaymentStoredState(t, st, closed.Reference, PaymentStateCleared)
}

func TestPaymentProblemHandlerErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _, _ := problemTestService(t, st)
	cleared := clearedEntryPayment(t, svc, "E-HANDLER")
	handler := NewPaymentHandler(svc)
	path := problemReportURL(cleared.Reference)
	rec := payoutHTTP(t, handler, paymentTestReader(), http.MethodGet, path, "")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET problem report = %d %s", rec.Code, rec.Body)
	}
	rec = payoutHTTP(t, handler, paymentTestReader(), http.MethodPost, path, "{")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed problem report = %d %s", rec.Code, rec.Body)
	}
	_, err := svc.ReportProblem(t.Context(), paymentTestReader(), "blank",
		"  ", PaymentProblemReportRequest{Class: PaymentProblemClassDishonoured,
			SourceParty: PaymentProblemSourceTaxpayer})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank reference error = %v", err)
	}
	unavailable := &PaymentService{}
	_, err = unavailable.ReportProblem(t.Context(), paymentTestReader(), "req", "any",
		PaymentProblemReportRequest{})
	if !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable service error = %v", err)
	}
}

func TestPaymentProblemConsumerIgnoresUnknownParts(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	_, pack, c := problemTestService(t, st)
	consumer := NewPaymentOutcomeConsumer(st, pack, c, nil, nil)
	consumeOutcome(t, consumer, reversedProblemEvent("missing-part"))
	consumeOutcome(t, consumer, closedProblemEvent("missing-part", paymentProblemOutcomeNoReversal))
}

type errScanner struct {
	err error
}

func (s errScanner) Scan(...any) error { return s.err }

func TestPaymentProblemScanAndUpdateErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _, _ := problemTestService(t, st)
	if _, err := scanProblemReport(errScanner{err: errors.New("scan failed")}); err == nil {
		t.Fatal("scan error was ignored")
	}
	if _, err := scanProblemReport(errScanner{err: pgx.ErrNoRows}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing report scan = %v", err)
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := insertProblemReport(ctx, tx, storedPaymentProblemReport{
			PaymentReference: "missing-payment", PartReference: "missing-part",
			PartNumber: 1, Class: PaymentProblemClassDishonoured,
			SourceParty: PaymentProblemSourceTaxpayer, State: paymentProblemStateReported,
			Revision: 1, CreatedAt: historyInstant, UpdatedAt: historyInstant,
		})
		return err
	})
	if err == nil {
		t.Fatal("report for a missing payment was inserted")
	}
	reported := clearedEntryPayment(t, svc, "E-SCAN-UPDATE")
	if _, err := svc.ReportProblem(t.Context(), paymentTestReader(), "req", reported.Reference,
		PaymentProblemReportRequest{Class: PaymentProblemClassDishonoured,
			SourceParty: PaymentProblemSourceTaxpayer}); err != nil {
		t.Fatalf("report payment: %v", err)
	}
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		current, found, err := lockProblemReportByPart(ctx, tx, reported.Parts[0].Reference)
		if err != nil || !found {
			return errors.New("problem report missing")
		}
		current.Revision += 5
		_, err = updateProblemReportState(ctx, tx, current, paymentProblemStateClosed, historyInstant)
		return err
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale report update = %v, want conflict", err)
	}
}

func TestPaymentProblemReportTransactionErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack, c := problemTestService(t, st)
	cleared := clearedEntryPayment(t, svc, "E-TX-ERRORS")
	command := problemReportCommand{
		actor: paymentTestReader(), requestID: "tx-errors", now: historyInstant,
		problem: paymentcontract.Problem{
			Class: PaymentProblemClassDishonoured, SourceParty: PaymentProblemSourceTaxpayer,
		},
	}
	if runProblemTx(t, st, svc, cleared.Reference, command,
		func(row *storedPayment) { row.Currency = "" }) == nil {
		t.Fatal("invalid payment view accepted")
	}
	if runProblemTx(t, st, svc, cleared.Reference, command,
		func(row *storedPayment) { row.Outcomes[0].Reference = "missing-part" }) == nil {
		t.Fatal("report with missing part inserted")
	}
	if runProblemTx(t, st, svc, cleared.Reference, command,
		func(row *storedPayment) { row.Revision = 99 }) == nil {
		t.Fatal("stale payment revision updated")
	}
	assertProblemInstructionConflict(t, st, svc)
	assertProblemRecordStateRejectsBadTarget(t, st, svc, pack, c, command)
}

func runProblemTx(t *testing.T, st *Store, svc *PaymentService, reference string,
	command problemReportCommand, mutate func(*storedPayment),
) error {
	t.Helper()
	return st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockPaymentByReference(ctx, tx, reference)
		if err != nil || !found {
			return errors.New("cleared payment missing")
		}
		mutate(&row)
		_, err = reportPaymentProblemTx(ctx, tx, svc.writer, command, row)
		return err
	})
}

func assertProblemInstructionConflict(t *testing.T, st *Store, svc *PaymentService) {
	t.Helper()
	conflict := clearedEntryPayment(t, svc, "E-TX-CONFLICT")
	part := conflict.Parts[0].Reference
	payload := problemReportPayload(part, PaymentProblemClassDishonoured, "authority", "")
	appendInstructionInTx(t.Context(), t, st, historyInstant, InstructionRequest{
		Message: paymentProblemReportedAction, Reference: part, Payload: payload,
	})
	_, err := svc.ReportProblem(t.Context(), paymentTestReader(), "conflict", conflict.Reference,
		PaymentProblemReportRequest{Class: PaymentProblemClassDishonoured,
			SourceParty: PaymentProblemSourceTaxpayer})
	if err == nil {
		t.Fatal("conflicting problem instruction reference accepted")
	}
	assertPaymentStoredState(t, st, conflict.Reference, PaymentStateCleared)
	if got := reportCount(t, st, conflict.Reference); got != 0 {
		t.Fatalf("conflicting report rows = %d, want 0", got)
	}
}

func assertProblemRecordStateRejectsBadTarget(t *testing.T, st *Store, svc *PaymentService,
	pack *countrypack.Pack, c clock.Clock, command problemReportCommand,
) {
	t.Helper()
	reported := clearedEntryPayment(t, svc, "E-TX-DESIRED")
	if _, err := svc.ReportProblem(t.Context(), paymentTestReader(), "desired", reported.Reference,
		PaymentProblemReportRequest{Class: PaymentProblemClassDishonoured,
			SourceParty: PaymentProblemSourceTaxpayer}); err != nil {
		t.Fatalf("report payment: %v", err)
	}
	consumer := NewPaymentOutcomeConsumer(st, pack, c, nil, nil)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := consumer.recordProblemReportState(ctx, tx,
			reported.Parts[0].Reference, "unknown", command, historyInstant)
		return err
	})
	if !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("unknown report target = %v", err)
	}
}

func TestPaymentProblemOutcomeEdgeStates(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack, c := problemTestService(t, st)
	consumer := NewPaymentOutcomeConsumer(st, pack, c, nil, nil)
	cancelled := clearedEntryPayment(t, svc, "E-EDGE-CANCEL")
	if _, err := st.Exec(t.Context(), `UPDATE payments.payment SET state = $2
		WHERE reference = $1`, cancelled.Reference, PaymentStateCancelled); err != nil {
		t.Fatalf("cancel payment: %v", err)
	}
	if err := consumer.Consume(t.Context(), reversedProblemEvent(cancelled.Parts[0].Reference)); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("cancelled payment reversal error = %v", err)
	}
	assertPaymentStoredState(t, st, cancelled.Reference, PaymentStateCancelled)
	orderPayment := clearedOrderEntryPayment(t, svc, "E-EDGE-ORDER", "ORDER-MISSING")
	consumeOutcome(t, consumer, reversedProblemEvent(orderPayment.Parts[0].Reference))
	assertPaymentStoredState(t, st, orderPayment.Reference, PaymentStateReversed)
	assertReturnNotice(t, st, orderPayment.Reference, 1)
}

func clearedOrderEntryPayment(t *testing.T, svc *PaymentService, entry, orderReference string) Payment {
	t.Helper()
	req := bankPaymentRequest()
	req.EntryReference = entry
	req.PaymentReference = orderReference
	created := recordPayment(t, svc, req)
	cleared, err := svc.Clear(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference)
	if err != nil || len(cleared.Parts) != 1 {
		t.Fatalf("clear %s = %+v, %v", entry, cleared, err)
	}
	return cleared
}

func TestPaymentProblemNoReversalWaitsForEveryPart(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack, c := problemTestService(t, st)
	reader := &returnTestReader{account: paymentTestBank}
	first := twoPartProblemPayment(t, st, svc, pack, "E-MULTI-A", "ORDER-MULTI-A")
	reader.lines = append(reader.lines, returnStatementLine(60, "E-MULTI-A"))
	jobs := problemTestJobs(t, st, pack, c, reader)
	runBankJob(t, jobs, "multi-a")
	consumer := NewPaymentOutcomeConsumer(st, pack, c, nil, nil)
	consumeOutcome(t, consumer, reversedProblemEvent(first.Parts[0].Reference))
	consumeOutcome(t, consumer, closedProblemEvent(first.Parts[1].Reference,
		paymentProblemOutcomeNoReversal))
	assertPaymentStoredState(t, st, first.Reference, PaymentStateReturnReported)
	second := twoPartProblemPayment(t, st, svc, pack, "E-MULTI-B", "ORDER-MULTI-B")
	reader.lines = append(reader.lines, returnStatementLine(61, "E-MULTI-B"))
	runBankJob(t, jobs, "multi-b")
	consumeOutcome(t, consumer, closedProblemEvent(second.Parts[0].Reference,
		paymentProblemOutcomeNoReversal))
	assertPaymentStoredState(t, st, second.Reference, PaymentStateReturnReported)
	consumeOutcome(t, consumer, closedProblemEvent(second.Parts[1].Reference,
		paymentProblemOutcomeNoReversal))
	assertPaymentStoredState(t, st, second.Reference, PaymentStateCleared)
	assertReturnNotice(t, st, first.Reference, 0)
	assertReturnNotice(t, st, second.Reference, 0)
}

func twoPartProblemPayment(t *testing.T, st *Store, svc *PaymentService,
	pack *countrypack.Pack, entry, orderReference string,
) Payment {
	t.Helper()
	insertClearTestOrder(t, st, clearTestOrderSpec{
		Reference: orderReference, Kind: PaymentOrderKindComposed, Account: clearTestAccount,
		Registration: clearTestRegistration, TaxType: clearTestTaxType,
		Currency: pack.Currency, AmountMinor: 100000,
		Lines: []clearTestLineSpec{
			{Liability: clearTestLiability, Account: clearTestAccount,
				Registration: clearTestRegistration, TaxType: clearTestTaxType, AmountMinor: 70000},
			{Liability: clearTestSecond, Account: "ACC-2", Registration: "REG-2",
				TaxType: "income_tax", AmountMinor: 30000},
		},
	})
	req := bankPaymentRequest()
	req.EntryReference = entry
	req.Amount = "1000.00"
	req.PaymentReference = orderReference
	created := recordPayment(t, svc, req)
	cleared, err := svc.Clear(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference)
	if err != nil || len(cleared.Parts) != 2 {
		t.Fatalf("clear %s = %+v, %v", entry, cleared, err)
	}
	return cleared
}
