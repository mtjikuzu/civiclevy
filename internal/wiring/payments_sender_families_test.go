package wiring

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	senderFamilyRefundPath   = "/api/v1/payment-sender-families/refund/takeover"
	senderFamilyPlanPath     = "/api/v1/payment-sender-families/plan/takeover"
	senderFamilyRefundRef    = "REF-FAMILY"
	senderFamilySimulatedMsg = `{"message":"refund_reservation_requested","refund_reference":"%s","account_reference":"%s","amount":"100.00"}`
)

type blockingSenderFamilyLedger struct {
	mu      sync.Mutex
	items   []paymentsmodule.WorkInFlightItem
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *blockingSenderFamilyLedger) WorkInFlight(_ context.Context, _ string) ([]paymentsmodule.WorkInFlightItem, error) {
	if l.entered != nil {
		l.once.Do(func() { close(l.entered) })
		<-l.release
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]paymentsmodule.WorkInFlightItem(nil), l.items...), nil
}

func openSenderFamilyPaymentsStore(t *testing.T) (string, *store.Store) {
	t.Helper()
	base := storetest.MigratedURL(t)
	st, err := OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	return base, st
}

func newSenderFamilyHTTPHandler(st *store.Store, ledger paymentsmodule.SenderFamilyLedger,
	c clock.Clock,
) http.Handler {
	return paymentsmodule.NewSenderFamilyHandler(paymentsmodule.NewSenderFamilyService(
		paymentsmodule.SenderFamilyDeps{Store: st, Clock: c, Ledger: ledger}))
}

func senderFamilyHTTP(t *testing.T, handler http.Handler, path, body string,
	role auth.Role,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{
		ID: "principal-payments", Roles: []auth.Role{role}, Office: "A",
	})
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestSenderFamilyRoutesRequireStores(t *testing.T) {
	t.Parallel()
	if routes := senderFamilyRoutes(nil, nil, nil, nil); routes != nil {
		t.Fatalf("routes without stores = %d", len(routes))
	}
	c, pack := wiringPack(t)
	if routes := senderFamilyRoutes(&store.Store{}, &store.Store{}, pack, c); len(routes) != 3 {
		t.Fatalf("routes with stores = %d", len(routes))
	}
}

func TestSenderFamilyTakeoverRefusesRealLedgerWorkInFlight(t *testing.T) {
	t.Parallel()
	base, _, _, ledgerStore := openAccountingModuleStores(t)
	fixture := acctest.New(t)
	if err := accounting.LoadChart(t.Context(), ledgerStore, fixture.Pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	service, err := accountingMovements(ledgerStore, fixture.Clock, fixture.Pack)
	if err != nil {
		t.Fatal(err)
	}
	intake := accounting.HandoffIntake{Pack: fixture.Pack, Clock: fixture.Clock}
	credit := fixture.Handoff("FAM-CREDIT", -30000)
	setDueDates(credit, "2026-01-20")
	applyNoticeHandoff(t, ledgerStore, intake, service, credit)
	var account string
	if err := ledgerStore.QueryRow(t.Context(),
		`SELECT account_reference FROM taxpayer_account WHERE tax_type = 'vat'`).Scan(&account); err != nil {
		t.Fatal(err)
	}
	paymentsStore, err := OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}

	simulated := payments.NewHandler(paymentsStore, fixture.Clock, fixture.Pack.FractionalDigits, payments.ModeSimulated)
	body := fmt.Sprintf(senderFamilySimulatedMsg, senderFamilyRefundRef, account)
	rec := senderFamilyHTTP(t, simulated, payments.Path, body, auth.RoleService)
	if rec.Code != http.StatusCreated {
		t.Fatalf("simulated refund reservation = %d %s", rec.Code, rec.Body)
	}
	var eventID string
	var data json.RawMessage
	if err := paymentsStore.QueryRow(t.Context(),
		`SELECT event_id, data FROM payments.outbox WHERE subject = $1`, senderFamilyRefundRef).
		Scan(&eventID, &data); err != nil {
		t.Fatal(err)
	}
	instruction, err := accounting.ReadPaymentInstruction(paymentcontract.Source,
		"refund_reservation_requested", data)
	if err != nil {
		t.Fatal(err)
	}
	reservation, ok := instruction.(*paymentcontract.RefundReservationRequested)
	if !ok {
		t.Fatalf("instruction = %T", instruction)
	}
	refunds := accounting.RefundReservations{
		Store: ledgerStore, Pack: fixture.Pack, Clock: fixture.Clock,
		PublishReserved: func(context.Context, pgx.Tx, string, time.Time, accounting.RefundReserved) error {
			return nil
		},
		PublishRefusal: func(context.Context, pgx.Tx, string, time.Time, accounting.InstructionRefused) error {
			return nil
		},
	}
	if err := refunds.Reserve(t.Context(), eventID, reservation); err != nil {
		t.Fatal(err)
	}
	facts := NewLedgerFacts(ledgerStore, fixture.Pack)
	work, err := facts.WorkInFlight(t.Context(), paymentcontract.Source)
	if err != nil || len(work) != 1 || work[0].Reference != senderFamilyRefundRef || work[0].Kind != "refund" {
		t.Fatalf("work in flight = %+v, %v", work, err)
	}

	handler := newSenderFamilyHTTPHandler(paymentsStore, facts, fixture.Clock)
	rec = senderFamilyHTTP(t, handler, senderFamilyRefundPath, "", paymentsmodule.RolePaymentsOfficer)
	var problem struct {
		Errors []struct {
			Reason string `json:"reason"`
			Detail string `json:"detail"`
		} `json:"errors"`
	}
	if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &problem) != nil ||
		len(problem.Errors) != 1 || problem.Errors[0].Reason != "work_in_flight" ||
		!strings.Contains(problem.Errors[0].Detail, senderFamilyRefundRef) {
		t.Fatalf("takeover with ledger work = %d %s", rec.Code, rec.Body)
	}
	rec = senderFamilyHTTP(t, handler, senderFamilyPlanPath, "", paymentsmodule.RolePaymentsOfficer)
	if rec.Code != http.StatusOK {
		t.Fatalf("plan takeover = %d %s", rec.Code, rec.Body)
	}
}

