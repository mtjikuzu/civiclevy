package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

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

func recordCounterCheque(t *testing.T, h http.Handler, session, amount, reference string) CounterPayment {
	t.Helper()
	rec := tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterChequeBody(session, amount, reference, chequeTestNumber))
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
	payment := recordCounterCheque(t, counterHandler, session.Reference, chequeTestAmount, reference)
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
	payment := recordCounterCheque(t, counterHandler, session.Reference, chequeTestAmount, reference)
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
	recordCounterCheque(t, counterHandler, session.Reference, chequeTestAmount, reference)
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
