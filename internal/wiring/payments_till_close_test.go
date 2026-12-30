package wiring

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	tillCloseSupervisorToken = "till-close-supervisor"
	tillCloseCashierToken    = "till-close-cashier"
	tillCloseFloat           = "50.00"
	tillCloseTakings         = "300.00"
	tillCloseSurplusCount    = "360.00"
	tillCloseShortageCount   = "340.00"
	tillCloseVoucher         = "26AD000001"
	tillCloseCashier         = "principal-till-close-cashier"
	tillCloseSupervisor      = "principal-till-close-supervisor"
	tillCloseOffice          = "A"
	tillCloseEmptyBody       = "{}"
	tillCloseReceiptAmount   = int64(1000)
)

type tillCloseEnv struct {
	accounting *store.Store
	payments   *store.Store
	pack       *countrypack.Pack
	handler    http.Handler
	dispatcher *delivery.Dispatcher
}

func newTillCloseEnv(t *testing.T) tillCloseEnv {
	t.Helper()
	base, registry, filing, accounting := openAccountingModuleStores(t)
	st, err := OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	stores := &Stores{Registry: registry, Filing: filing, Accounting: accounting, Payments: st}
	if err := stores.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	pack.Payments.CashOffice.Enabled = true
	services, err := Build(registry, pack, c, func(string) string { return "" },
		slog.New(slog.DiscardHandler), WithFilingStore(filing),
		WithAccountingStore(accounting), WithPaymentsStore(st))
	if err != nil {
		t.Fatal(err)
	}
	handler := server.New(c, registry, nil, tillCloseResolver(),
		Routes(pack, services)...)
	return tillCloseEnv{
		accounting: accounting, payments: st, pack: pack,
		handler: handler, dispatcher: services.Dispatcher,
	}
}

func TestTillReconciliationPostsSurplusReceipt(t *testing.T) {
	t.Parallel()
	env := newTillCloseEnv(t)
	session := tillCloseSession(t, env)
	tillClosePost(t, env.handler, tillCloseCashierToken, paymentsmodule.TillSessionClosePath,
		session, `{"counted_cash":"`+tillCloseSurplusCount+`"}`, http.StatusOK)
	reconcileTill(t, env.handler, session, tillCloseEmptyBody)
	drainPaymentAnswers(t, env.dispatcher)
	assertTillNonTaxReceipt(t, env.accounting, env.pack, "tillsurplus-"+session,
		env.pack.CashOfficeSurplusCode())
}

func TestTillReconciliationPostsShortageRecovery(t *testing.T) {
	t.Parallel()
	env := newTillCloseEnv(t)
	session := tillCloseSession(t, env)
	tillClosePost(t, env.handler, tillCloseCashierToken, paymentsmodule.TillSessionClosePath,
		session, `{"counted_cash":"`+tillCloseShortageCount+`"}`, http.StatusOK)
	reconcileTill(t, env.handler, session, `{"voucher_number":"`+tillCloseVoucher+`"}`)
	drainPaymentAnswers(t, env.dispatcher)
	assertTillNonTaxReceipt(t, env.accounting, env.pack, "tillrecovery-"+session,
		env.pack.CashOfficeRecoveryCode())
	assertTillShortageSettled(t, env.payments, session)
}

func tillCloseResolver() auth.Resolver {
	return auth.NewSyntheticResolver(map[string]auth.Principal{
		tillCloseSupervisorToken: {
			ID: tillCloseSupervisor, Roles: []auth.Role{paymentsmodule.RoleTillSupervisor},
			Office: tillCloseOffice, Offices: []auth.Office{tillCloseOffice},
		},
		tillCloseCashierToken: {
			ID: tillCloseCashier, Roles: []auth.Role{paymentsmodule.RoleCashier},
			Office: tillCloseOffice, Offices: []auth.Office{tillCloseOffice},
		},
	})
}

