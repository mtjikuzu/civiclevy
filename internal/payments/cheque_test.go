package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	chequeTestAmount     = "500.00"
	chequeTestDrawer     = "Example drawer"
	chequeTestDrawerBank = "example_bank"
	chequeTestNumber     = "000123"
	chequeTestKind       = "crossed"
	chequeTestMaturity   = "2026-12-20"
	chequeTestReason     = "insufficient_funds"
	chequeTestDishonour  = "req-dishonour"
	chequeBlockDrawer    = "Example taxpayer"
	chequeStoppedReason  = "payment_stopped"
)

func counterChequeBody(session, amount, reference, number string) string {
	return counterChequeBodyFor(session, amount, reference, chequeTestDrawerBank, number)
}

func counterChequeBodyFor(session, amount, reference, drawerBank, number string) string {
	return fmt.Sprintf(`{"session":%q,"mode":"cheque","amount":%q,"reference":%q,`+
		`"drawer":%q,"drawer_bank":%q,"cheque_number":%q,"kind":%q,"maturity_day":%q}`,
		session, amount, reference, chequeTestDrawer, drawerBank,
		number, chequeTestKind, chequeTestMaturity)
}

func recordCounterCheque(t *testing.T, h http.Handler, session, reference string) CounterPayment {
	t.Helper()
	rec := tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterChequeBody(session, chequeTestAmount, reference, chequeTestNumber))
	return decodeCounterPayment(t, rec)
}

func decodeCheque(t *testing.T, rec *httptest.ResponseRecorder) Cheque {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("cheque answer = %d %s, want 200", rec.Code, rec.Body)
	}
	var view Cheque
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func assertDepositedChequeView(t *testing.T, view Cheque, payment, reference string) {
	t.Helper()
	if view.Payment != payment || view.PaymentReference != reference ||
		view.Amount != chequeTestAmount || view.Drawer != chequeTestDrawer ||
		view.DrawerBank != chequeTestDrawerBank || view.ChequeNumber != chequeTestNumber ||
		view.Kind != chequeTestKind || view.MaturityDay != chequeTestMaturity ||
		view.State != string(ChequeStateDeposited) || view.Revision != 2 {
		t.Fatalf("cheque = %+v", view)
	}
}

func TestCounterPaymentChequeRecordsDepositedChequeAndRefusesDuplicate(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	_, session := openCounterSession(t, st, pack, c)
	_, counterHandler := counterPaymentTestService(t, st, pack, c)
	reference := counterReferenceFor(t, pack, 1)
	payment := recordCounterCheque(t, counterHandler, session.Reference, reference)
	assertCounterPaymentRecorded(t, st, pack, payment, counterRecordedWant{
		session: session, reference: reference, mode: "cheque", amount: chequeTestAmount,
	})
	chequeSvc := NewChequeService(ChequeDeps{Store: st, Pack: pack, Clock: c})
	chequeHandler := NewChequeHandler(chequeSvc)
	view := assertChequeReads(t, chequeHandler, payment.Reference, reference)
	assertChequeServiceRefusals(t, chequeSvc, view.Reference)
	assertChequeStoreRefusals(t, st, payment.Reference, view.Reference)
	assertChequeDuplicateRefused(t, st, counterHandler, pack, session.Reference)
	assertChequeValidationAndReads(t, counterHandler, chequeHandler, session.Reference, pack)
	assertChequeHistory(t, st, view.Reference, []string{chequeReceivedAction, chequeDepositedAction})
}

func assertChequeServiceRefusals(t *testing.T, svc *ChequeService, reference string) {
	t.Helper()
	if _, err := svc.Get(t.Context(), tillNoRole(), "req", reference); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("get without staff role = %v", err)
	}
	if _, err := svc.List(t.Context(), tillNoRole(), "req"); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("list without staff role = %v", err)
	}
	if _, err := svc.Get(t.Context(), tillCashier(tillCashierID), "req", " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get blank reference = %v", err)
	}
}

