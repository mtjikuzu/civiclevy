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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

type counterPaymentRow struct {
	State            string
	Channel          string
	BankAccount      string
	ValueOn          string
	AmountMinor      int64
	Currency         string
	FractionalDigits int
	PayerReference   string
	PaymentReference string
	PackVersion      string
	Revision         int
}

func counterPaymentTestRuntime(t *testing.T) (*Store, *countrypack.Pack, clock.Clock) {
	t.Helper()
	st := openHistoryStore(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CashOffice.Enabled = true
	return st, pack, c
}

func openCounterSession(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock,
) (*TillService, TillSession) {
	t.Helper()
	svc := NewTillService(TillDeps{Store: st, Pack: pack, Clock: c})
	ctx := t.Context()
	till, err := svc.CreateTill(ctx, tillSupervisor(), "req-till")
	if err != nil {
		t.Fatalf("create till: %v", err)
	}
	prepared, err := svc.PrepareSession(ctx, tillSupervisor(), "req-till",
		till.Reference, PrepareTillSessionRequest{Float: tillTestFloat})
	if err != nil {
		t.Fatalf("prepare session: %v", err)
	}
	opened, err := svc.OpenSession(ctx, tillCashier(tillCashierID), "req-till", prepared.Reference)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	return svc, opened
}

func counterPaymentTestService(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock,
) (*CounterPaymentService, http.Handler) {
	t.Helper()
	svc := NewCounterPaymentService(CounterPaymentDeps{Store: st, Pack: pack, Clock: c})
	return svc, NewCounterPaymentHandler(svc)
}

func counterReferenceFor(t *testing.T, pack *countrypack.Pack, number int64) string {
	t.Helper()
	reference, err := buildPaymentOrderReference(pack, "vat", number)
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

func counterPaymentBody(session, mode, amount, reference string) string {
	return fmt.Sprintf(`{"session":%q,"mode":%q,"amount":%q,"reference":%q}`,
		session, mode, amount, reference)
}

func counterPaymentCount(t *testing.T, st *Store, query string, args ...any) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return count
}

func loadCounterPayment(t *testing.T, st *Store, reference string) counterPaymentRow {
	t.Helper()
	var row counterPaymentRow
	err := st.QueryRow(t.Context(), `SELECT state, channel, bank_account, value_on::text,
		amount_minor, currency, fractional_digits, payer_reference,
		coalesce(payment_reference, ''), pack_version, revision
		FROM payments.payment WHERE reference = $1`, reference).Scan(
		&row.State, &row.Channel, &row.BankAccount, &row.ValueOn, &row.AmountMinor,
		&row.Currency, &row.FractionalDigits, &row.PayerReference, &row.PaymentReference,
		&row.PackVersion, &row.Revision)
	if err != nil {
		t.Fatalf("load counter payment %s: %v", reference, err)
	}
	return row
}

func decodeCounterPayment(t *testing.T, rec *httptest.ResponseRecorder) CounterPayment {
	t.Helper()
	if rec.Code != http.StatusCreated {
		t.Fatalf("counter payment answer = %d %s, want %d", rec.Code, rec.Body, http.StatusCreated)
	}
	var view CounterPayment
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

type counterRecordedWant struct {
	session   TillSession
	reference string
	mode      string
	amount    string
}

func assertCounterPaymentRecorded(t *testing.T, st *Store, pack *countrypack.Pack,
	view CounterPayment, want counterRecordedWant,
) {
	t.Helper()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if !strings.HasPrefix(view.Reference, paymentReferencePrefix) ||
		view.Session != want.session.Reference || view.Mode != want.mode ||
		view.PaymentReference != want.reference || view.Amount != want.amount ||
		view.Currency != pack.Currency || view.State != PaymentStateReceived ||
		!view.RecordedAt.Equal(at) {
		t.Fatalf("recorded payment = %+v", view)
	}
	row := loadCounterPayment(t, st, view.Reference)
	if row.State != PaymentStateReceived || row.Channel != want.mode ||
		row.ValueOn != counterTestDay || row.Currency != pack.Currency ||
		row.FractionalDigits != pack.FractionalDigits || row.PayerReference != want.reference ||
		row.PaymentReference != want.reference || row.PackVersion != pack.Edition ||
		row.Revision != 1 {
		t.Fatalf("stored payment = %+v", row)
	}
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.payment_part
		WHERE payment_reference = $1 AND identity_kind = 'provider'
		AND provider = $2 AND provider_reference = $1`,
		view.Reference, counterPaymentProvider); got != 1 {
		t.Fatalf("payment parts = %d, want 1", got)
	}
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.counter_payment
		WHERE payment = $1 AND session = $2 AND cashier = $3`,
		view.Reference, want.session.Reference, tillCashierID); got != 1 {
		t.Fatalf("counter payment links = %d, want 1", got)
	}
}

func assertNoClearedEvidence(t *testing.T, st *Store) {
	t.Helper()
	for _, table := range []string{"payments.outbox", "payments.instruction"} {
		if got := counterPaymentCount(t, st, "SELECT count(*) FROM "+table); got != 0 {
			t.Fatalf("%s rows = %d, want 0", table, got)
		}
	}
}

func TestCounterPaymentCashAtOpenSessionRaisesExpectedCashNoEvidence(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	tillSvc, session := openCounterSession(t, st, pack, c)
	_, h := counterPaymentTestService(t, st, pack, c)
	reference := counterReferenceFor(t, pack, 1)
	last := counterPaymentCount(t, st, `SELECT revision FROM payments.till_session
		WHERE reference = $1`, session.Reference)
	rec := tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterPaymentBody(session.Reference,
			countrypack.CashOfficeModeCash, "100.00", reference))
	view := decodeCounterPayment(t, rec)
	assertCounterPaymentRecorded(t, st, pack, view, counterRecordedWant{
		session: session, reference: reference,
		mode: countrypack.CashOfficeModeCash, amount: "100.00",
	})
	row := loadCounterPayment(t, st, view.Reference)
	if row.BankAccount != "cash" || row.AmountMinor != 10000 {
		t.Fatalf("cash payment row = %+v", row)
	}
	assertExpectedCash(t, st, tillSvc, session.Reference, "350.00", last+1)
	assertNoClearedEvidence(t, st)
	assertCounterPaymentHistory(t, st, view.Reference)
}

