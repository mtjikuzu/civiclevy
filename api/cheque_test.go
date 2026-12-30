package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	chequeNoRoleToken    = "cheque-applicant"
	apiChequeAmount      = "500.00"
	apiChequeDrawer      = "Example drawer"
	apiChequeDrawerBank  = "example_bank"
	apiChequeNumber      = "000123"
	apiChequeKind        = "crossed"
	apiChequeMaturityDay = "2026-12-20"
)

func chequeTokens() map[string]auth.Principal {
	return map[string]auth.Principal{
		tillHistorySupervisorToken: {
			ID:     "principal-cheque-supervisor",
			Roles:  []auth.Role{auth.Role(paymentsmodule.RoleTillSupervisor)},
			Office: tillHistoryOffice, Offices: []auth.Office{tillHistoryOffice},
		},
		tillHistoryCashierToken: {
			ID:     "principal-cheque-cashier",
			Roles:  []auth.Role{auth.Role(paymentsmodule.RoleCashier)},
			Office: tillHistoryOffice, Offices: []auth.Office{tillHistoryOffice},
		},
		chequeNoRoleToken: {
			ID:     "principal-cheque-applicant",
			Roles:  []auth.Role{auth.RoleApplicant},
			Office: tillHistoryOffice, Offices: []auth.Office{tillHistoryOffice},
		},
	}
}

func TestDepositedChequeLeavesNoLedgerReceipt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CashOffice.Enabled = true
	env := newTestEnvWithPack(t, chequeTokens(), pack)
	session := openChequeTillSession(t, env)
	reference := chequePaymentReference(t, pack)
	payment := postChequeCounterPayment(t, env, session, reference)
	assertChequeRegisterReads(t, env, payment.Reference, reference)
	assertChequeLedgerEmpty(t, env, reference)
	assertChequeReadRefusals(t, env)
}

func openChequeTillSession(t *testing.T, env *testEnv) string {
	t.Helper()
	till := tillHistoryCreateTill(t, env)
	session := tillHistoryPrepareSession(t, env, till)
	tillHistorySessionAction(t, env, paymentsmodule.TillSessionOpeningPath, session)
	return session
}

func chequePaymentReference(t *testing.T, pack *countrypack.Pack) string {
	t.Helper()
	reference, err := payref.Build(pack.Payments.References.Kind,
		pack.Payments.References.Prefix, "V", "00001")
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

func postChequeCounterPayment(t *testing.T, env *testEnv, session, reference string) paymentsmodule.CounterPayment {
	t.Helper()
	body := `{"session":"` + session + `","mode":"cheque","amount":"` + apiChequeAmount +
		`","reference":"` + reference + `","drawer":"` + apiChequeDrawer +
		`","drawer_bank":"` + apiChequeDrawerBank + `","cheque_number":"` + apiChequeNumber +
		`","kind":"` + apiChequeKind + `","maturity_day":"` + apiChequeMaturityDay + `"}`
	rec := tillHistoryCall(t, env, tillHistoryCashierToken,
		paymentsmodule.CounterPaymentsPath, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("counter cheque = %d %s", rec.Code, rec.Body)
	}
	var payment paymentsmodule.CounterPayment
	if err := json.Unmarshal(rec.Body.Bytes(), &payment); err != nil {
		t.Fatal(err)
	}
	return payment
}

func assertChequeRegisterReads(t *testing.T, env *testEnv, payment, reference string) {
	t.Helper()
	list := tillHistoryGet(t, env, tillHistoryCashierToken, paymentsmodule.ChequesPath)
	if list.Code != http.StatusOK {
		t.Fatalf("cheque list = %d %s", list.Code, list.Body)
	}
	var cheques []paymentsmodule.Cheque
	if err := json.Unmarshal(list.Body.Bytes(), &cheques); err != nil || len(cheques) != 1 {
		t.Fatalf("cheque list = %s, %v", list.Body, err)
	}
	cheque := cheques[0]
	if cheque.Payment != payment || cheque.PaymentReference != reference ||
		cheque.Amount != apiChequeAmount ||
		cheque.State != string(paymentsmodule.ChequeStateDeposited) {
		t.Fatalf("listed cheque = %+v", cheque)
	}
	one := tillHistoryGet(t, env, tillHistoryCashierToken,
		strings.Replace(paymentsmodule.ChequePath, "{cheque}", cheque.Reference, 1))
	if one.Code != http.StatusOK {
		t.Fatalf("cheque read = %d %s", one.Code, one.Body)
	}
}

func assertChequeLedgerEmpty(t *testing.T, env *testEnv, reference string) {
	t.Helper()
	var receipts, messages, paymentState int
	err := env.ledger.QueryRow(t.Context(), `SELECT count(*) FROM accounting.receipt
		WHERE payment_reference = $1`, reference).Scan(&receipts)
	if err != nil || receipts != 0 {
		t.Fatalf("ledger receipts = %d, %v; want none", receipts, err)
	}
	err = env.payments.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1`, paymentsmodule.PaymentClearedType).Scan(&messages)
	if err != nil || messages != 0 {
		t.Fatalf("cleared evidence = %d, %v; want none", messages, err)
	}
	err = env.payments.QueryRow(t.Context(), `SELECT count(*) FROM payments.payment
		WHERE state = 'received'`).Scan(&paymentState)
	if err != nil || paymentState != 1 {
		t.Fatalf("received payments = %d, %v; want one", paymentState, err)
	}
}

func assertChequeReadRefusals(t *testing.T, env *testEnv) {
	t.Helper()
	missing := tillHistoryGet(t, env, tillHistoryCashierToken,
		strings.Replace(paymentsmodule.ChequePath, "{cheque}", "cheque-missing", 1))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("unknown cheque = %d %s, want 404", missing.Code, missing.Body)
	}
	refused := tillHistoryGet(t, env, chequeNoRoleToken, paymentsmodule.ChequesPath)
	if refused.Code != http.StatusForbidden {
		t.Fatalf("non-staff cheque list = %d %s, want 403", refused.Code, refused.Body)
	}
}

func tillHistoryGet(t *testing.T, env *testEnv, token, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	return rec
}