func assertChequeStoreRefusals(t *testing.T, st *Store, payment, reference string) {
	t.Helper()
	ctx := t.Context()
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return updateChequeState(ctx, tx, storedCheque{
			Reference: reference, State: string(ChequeStateCleared), UpdatedAt: historyInstant,
		}, 99)
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale cheque update = %v, want conflict", err)
	}
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return insertChequeRow(ctx, tx, storedCheque{
			Reference: "cheque-dup-payment", Payment: payment,
			Drawer: chequeTestDrawer, DrawerBank: "other_bank", ChequeNumber: "999999",
			Kind: chequeTestKind, MaturityDay: chequeTestMaturity,
			State: string(ChequeStateDeposited), Revision: 1,
			CreatedAt: historyInstant, UpdatedAt: historyInstant,
		})
	})
	if conflictReason(err) != domain.ReasonPaymentReferenceConflict {
		t.Fatalf("duplicate cheque payment = %v", err)
	}
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return updateDishonouredCheque(ctx, tx, storedCheque{
			Reference: reference, State: string(ChequeStateDishonoured),
			DishonourReason: "insufficient_funds", UpdatedAt: historyInstant,
		}, 99)
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale dishonour update = %v, want conflict", err)
	}
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return recordChequeStrike(ctx, tx, "payment-without-counter", "2026-12-15", historyInstant)
	})
	if err != nil {
		t.Fatalf("strike without counter link = %v", err)
	}
}

func assertChequeReads(t *testing.T, h http.Handler, payment, reference string) Cheque {
	t.Helper()
	actor := tillCashier(tillCashierID)
	rec := tillRequest(t, h, actor, http.MethodGet, ChequesPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cheque list = %d %s", rec.Code, rec.Body)
	}
	var cheques []Cheque
	if err := json.Unmarshal(rec.Body.Bytes(), &cheques); err != nil || len(cheques) != 1 {
		t.Fatalf("cheque list = %s, %v", rec.Body, err)
	}
	view := decodeCheque(t, tillRequest(t, h, actor, http.MethodGet,
		tillPath(ChequePath, chequePathParam, cheques[0].Reference), ""))
	assertDepositedChequeView(t, view, payment, reference)
	return view
}

func assertChequeDuplicateRefused(t *testing.T, st *Store, h http.Handler,
	pack *countrypack.Pack, session string,
) {
	t.Helper()
	dup := tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterChequeBody(session, chequeTestAmount,
			counterReferenceFor(t, pack, 2), chequeTestNumber))
	assertTillProblem(t, dup, http.StatusConflict,
		string(domain.ReasonPaymentReferenceConflict), chequeNumberPointer)
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.payment`); got != 1 {
		t.Fatalf("payments after duplicate = %d, want 1", got)
	}
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.cheque`); got != 1 {
		t.Fatalf("cheques after duplicate = %d, want 1", got)
	}
}

func assertChequeValidationAndReads(t *testing.T, counterHandler, chequeHandler http.Handler,
	session string, pack *countrypack.Pack,
) {
	t.Helper()
	bad := tillRequest(t, counterHandler, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterChequeBody(session, chequeTestAmount,
			counterReferenceFor(t, pack, 3), "bad number"))
	assertTillProblem(t, bad, http.StatusUnprocessableEntity,
		string(domain.ReasonChequeNumberInvalid), chequeNumberPointer)
	missing := tillRequest(t, chequeHandler, tillCashier(tillCashierID), http.MethodGet,
		tillPath(ChequePath, chequePathParam, "cheque-missing"), "")
	assertTillProblem(t, missing, http.StatusNotFound, "", "")
	refused := tillRequest(t, chequeHandler, tillNoRole(), http.MethodGet, ChequesPath, "")
	assertTillProblem(t, refused, http.StatusForbidden, string(domain.ReasonRoleMissing), "/roles")
}