func assertExpectedCash(t *testing.T, st *Store, tillSvc *TillService,
	reference, want string, wantRevision int,
) {
	t.Helper()
	var expected string
	var revision int
	if err := st.QueryRow(t.Context(), `SELECT expected_cash, revision
		FROM payments.till_session WHERE reference = $1`, reference).
		Scan(&expected, &revision); err != nil {
		t.Fatal(err)
	}
	if expected != want || revision != wantRevision {
		t.Fatalf("session expected cash = %s revision %d, want %s revision %d",
			expected, revision, want, wantRevision)
	}
	supervisor, err := tillSvc.GetSession(t.Context(), tillSupervisor(), reference)
	if err != nil || supervisor.ExpectedCash != want || supervisor.Float != tillTestFloat {
		t.Fatalf("supervisor session = %+v, %v", supervisor, err)
	}
	cashier, err := tillSvc.GetSession(t.Context(), tillCashier(tillCashierID), reference)
	if err != nil || cashier.ExpectedCash != "" || cashier.Float != "" {
		t.Fatalf("cashier session = %+v, %v", cashier, err)
	}
}

func assertCounterPaymentHistory(t *testing.T, st *Store, reference string) {
	t.Helper()
	var action, nextState, actor string
	err := st.QueryRow(t.Context(), `SELECT action, next_state, actor FROM history_record
		WHERE target = $1 AND target_kind = 'payment'`, reference).
		Scan(&action, &nextState, &actor)
	if err != nil {
		t.Fatalf("counter payment history: %v", err)
	}
	if action != paymentReceivedAction || nextState != PaymentStateReceived ||
		actor != tillCashierID {
		t.Fatalf("counter payment history = %s %s %s", action, nextState, actor)
	}
}