func tillCloseSession(t *testing.T, env tillCloseEnv) string {
	t.Helper()
	till := tillCloseCreateTill(t, env.handler)
	session := tillClosePrepare(t, env.handler, till)
	tillClosePost(t, env.handler, tillCloseCashierToken,
		paymentsmodule.TillSessionOpeningPath, session, tillCloseEmptyBody, http.StatusOK)
	reference, err := payref.Build(env.pack.Payments.References.Kind,
		env.pack.Payments.References.Prefix, "V", "00001")
	if err != nil {
		t.Fatal(err)
	}
	payment := `{"session":"` + session + `","mode":"cash","amount":"` +
		tillCloseTakings + `","reference":"` + reference + `"}`
	tillClosePost(t, env.handler, tillCloseCashierToken, paymentsmodule.CounterPaymentsPath,
		"", payment, http.StatusCreated)
	return session
}

func tillCloseCreateTill(t *testing.T, handler http.Handler) string {
	t.Helper()
	rec := serve(t, handler, http.MethodPost, paymentsmodule.TillsPath,
		tillCloseSupervisorToken, tillCloseEmptyBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create till = %d %s", rec.Code, rec.Body)
	}
	var till paymentsmodule.Till
	if err := json.Unmarshal(rec.Body.Bytes(), &till); err != nil || till.Reference == "" {
		t.Fatalf("decode till = %s, %v", rec.Body, err)
	}
	return till.Reference
}

func tillClosePrepare(t *testing.T, handler http.Handler, till string) string {
	t.Helper()
	path := strings.Replace(paymentsmodule.TillSessionsPath, "{till}", till, 1)
	rec := serve(t, handler, http.MethodPost, path, tillCloseSupervisorToken,
		`{"float":"`+tillCloseFloat+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("prepare session = %d %s", rec.Code, rec.Body)
	}
	var session paymentsmodule.TillSession
	if err := json.Unmarshal(rec.Body.Bytes(), &session); err != nil || session.Reference == "" {
		t.Fatalf("decode session = %s, %v", rec.Body, err)
	}
	return session.Reference
}

func tillClosePost(t *testing.T, handler http.Handler, token, template, session, body string,
	status int,
) {
	t.Helper()
	path := template
	if session != "" {
		path = strings.Replace(template, "{session}", session, 1)
	}
	rec := serve(t, handler, http.MethodPost, path, token, body)
	if rec.Code != status {
		t.Fatalf("POST %s = %d %s, want %d", path, rec.Code, rec.Body, status)
	}
}

func reconcileTill(t *testing.T, handler http.Handler, session, body string) {
	t.Helper()
	tillClosePost(t, handler, tillCloseSupervisorToken,
		paymentsmodule.TillSessionReconciliationPath, session, body, http.StatusOK)
}

func assertTillNonTaxReceipt(t *testing.T, accounting *store.Store,
	pack *countrypack.Pack, reference, code string,
) {
	t.Helper()
	revenue, ok := pack.RevenueAccount(code)
	if !ok {
		t.Fatal("pack code has no revenue account")
	}
	var receipts, entries int
	err := accounting.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM non_tax_receipt WHERE payment_reference = $1
		 AND currency = $2 AND bank_chart_account = '1030' AND bank_account = 'cash'
		 AND revenue_account = $3 AND amount_minor = $4),
		(SELECT count(*) FROM ledger_entry WHERE business_reference = $1
		 AND kind = 'non_tax_receipt')`, reference, pack.Currency, revenue, tillCloseReceiptAmount).
		Scan(&receipts, &entries)
	if err != nil || receipts != 1 || entries != 1 {
		t.Fatalf("non-tax receipts=%d entries=%d err=%v", receipts, entries, err)
	}
}

func assertTillShortageSettled(t *testing.T, payments *store.Store, session string) {
	t.Helper()
	var state, voucher string
	err := payments.QueryRow(t.Context(), `SELECT state, voucher_number
		FROM payments.till_shortage WHERE session = $1`, session).Scan(&state, &voucher)
	if err != nil || state != "settled" || voucher != tillCloseVoucher {
		t.Fatalf("shortage state=%q voucher=%q err=%v", state, voucher, err)
	}
}