func assertChequeHistory(t *testing.T, st *Store, reference string, actions []string) {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT action FROM history_record
		WHERE target = $1 AND target_kind = 'cheque' ORDER BY id`, reference)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatal(err)
		}
		got = append(got, action)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(actions) {
		t.Fatalf("cheque history actions = %v, want %v", got, actions)
	}
	for i, action := range actions {
		if got[i] != action {
			t.Fatalf("cheque history actions = %v, want %v", got, actions)
		}
	}
}

type chequeLineReader struct {
	lines []StatementLine
}

func (r chequeLineReader) BookedLines(_ context.Context, account string, after int64) ([]StatementLine, error) {
	if account == paymentTestBank && after == 0 {
		return r.lines, nil
	}
	return nil, nil
}

func TestBankLineClearsDepositedChequeWithBankValueDay(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	_, session := openCounterSession(t, st, pack, c)
	_, counterHandler := counterPaymentTestService(t, st, pack, c)
	reference := counterReferenceFor(t, pack, 1)
	payment := recordCounterCheque(t, counterHandler, session.Reference, reference)
	chequeSvc := NewChequeService(ChequeDeps{Store: st, Pack: pack, Clock: c})
	cheque := depositedChequeView(t, chequeSvc, payment.Reference, reference)
	lines := []StatementLine{
		{ID: 1, Kind: "intraday", EntryReference: "DEP-1", ValueOn: prefToday,
			AmountMinor: 50000, CreditorReference: reference},
		{ID: 2, Kind: "statement", EntryReference: "DEP-2", ValueOn: prefYesterday,
			AmountMinor: 50000, CreditorReference: reference},
	}
	runChequeBankLineJob(t, st, pack, c, chequeLineReader{lines: lines})
	assertClearedCheque(t, chequeSvc, cheque)
	assertClearedChequePayment(t, st, payment, lines)
	assertChequeHistory(t, st, cheque.Reference,
		[]string{chequeReceivedAction, chequeDepositedAction, chequeClearedAction})
}

func TestBankLineRefusesAmbiguousDepositedChequeReference(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	_, session := openCounterSession(t, st, pack, c)
	_, counterHandler := counterPaymentTestService(t, st, pack, c)
	reference := counterReferenceFor(t, pack, 1)
	recordCounterCheque(t, counterHandler, session.Reference, reference)
	second := tillRequest(t, counterHandler, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterChequeBodyFor(session.Reference, chequeTestAmount,
			reference, "second_bank", "000124"))
	decodeCounterPayment(t, second)
	line := StatementLine{
		ID: 1, EntryReference: "DEP-1", ValueOn: prefYesterday,
		AmountMinor: 50000, CreditorReference: reference,
	}
	runChequeBankLineJob(t, st, pack, c, chequeLineReader{lines: []StatementLine{line}})
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.cheque
		WHERE state = 'deposited'`); got != 2 {
		t.Fatalf("deposited cheques = %d, want 2", got)
	}
	if got := len(clearTestEvidence(t, st)); got != 0 {
		t.Fatalf("evidence = %d, want none", got)
	}
	var outcome, reason string
	err := st.QueryRow(t.Context(), `SELECT outcome, coalesce(reason, '')
		FROM payments.bank_line WHERE ledger_line_id = $1`, line.ID).Scan(&outcome, &reason)
	if err != nil || outcome != bankUnmatched || reason != "ambiguous_reference" {
		t.Fatalf("bank line = %q %q, %v", outcome, reason, err)
	}
}

func depositedChequeView(t *testing.T, svc *ChequeService, payment, reference string) Cheque {
	t.Helper()
	cheques, err := svc.List(t.Context(), tillCashier(tillCashierID), "req-cheque-list")
	if err != nil || len(cheques) != 1 {
		t.Fatalf("cheques = %+v, %v", cheques, err)
	}
	view := cheques[0]
	assertDepositedChequeView(t, view, payment, reference)
	return view
}