func TestCounterPaymentRefusesSuspendedSession(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	tillSvc, session := openCounterSession(t, st, pack, c)
	if _, err := tillSvc.SuspendSession(t.Context(), tillCashier(tillCashierID),
		"req-till", session.Reference, SuspendTillSessionRequest{Cause: "manual"}); err != nil {
		t.Fatalf("suspend session: %v", err)
	}
	_, h := counterPaymentTestService(t, st, pack, c)
	reference := counterReferenceFor(t, pack, 1)
	rec := tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterPaymentBody(session.Reference,
			countrypack.CashOfficeModeCash, "100.00", reference))
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonTillNotOpen),
		counterPaymentSessionPointer)
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.payment`); got != 0 {
		t.Fatalf("payment rows = %d, want 0", got)
	}
	assertExpectedCash(t, st, tillSvc, session.Reference, tillTestFloat, 3)
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.counter_payment`); got != 0 {
		t.Fatalf("counter payment links = %d, want 0", got)
	}
}

func TestCounterPaymentCardAndChequeLeaveExpectedCash(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	pack.Payments.CashOffice.StrikeLimit = 0
	tillSvc, session := openCounterSession(t, st, pack, c)
	_, h := counterPaymentTestService(t, st, pack, c)
	card := tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterPaymentBody(session.Reference,
			countrypack.CashOfficeModeCard, "50.00", counterReferenceFor(t, pack, 2)))
	cardView := decodeCounterPayment(t, card)
	assertCounterPaymentRecorded(t, st, pack, cardView, counterRecordedWant{
		session: session, reference: counterReferenceFor(t, pack, 2),
		mode: countrypack.CashOfficeModeCard, amount: "50.00",
	})
	chequeRef := counterReferenceFor(t, pack, 3)
	cheque := tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterPaymentBody(session.Reference,
			countrypack.CashOfficeModeCheque, "25.00", chequeRef))
	chequeView := decodeCounterPayment(t, cheque)
	assertCounterPaymentRecorded(t, st, pack, chequeView, counterRecordedWant{
		session: session, reference: chequeRef,
		mode: countrypack.CashOfficeModeCheque, amount: "25.00",
	})
	if row := loadCounterPayment(t, st, cardView.Reference); row.BankAccount != "cash" {
		t.Fatalf("card bank account = %q, want cash", row.BankAccount)
	}
	if row := loadCounterPayment(t, st, chequeView.Reference); row.BankAccount != "collections" {
		t.Fatalf("cheque bank account = %q, want collections", row.BankAccount)
	}
	assertExpectedCash(t, st, tillSvc, session.Reference, tillTestFloat, 2)
	assertNoClearedEvidence(t, st)
}

func TestCounterPaymentRefusesModeSunset(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	pack.Payments.CashOffice.Modes[countrypack.CashOfficeModeCheque] =
		countrypack.CashOfficeMode{SunsetDay: "2026-12-14"}
	_, session := openCounterSession(t, st, pack, c)
	_, h := counterPaymentTestService(t, st, pack, c)
	rec := tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterPaymentBody(session.Reference,
			countrypack.CashOfficeModeCheque, "25.00", counterReferenceFor(t, pack, 1)))
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonModeSunset),
		counterPaymentModePointer)
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.counter_payment`); got != 0 {
		t.Fatalf("counter payment links = %d, want 0", got)
	}
}

func seedCounterStrike(t *testing.T, st *Store, session, reference, struckOn string,
	at time.Time,
) {
	t.Helper()
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.payment
		(reference, state, channel, bank_account, value_on, amount_minor, currency,
		 fractional_digits, payer_reference, pack_version, revision, created_at, updated_at)
		VALUES ($1, 'received', 'cheque', 'collections', $2::date, 10000, 'example',
		 2, 'strike', 'EXAMPLE-1', 1, $3, $3)`, reference, struckOn, at); err != nil {
		t.Fatalf("seed strike payment %s: %v", reference, err)
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.cheque_strike
		(payment, cashier, session, struck_on, recorded_at)
		VALUES ($1, $2, $3, $4::date, $5)`, reference, tillCashierID, session, struckOn, at); err != nil {
		t.Fatalf("seed cheque strike %s: %v", reference, err)
	}
}

func TestCounterPaymentRefusesBlockedCheque(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	_, session := openCounterSession(t, st, pack, c)
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	seedCounterStrike(t, st, session.Reference, "strike-1", "2026-11-15", at)
	seedCounterStrike(t, st, session.Reference, "strike-2", "2026-11-16", at)
	seedCounterStrike(t, st, session.Reference, "strike-3", "2026-12-01", at)
	_, h := counterPaymentTestService(t, st, pack, c)
	cashier := tillCashier(tillCashierID)
	allowed := tillRequest(t, h, cashier, http.MethodPost, CounterPaymentsPath,
		counterPaymentBody(session.Reference, countrypack.CashOfficeModeCheque,
			"25.00", counterReferenceFor(t, pack, 1)))
	decodeCounterPayment(t, allowed)
	seedCounterStrike(t, st, session.Reference, "strike-4", counterTestDay, at)
	blocked := tillRequest(t, h, cashier, http.MethodPost, CounterPaymentsPath,
		counterPaymentBody(session.Reference, countrypack.CashOfficeModeCheque,
			"25.00", counterReferenceFor(t, pack, 2)))
	assertTillProblem(t, blocked, http.StatusConflict, string(domain.ReasonChequeBlocked),
		counterPaymentModePointer)
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.counter_payment`); got != 1 {
		t.Fatalf("counter payment links = %d, want 1", got)
	}
}