func TestSenderFamilyTakeoverFirstRefusesMessage(t *testing.T) {
	t.Parallel()
	_, st := openSenderFamilyPaymentsStore(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	ledger := &blockingSenderFamilyLedger{entered: make(chan struct{}), release: make(chan struct{})}
	familyHandler := newSenderFamilyHTTPHandler(st, ledger, c)
	simulated := payments.NewHandler(st, c, 2, payments.ModeSimulated)
	takeoverResult := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		takeoverResult <- senderFamilyHTTP(t, familyHandler, senderFamilyRefundPath, "", paymentsmodule.RolePaymentsOfficer)
	}()
	select {
	case <-ledger.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("takeover never reached the ledger query")
	}
	messageResult := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		messageResult <- senderFamilyHTTP(t, simulated, payments.Path,
			`{"message":"refund_approved","refund_reference":"REF-2","amount":"25.50"}`, auth.RoleService)
	}()
	close(ledger.release)
	rec := <-takeoverResult
	if rec.Code != http.StatusOK {
		t.Fatalf("takeover = %d %s", rec.Code, rec.Body)
	}
	message := <-messageResult
	if message.Code != http.StatusForbidden || !strings.Contains(message.Body.String(), "family_switched") {
		t.Fatalf("message after switch = %d %s", message.Code, message.Body)
	}
	assertSenderFamilyOutboxCount(t, st, "", 0)
}

func TestSenderFamilyMessageFirstCommitsBeforeTakeover(t *testing.T) {
	t.Parallel()
	base, st := openSenderFamilyPaymentsStore(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	ledger := &blockingSenderFamilyLedger{items: []paymentsmodule.WorkInFlightItem{{
		Source: paymentcontract.Source, Kind: "refund", Reference: "REF-2",
	}}}
	familyHandler := newSenderFamilyHTTPHandler(st, ledger, c)
	simulated := payments.NewHandler(st, c, 2, payments.ModeSimulated)
	locked := lockSenderFamilyOutbox(t, base)
	messageResult := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		messageResult <- senderFamilyHTTP(t, simulated, payments.Path,
			`{"message":"refund_approved","refund_reference":"REF-2","amount":"25.50"}`, auth.RoleService)
	}()
	waitSenderFamilyShareLock(t, base)
	takeoverResult := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		takeoverResult <- senderFamilyHTTP(t, familyHandler, senderFamilyRefundPath, "", paymentsmodule.RolePaymentsOfficer)
	}()
	if err := locked.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	message := <-messageResult
	if message.Code != http.StatusCreated {
		t.Fatalf("message before takeover = %d %s", message.Code, message.Body)
	}
	takeover := <-takeoverResult
	if takeover.Code != http.StatusConflict || !strings.Contains(takeover.Body.String(), "work_in_flight") ||
		!strings.Contains(takeover.Body.String(), "REF-2") {
		t.Fatalf("takeover after message = %d %s", takeover.Code, takeover.Body)
	}
	assertSenderFamilyOutboxCount(t, st, "REF-2", 1)
	assertSenderFamilyState(t, st, paymentsmodule.SenderFamilyStateSimulated)
}

func lockSenderFamilyOutbox(t *testing.T, base string) pgx.Tx {
	t.Helper()
	admin, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	locked, err := admin.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locked.Rollback(context.Background()) })
	if _, err := locked.Exec(t.Context(), `LOCK TABLE payments.outbox IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	return locked
}

func assertSenderFamilyOutboxCount(t *testing.T, st *store.Store, subject string, want int) {
	t.Helper()
	query := `SELECT count(*) FROM payments.outbox`
	args := []any{}
	if subject != "" {
		query += ` WHERE subject = $1`
		args = append(args, subject)
	}
	var count int
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil || count != want {
		t.Fatalf("outbox rows for %q = %d, want %d, err=%v", subject, count, want, err)
	}
}

func assertSenderFamilyState(t *testing.T, st *store.Store, want string) {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.sender_family WHERE family='refund'`).
		Scan(&state); err != nil || state != want {
		t.Fatalf("family state = %q, want %q, err=%v", state, want, err)
	}
}

func waitSenderFamilyShareLock(t *testing.T, base string) {
	t.Helper()
	probe, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Close(context.Background()) }()
	for attempt := 0; attempt < 1000; attempt++ {
		var held bool
		if err := probe.QueryRow(t.Context(), `SELECT EXISTS (
			SELECT 1 FROM pg_locks
			WHERE relation = 'payments.sender_family'::regclass
			  AND mode = 'RowShareLock' AND granted)`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("simulated intake never took its shared family lock")
}