func runChequeBankLineJob(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock, reader StatementReader,
) {
	t.Helper()
	jobs, err := NewJobService(t.Context(), st, c)
	if err != nil {
		t.Fatal(err)
	}
	if err := jobs.ConfigureBankLines(pack, reader); err != nil {
		t.Fatal(err)
	}
	if err := jobs.BankLines.RunDaily(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
}

func assertClearedCheque(t *testing.T, svc *ChequeService, cheque Cheque) {
	t.Helper()
	view, err := svc.Get(t.Context(), tillCashier(tillCashierID), "req-cheque-get", cheque.Reference)
	if err != nil || view.State != string(ChequeStateCleared) || view.Revision != 3 {
		t.Fatalf("cleared cheque = %+v, %v", view, err)
	}
}

func assertClearedChequePayment(t *testing.T, st *Store, payment CounterPayment,
	lines []StatementLine,
) {
	t.Helper()
	row := loadCounterPayment(t, st, payment.Reference)
	if row.State != PaymentStateCleared {
		t.Fatalf("payment state = %q, want cleared", row.State)
	}
	evidence := clearTestEvidence(t, st)
	last := lines[len(lines)-1]
	if len(evidence) != 1 || evidence[0].ValueDate != last.ValueOn ||
		evidence[0].Amount != chequeTestAmount {
		t.Fatalf("evidence = %+v", evidence)
	}
	if refs := clearTestInstructionRefs(t, st); len(refs) != 1 {
		t.Fatalf("instruction refs = %v, want one", refs)
	}
	for _, line := range lines {
		assertMatchedBankLine(t, st, line.ID, payment.Reference)
	}
}

func assertMatchedBankLine(t *testing.T, st *Store, lineID int64, payment string) {
	t.Helper()
	var outcome, paymentReference string
	err := st.QueryRow(t.Context(), `SELECT outcome, coalesce(payment_reference, '')
		FROM payments.bank_line WHERE ledger_line_id = $1`, lineID).
		Scan(&outcome, &paymentReference)
	if err != nil || outcome != bankMatched || paymentReference != payment {
		t.Fatalf("bank line = %q %q, %v", outcome, paymentReference, err)
	}
}

func chequeOfficerActor() auth.Principal {
	return auth.Principal{
		ID: "principal-cheque-officer", Roles: []auth.Role{auth.Role(RolePaymentsOfficer)},
	}
}

func latestChequeReference(t *testing.T, st *Store, payment string) string {
	t.Helper()
	var reference string
	if err := st.QueryRow(t.Context(), `SELECT reference FROM payments.cheque
		WHERE payment = $1`, payment).Scan(&reference); err != nil {
		t.Fatalf("load cheque for %s: %v", payment, err)
	}
	return reference
}

func TestChequeDishonourDepositedSendsNoLedgerMessage(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	_, session := openCounterSession(t, st, pack, c)
	_, counterHandler := counterPaymentTestService(t, st, pack, c)
	reference := counterReferenceFor(t, pack, 1)
	payment := recordCounterCheque(t, counterHandler, session.Reference, reference)
	chequeRef := latestChequeReference(t, st, payment.Reference)
	svc := NewChequeService(ChequeDeps{Store: st, Pack: pack, Clock: c})
	view, err := svc.Dishonour(t.Context(), chequeOfficerActor(), chequeTestDishonour, chequeRef,
		ChequeDishonourRequest{Reason: chequeTestReason})
	if err != nil || view.State != string(ChequeStateDishonoured) ||
		view.Reason != chequeTestReason || view.Revision != 3 {
		t.Fatalf("dishonoured cheque = %+v, %v", view, err)
	}
	assertDepositedDishonourOutbox(t, st, chequeRef)
	assertChequeHistory(t, st, chequeRef,
		[]string{chequeReceivedAction, chequeDepositedAction, chequeDishonouredAction})
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.cheque_strike
		WHERE payment = $1 AND cashier = $2 AND struck_on = $3::date`,
		payment.Reference, tillCashierID, counterTestDay); got != 1 {
		t.Fatalf("cheque strikes = %d, want 1", got)
	}
	if row := loadCounterPayment(t, st, payment.Reference); row.State != PaymentStateReceived {
		t.Fatalf("dishonoured deposited payment state = %q, want received", row.State)
	}
	_, err = svc.Dishonour(t.Context(), chequeOfficerActor(), "req-dishonour-again", chequeRef,
		ChequeDishonourRequest{Reason: chequeTestReason})
	assertTillConflict(t, err, domain.ReasonInvalidState, chequeStatePointer)
	if got := (ChequeDishonoured{ChequeReference: chequeRef}).Subject(); got != chequeRef {
		t.Fatalf("dishonoured subject = %q, want %q", got, chequeRef)
	}
}

func assertDepositedDishonourOutbox(t *testing.T, st *Store, chequeRef string) {
	t.Helper()
	if got := paymentsOutboxCount(t, st, ChequeDishonouredType, chequeRef); got != 1 {
		t.Fatalf("cheque dishonoured events = %d, want 1", got)
	}
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.instruction`); got != 0 {
		t.Fatalf("ledger instructions = %d, want 0", got)
	}
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1`, paymentcontractType(paymentProblemReportedAction)); got != 0 {
		t.Fatalf("problem report events = %d, want 0", got)
	}
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.payment_problem_report`); got != 0 {
		t.Fatalf("problem reports = %d, want 0", got)
	}
}

func paymentsOutboxCount(t *testing.T, st *Store, eventType, subject string) int {
	t.Helper()
	return counterPaymentCount(t, st, `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`, eventType, subject)
}