func TestCounterPaymentAuthorizationAndValidation(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	_, session := openCounterSession(t, st, pack, c)
	svc, h := counterPaymentTestService(t, st, pack, c)
	reference := counterReferenceFor(t, pack, 1)
	body := counterPaymentBody(session.Reference, countrypack.CashOfficeModeCash, "10.00", reference)
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierTwoID), http.MethodPost,
		CounterPaymentsPath, body), http.StatusForbidden,
		string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, tillNoRole(), http.MethodPost,
		CounterPaymentsPath, body), http.StatusForbidden,
		string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterPaymentBody(tillTestMissing,
			countrypack.CashOfficeModeCash, "10.00", reference)), http.StatusNotFound, "", "")
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		CounterPaymentsPath, counterPaymentBody(session.Reference,
			countrypack.CashOfficeModeCash, "10.00", wrongCheckDigit(reference))),
		http.StatusUnprocessableEntity, reasonPaymentReferenceInvalid, counterTestRef)
	assertSupervisorIsCashierRefusal(t, st, pack, c, h, reference)
	assertCounterExpectedCashRevisionConflict(t, st, session.Reference)
	assertCounterStoreRefusals(t, st, pack, session.Reference)
	pack.Accounting.BankAccounts = nil
	if _, err := svc.Record(t.Context(), tillCashier(tillCashierID), "req-till",
		CounterPaymentRequest{Session: session.Reference, Mode: countrypack.CashOfficeModeCash,
			Amount: "10.00", Reference: reference}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("counter payment without cash account = %v", err)
	}
	if _, err := svc.Record(cancelledContext(t.Context()), tillCashier(tillCashierID),
		"req-till", CounterPaymentRequest{Session: session.Reference,
			Mode: countrypack.CashOfficeModeCash, Amount: "10.00", Reference: reference}); err == nil {
		t.Fatal("cancelled counter payment succeeded")
	}
}

func assertCounterStoreRefusals(t *testing.T, st *Store, pack *countrypack.Pack,
	session string,
) {
	t.Helper()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	row := counterPaymentInsert{
		Reference: "payment-store-1", Mode: countrypack.CashOfficeModeCash,
		BankAccount: "cash", PaymentReference: counterReferenceFor(t, pack, 4),
		AmountMinor: 100, Currency: pack.Currency, FractionalDigits: pack.FractionalDigits,
		PayerReference: "ref", ValueOn: counterTestDay, PackVersion: pack.Edition,
		CreatedAt: at,
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return insertCounterPayment(ctx, tx, row)
	}); err != nil {
		t.Fatalf("counter payment store insert: %v", err)
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return insertCounterPayment(ctx, tx, row)
	}); err == nil {
		t.Fatal("duplicate counter payment accepted")
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return insertCounterPaymentLink(ctx, tx, row.Reference, session, tillCashierID, at)
	}); err != nil {
		t.Fatalf("counter payment link insert: %v", err)
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return insertCounterPaymentLink(ctx, tx, row.Reference, session, tillCashierID, at)
	}); err == nil {
		t.Fatal("duplicate counter payment link accepted")
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		sessionRow, found, err := lockTillSession(ctx, tx, session)
		if err != nil || !found {
			return errors.Join(err, domain.ErrNotFound)
		}
		return updateTillSessionExpectedCash(ctx, tx, sessionRow.Revision,
			session, "bad", at)
	})
	if err == nil {
		t.Fatal("invalid expected cash accepted")
	}
	if _, err := countChequeStrikes(t.Context(), st, tillCashierID, "bad"); err == nil {
		t.Fatal("invalid strike day accepted")
	}
}

