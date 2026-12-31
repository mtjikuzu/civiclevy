package wiring

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const unmatchedCsv = "sequence_no,statement_on,opening_balance,closing_balance\n" +
	"1,2026-12-15,0.00,125.25\n" +
	"entry_reference,value_on,amount,reference_text,reference\n" +
	"UNMATCHED,2026-12-12,125.25,No reference,\n"

type unmatchedWiring struct {
	services   *Services
	http       http.Handler
	accounting *store.Store
	payments   *store.Store
	account    string
	paymentRef string
}

func newUnmatchedWiring(t *testing.T) *unmatchedWiring {
	t.Helper()
	ctx := t.Context()
	base, registry, filing, accountingStore := openAccountingModuleStores(t)
	paymentsStore, err := OpenPaymentsStore(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	env := fullEnvironment(t)
	services, err := BuildContext(ctx, registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(accountingStore),
		WithPaymentsStore(paymentsStore))
	if err != nil {
		t.Fatal(err)
	}
	seedUnmatchedLedgerAccount(t, accountingStore)
	account := openUnmatchedAccount(t, accountingStore, pack)
	handler := server.New(c, registry, slog.New(slog.DiscardHandler),
		auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, services)...)
	fixture := &unmatchedWiring{services: services, http: handler,
		accounting: accountingStore, payments: paymentsStore, account: account}
	uploadUnmatchedStatement(t, accountingStore, pack, c)
	fixture.dispatchUntil(t, func() bool { return fixture.suspenseReference(ctx) != "" })
	if err := paymentsStore.QueryRow(ctx, `SELECT payment_reference FROM payments.bank_line
		WHERE entry_reference = 'UNMATCHED' AND outcome = 'unmatched'`).Scan(&fixture.paymentRef); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func seedUnmatchedLedgerAccount(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.Exec(t.Context(), `INSERT INTO registration_view
		(registration_reference, tax_type, taxpayer_reference, office,
		 registration_status, tax_type_status, registry_revision)
		VALUES ('REG-UNMATCHED', 'vat', 'TP-UNMATCHED', 'A', 'active', 'active', 1)`); err != nil {
		t.Fatal(err)
	}
}

func openUnmatchedAccount(t *testing.T, st *store.Store, pack *countrypack.Pack) string {
	t.Helper()
	var account string
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		opened, err := accounting.FindOrOpenAccount(ctx, tx, pack,
			accounting.AccountKey{Registration: "REG-UNMATCHED", TaxType: "vat", Currency: pack.Currency},
			"TP-UNMATCHED")
		account = opened.Reference
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func uploadUnmatchedStatement(t *testing.T, st *store.Store, pack *countrypack.Pack, c clock.Clock) {
	t.Helper()
	handler := accounting.NewBankStatementHandler(st, pack, c)
	uploadBankCSV(t, handler, "collections", unmatchedCsv, http.StatusOK)
}

func (f *unmatchedWiring) dispatchUntil(t *testing.T, done func() bool) {
	t.Helper()
	var last delivery.Result
	for range 8 {
		result, err := f.services.Dispatcher.DispatchDue(t.Context())
		if err != nil || result.Failed != 0 || result.DeadLettered != 0 {
			t.Fatalf("dispatch = %+v, %v", result, err)
		}
		last = result
		if done() {
			return
		}
	}
	t.Fatalf("dispatcher did not reach the expected state: %+v", last)
}

func (f *unmatchedWiring) suspenseReference(ctx context.Context) string {
	var suspense string
	err := f.payments.QueryRow(ctx, `SELECT coalesce(o.suspense_reference, '')
		FROM payments.bank_line b
		JOIN payments.payment p ON p.reference = b.payment_reference
		JOIN payments.payment_part_outcome o ON o.payment_reference = p.reference
		WHERE b.entry_reference = 'UNMATCHED' AND b.outcome = 'unmatched'
		  AND o.state = 'held'`).Scan(&suspense)
	if err != nil {
		return ""
	}
	return suspense
}

func (f *unmatchedWiring) authenticated(t *testing.T, method, path, actor, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Synthetic-Principal", actor)
	rec := httptest.NewRecorder()
	f.http.ServeHTTP(rec, req)
	return rec
}

func TestUnmatchedBankLineSuspenseClearanceShowsPaymentAccount(t *testing.T) {
	t.Parallel()
	f := newUnmatchedWiring(t)
	suspense := f.suspenseReference(t.Context())
	queue := f.authenticated(t, http.MethodGet, paymentsmodule.UnmatchedBankLinesPath,
		"accounting-a", "")
	if queue.Code != http.StatusOK {
		t.Fatalf("queue = %d %s", queue.Code, queue.Body)
	}
	var lines []paymentsmodule.UnmatchedBankLine
	if err := json.Unmarshal(queue.Body.Bytes(), &lines); err != nil ||
		len(lines) != 1 || lines[0].Reason != "payment_reference_missing" ||
		lines[0].PaymentReference != f.paymentRef || lines[0].SuspenseReference != suspense {
		t.Fatalf("queue lines = %+v, %v", lines, err)
	}
	draft := f.authenticated(t, http.MethodPost,
		"/api/v1/suspense-items/"+suspense+"/clearances", "accounting-a",
		fmt.Sprintf(`{"account_reference":%q}`, f.account))
	if draft.Code != http.StatusOK {
		t.Fatalf("clearance draft = %d %s", draft.Code, draft.Body)
	}
	var saved accounting.Request
	if err := json.Unmarshal(draft.Body.Bytes(), &saved); err != nil || saved.Reference == "" {
		t.Fatalf("draft = %s, %v", draft.Body, err)
	}
	path := "/api/v1/accounting-requests/" + saved.Reference
	submit := f.authenticated(t, http.MethodPost, path+"/submission", "accounting-a",
		`{"revision":1}`)
	if submit.Code != http.StatusOK {
		t.Fatalf("submission = %d %s", submit.Code, submit.Body)
	}
	decide := f.authenticated(t, http.MethodPost, path+"/decision",
		"accounting-supervisor-a", `{"revision":2,"decision":"approve"}`)
	if decide.Code != http.StatusOK {
		t.Fatalf("decision = %d %s", decide.Code, decide.Body)
	}
	var completed accounting.Request
	if err := json.Unmarshal(decide.Body.Bytes(), &completed); err != nil ||
		completed.State != "completed" {
		t.Fatalf("decision body = %s, %v", decide.Body, err)
	}
	var outboxEvents int
	if err := f.accounting.QueryRow(t.Context(), `SELECT count(*) FROM outbox
		WHERE event_type IN ($1, $2)`, "io.civiclevy.accounting.suspense_cleared",
		"io.civiclevy.accounting.payment_allocated").Scan(&outboxEvents); err != nil ||
		outboxEvents != 2 {
		t.Fatalf("clearance outbox events = %d, %v", outboxEvents, err)
	}
	f.dispatchUntil(t, func() bool {
		var account string
		err := f.payments.QueryRow(t.Context(), `SELECT coalesce(account_reference, '')
			FROM payments.payment_part_outcome WHERE reference = $1`,
			f.paymentRef+"-1").Scan(&account)
		return err == nil && account != ""
	})
	assertClearedUnmatchedPart(t, f, suspense)
	assertAppliedUnmatchedReceipt(t, f)
	after := f.authenticated(t, http.MethodGet, paymentsmodule.UnmatchedBankLinesPath,
		"accounting-a", "")
	var resolved []paymentsmodule.UnmatchedBankLine
	if err := json.Unmarshal(after.Body.Bytes(), &resolved); err != nil || len(resolved) != 0 {
		t.Fatalf("queue after clearance = %s, %v", after.Body, err)
	}
}

func assertClearedUnmatchedPart(t *testing.T, f *unmatchedWiring, suspense string) {
	t.Helper()
	var state, account, suspenseRef, journal string
	err := f.payments.QueryRow(t.Context(), `SELECT state, coalesce(account_reference, ''),
		coalesce(suspense_reference, ''), coalesce(journal_reference, '')
		FROM payments.payment_part_outcome WHERE reference = $1`,
		f.paymentRef+"-1").Scan(&state, &account, &suspenseRef, &journal)
	if err != nil || (state != paymentsmodule.PaymentPartStateCleared &&
		state != paymentsmodule.PaymentPartStateAllocated) ||
		account != f.account || suspenseRef != suspense || journal == "" {
		t.Fatalf("part state=%q account=%q suspense=%q journal=%q, %v",
			state, account, suspenseRef, journal, err)
	}
}

func TestUnmatchedBankLinesRoutesWiring(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	registry := NewRegistryFacts(&fakeRegistryFactsSource{})
	if routes := unmatchedBankLinesRoutes(nil, pack, c, registry); routes != nil {
		t.Fatalf("nil store routes = %v", routes)
	}
	if routes := unmatchedBankLinesRoutes(new(store.Store), nil, c, registry); routes != nil {
		t.Fatalf("nil pack routes = %v", routes)
	}
	if routes := unmatchedBankLinesRoutes(new(store.Store), pack, nil, registry); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := unmatchedBankLinesRoutes(new(store.Store), pack, c, nil); routes != nil {
		t.Fatalf("nil registry routes = %v", routes)
	}
	if routes := unmatchedBankLinesRoutes(new(store.Store), pack, c, registry); len(routes) != 1 {
		t.Fatalf("unmatched routes = %d, want 1", len(routes))
	}
}

func assertAppliedUnmatchedReceipt(t *testing.T, f *unmatchedWiring) {
	t.Helper()
	var state, paymentReference string
	var creditID int64
	err := f.accounting.QueryRow(t.Context(), `SELECT state, coalesce(credit_id, 0), payment_reference
		FROM receipt WHERE payment_reference = $1`, f.paymentRef+"-1").
		Scan(&state, &creditID, &paymentReference)
	if err != nil || state != "applied" || creditID == 0 || paymentReference != f.paymentRef+"-1" {
		t.Fatalf("receipt state=%q credit=%d payment=%q, %v",
			state, creditID, paymentReference, err)
	}
	var allocatedPayment, allocatedAccount string
	err = f.accounting.QueryRow(t.Context(), `SELECT data->>'payment_reference',
		data->>'account_reference' FROM outbox
		WHERE event_type = $1 AND subject = $2`,
		"io.civiclevy.accounting.payment_allocated", f.paymentRef+"-1").
		Scan(&allocatedPayment, &allocatedAccount)
	if err != nil || allocatedPayment != f.paymentRef+"-1" || allocatedAccount != f.account {
		t.Fatalf("allocation receipt payment=%q account=%q, %v",
			allocatedPayment, allocatedAccount, err)
	}
}