func TestChequeDishonourServiceRefusals(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	svc := NewChequeService(ChequeDeps{Store: st, Pack: pack, Clock: c})
	if _, err := svc.Dishonour(t.Context(), tillNoRole(), "req", "cheque-1",
		ChequeDishonourRequest{Reason: chequeTestReason}); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("dishonour without manage_payments = %v", err)
	}
	var validation *fieldValidationError
	_, err := svc.Dishonour(t.Context(), chequeOfficerActor(), "req", "cheque-1",
		ChequeDishonourRequest{Reason: "unknown_reason"})
	if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
		validation.Issues[0].Pointer != chequeReasonPointer ||
		validation.Issues[0].Reason != string(domain.ReasonDishonourReasonUnknown) {
		t.Fatalf("unknown reason = %v", err)
	}
	if _, err := svc.Dishonour(t.Context(), chequeOfficerActor(), "req", " ",
		ChequeDishonourRequest{Reason: chequeTestReason}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank cheque reference = %v", err)
	}
	if _, err := svc.Dishonour(t.Context(), chequeOfficerActor(), "req", "cheque-missing",
		ChequeDishonourRequest{Reason: chequeTestReason}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing cheque = %v", err)
	}
}

func TestChequeDishonourHandlerAnswers(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	_, session := openCounterSession(t, st, pack, c)
	_, counterHandler := counterPaymentTestService(t, st, pack, c)
	payment := recordCounterCheque(t, counterHandler, session.Reference,
		counterReferenceFor(t, pack, 1))
	chequeRef := latestChequeReference(t, st, payment.Reference)
	svc := NewChequeService(ChequeDeps{Store: st, Pack: pack, Clock: c})
	handler := NewChequeHandler(svc)
	actorCtx := auth.WithPrincipal(t.Context(), chequeOfficerActor())
	rec := serveChequeDishonour(actorCtx, handler, chequeRef, `{"reason":`+`"`+chequeTestReason+`"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"dishonoured"`) {
		t.Fatalf("dishonour answer = %d %s", rec.Code, rec.Body)
	}
	bad := serveChequeDishonour(actorCtx, handler, chequeRef, `{`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("bad dishonour body = %d %s", bad.Code, bad.Body)
	}
	unavailable := NewChequeHandler(NewChequeService(ChequeDeps{}))
	rec = serveChequeDishonour(actorCtx, unavailable, chequeRef, `{"reason":`+`"`+chequeTestReason+`"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable dishonour = %d %s", rec.Code, rec.Body)
	}
}

func serveChequeDishonour(ctx context.Context, h http.Handler,
	reference, body string,
) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost,
		tillPath(ChequeDishonourPath, chequePathParam, reference), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestChequeDishonourClearedReportsProblemAndReversesOnce(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	_, session := openCounterSession(t, st, pack, c)
	_, counterHandler := counterPaymentTestService(t, st, pack, c)
	reference := counterReferenceFor(t, pack, 1)
	payment := recordCounterCheque(t, counterHandler, session.Reference, reference)
	chequeSvc := NewChequeService(ChequeDeps{Store: st, Pack: pack, Clock: c})
	cheque := depositedChequeView(t, chequeSvc, payment.Reference, reference)
	line := StatementLine{
		ID: 1, Kind: "statement", EntryReference: "DEP-1", ValueOn: prefYesterday,
		AmountMinor: 50000, CreditorReference: reference,
	}
	runChequeBankLineJob(t, st, pack, c, chequeLineReader{lines: []StatementLine{line}})
	assertClearedCheque(t, chequeSvc, cheque)
	view, err := chequeSvc.Dishonour(t.Context(), chequeOfficerActor(), chequeTestDishonour,
		cheque.Reference, ChequeDishonourRequest{Reason: chequeStoppedReason})
	if err != nil || view.State != string(ChequeStateDishonoured) ||
		view.Reason != chequeStoppedReason || view.Revision != 4 {
		t.Fatalf("dishonoured cheque = %+v, %v", view, err)
	}
	part := payment.Reference + "-1"
	if state := paymentState(t, st, payment.Reference); state != PaymentStateReturnReported {
		t.Fatalf("payment state = %q, want return_reported", state)
	}
	assertClearedDishonourReport(t, st, payment.Reference, part)
	if got := paymentsOutboxCount(t, st, ChequeDishonouredType, cheque.Reference); got != 1 {
		t.Fatalf("cheque dishonoured events = %d, want 1", got)
	}
	assertClearedChequeReversedOnce(t, st, pack, c, payment.Reference, part)
	assertChequeHistory(t, st, cheque.Reference,
		[]string{chequeReceivedAction, chequeDepositedAction, chequeClearedAction, chequeDishonouredAction})
}

func paymentState(t *testing.T, st *Store, reference string) string {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.payment
		WHERE reference = $1`, reference).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func assertClearedDishonourReport(t *testing.T, st *Store, payment, part string) {
	t.Helper()
	if got := reportCount(t, st, payment); got != 1 {
		t.Fatalf("problem reports = %d, want 1", got)
	}
	if got := instructionCountFor(t, st, paymentProblemReportedAction, part); got != 1 {
		t.Fatalf("problem instructions = %d, want 1", got)
	}
	var class, source, state string
	err := st.QueryRow(t.Context(), `SELECT class, source_party, state FROM `+
		paymentProblemTable+` WHERE payment_reference = $1`, payment).
		Scan(&class, &source, &state)
	if err != nil || class != PaymentProblemClassDishonoured ||
		source != PaymentProblemSourceTaxpayer || state != paymentProblemStateReported {
		t.Fatalf("problem report = %s/%s/%s, %v", class, source, state, err)
	}
}

func assertClearedChequeReversedOnce(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock, payment, part string,
) {
	t.Helper()
	consumer := NewPaymentOutcomeConsumer(st, pack, c, nil, nil)
	event := reversedProblemEvent(part)
	consumeOutcome(t, consumer, event)
	if state := paymentState(t, st, payment); state != PaymentStateReversed {
		t.Fatalf("reversed payment state = %q", state)
	}
	if got := outboxCount(t, st, PaymentReturnNotifiedType, payment); got != 1 {
		t.Fatalf("return notices = %d, want 1", got)
	}
	consumeOutcome(t, consumer, event)
	if got := outboxCount(t, st, PaymentReturnNotifiedType, payment); got != 1 {
		t.Fatalf("return notices after replay = %d, want 1", got)
	}
}

func chequePersonalBody(session, reference, drawer, kind, number string) string {
	return fmt.Sprintf(`{"session":%q,"mode":"cheque","amount":%q,"reference":%q,`+
		`"drawer":%q,"drawer_bank":%q,"cheque_number":%q,"kind":%q,"maturity_day":%q}`,
		session, chequeTestAmount, reference, drawer, chequeTestDrawerBank,
		number, kind, chequeTestMaturity)
}

func recordChequeForBlock(t *testing.T, h http.Handler, session string,
	pack *countrypack.Pack, number int, drawer, kind string,
) CounterPayment {
	t.Helper()
	body := chequePersonalBody(session, counterReferenceFor(t, pack, int64(number)),
		drawer, kind, fmt.Sprintf("%06d", number))
	rec := tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost, CounterPaymentsPath, body)
	return decodeCounterPayment(t, rec)
}