func assertSupervisorIsCashierRefusal(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock, h http.Handler, reference string,
) {
	t.Helper()
	tillSvc := NewTillService(TillDeps{Store: st, Pack: pack, Clock: c})
	till, err := tillSvc.CreateTill(t.Context(), tillSupervisor(), "req-till")
	if err != nil {
		t.Fatal(err)
	}
	both := tillBothRoles(tillTestBothID)
	prepared, err := tillSvc.PrepareSession(t.Context(), both, "req-till",
		till.Reference, PrepareTillSessionRequest{Float: tillTestFloat})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tillSvc.OpenSession(t.Context(), tillCashier(tillCashierTwoID), "req-till",
		prepared.Reference); err != nil {
		t.Fatal(err)
	}
	rec := tillRequest(t, h, both, http.MethodPost, CounterPaymentsPath,
		counterPaymentBody(prepared.Reference, countrypack.CashOfficeModeCash,
			"10.00", reference))
	assertTillProblem(t, rec, http.StatusForbidden,
		string(domain.ReasonSupervisorIsCashier), tillSupervisorPointer)
}

func assertCounterExpectedCashRevisionConflict(t *testing.T, st *Store, session string) {
	t.Helper()
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, found, err := lockTillSession(ctx, tx, session)
		if err != nil || !found {
			return errors.Join(err, domain.ErrNotFound)
		}
		return updateTillSessionExpectedCash(ctx, tx, 999, session, "1.00",
			time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale expected cash update = %v, want conflict", err)
	}
}

func TestCounterPaymentReplaysAnswerForRepeatedIdempotencyKey(t *testing.T) {
	t.Parallel()
	st, pack, c := counterPaymentTestRuntime(t)
	tillSvc, session := openCounterSession(t, st, pack, c)
	_, h := counterPaymentTestService(t, st, pack, c)
	body := counterPaymentBody(session.Reference, countrypack.CashOfficeModeCash, "100.00",
		counterReferenceFor(t, pack, 1))
	send := func(key string) *httptest.ResponseRecorder {
		ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), tillTestRequestID), tillCashier(tillCashierID))
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, CounterPaymentsPath, strings.NewReader(body))
		req.Header.Set("Content-Type", tillTestJSONType)
		req.Header.Set(idempotency.HeaderKey, key)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	first := send("counter-key-1")
	again := send("counter-key-1")
	if first.Code != http.StatusCreated || again.Code != first.Code ||
		again.Body.String() != first.Body.String() {
		t.Fatalf("replayed answer = %d %s, want %d %s", again.Code, again.Body, first.Code, first.Body)
	}
	if got := counterPaymentCount(t, st, `SELECT count(*) FROM payments.counter_payment`); got != 1 {
		t.Fatalf("counter payments after the replay = %d, want 1", got)
	}
	assertExpectedCash(t, st, tillSvc, session.Reference, "350.00",
		counterPaymentCount(t, st, `SELECT revision FROM payments.till_session WHERE reference = $1`,
			session.Reference))
	if other := send("counter-key-2"); other.Code != http.StatusCreated ||
		counterPaymentCount(t, st, `SELECT count(*) FROM payments.counter_payment`) != 2 {
		t.Fatalf("a new key recorded %d %s, want a second payment", other.Code, other.Body)
	}
}