func TestChequeDishonourLimitBlocksPersonalChequeAndAcceptsBankCheque(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	_, session := openCounterSession(t, st, pack, c)
	_, h := counterPaymentTestService(t, st, pack, c)
	chequeSvc := NewChequeService(ChequeDeps{Store: st, Pack: pack, Clock: c})
	for i := 1; i <= 3; i++ {
		payment := recordChequeForBlock(t, h, session.Reference, pack, i,
			chequeBlockDrawer, "personal")
		chequeRef := latestChequeReference(t, st, payment.Reference)
		if _, err := chequeSvc.Dishonour(t.Context(), chequeOfficerActor(), chequeTestDishonour,
			chequeRef, ChequeDishonourRequest{Reason: chequeTestReason}); err != nil {
			t.Fatalf("dishonour %d: %v", i, err)
		}
	}
	blocked := tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, chequePersonalBody(session.Reference,
			counterReferenceFor(t, pack, 4), chequeBlockDrawer, "personal", "000004"))
	assertTillProblem(t, blocked, http.StatusConflict, string(domain.ReasonChequeBlocked),
		counterPaymentModePointer)
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.payment`); got != 3 {
		t.Fatalf("payments after blocked cheque = %d, want 3", got)
	}
	bank := recordChequeForBlock(t, h, session.Reference, pack, 5,
		chequeBlockDrawer, "bank")
	if bank.State != PaymentStateReceived {
		t.Fatalf("bank cheque payment = %+v", bank)
	}
}
