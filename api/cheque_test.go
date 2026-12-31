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
	chequeNoRoleToken      = "cheque-applicant"
	chequeOfficerToken     = "cheque-payments-officer"
	apiChequeAmount        = "500.00"
	apiChequeDrawer        = "Example drawer"
	apiChequeDrawerBank    = "example_bank"
	apiChequeNumber        = "000123"
	apiChequeKind          = "crossed"
	apiChequeReason        = "insufficient_funds"
	apiChequeDishonourBody = `{"reason":"insufficient_funds"}`
	apiChequeMaturityDay   = "2026-12-20"
)

func chequePathFor(template, reference string) string {
	return strings.Replace(template, "{cheque}", reference, 1)
}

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
		chequeOfficerToken: {
			ID:     "principal-cheque-payments-officer",
			Roles:  []auth.Role{paymentsmodule.RolePaymentsOfficer},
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
		chequePathFor(paymentsmodule.ChequePath, cheque.Reference))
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
		chequePathFor(paymentsmodule.ChequePath, "cheque-missing"))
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

func TestDepositedChequeDishonourPublishesEventWithoutLedgerMessage(t *testing.T) {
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
	var chequeRef string
	if err := env.payments.QueryRow(t.Context(), `SELECT reference FROM payments.cheque
		WHERE payment = $1`, payment.Reference).Scan(&chequeRef); err != nil {
		t.Fatal(err)
	}
	path := chequePathFor(paymentsmodule.ChequeDishonourPath, chequeRef)
	assertChequeDishonourRefusals(t, env, path)
	rec := tillHistoryCall(t, env, chequeOfficerToken, path, apiChequeDishonourBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("dishonour = %d %s", rec.Code, rec.Body)
	}
	var view paymentsmodule.Cheque
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil ||
		view.State != string(paymentsmodule.ChequeStateDishonoured) ||
		view.Reason != apiChequeReason || view.Revision != 3 {
		t.Fatalf("dishonoured cheque = %s, %v", rec.Body, err)
	}
	read := tillHistoryGet(t, env, chequeOfficerToken,
		chequePathFor(paymentsmodule.ChequePath, chequeRef))
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"state":"dishonoured"`) ||
		!strings.Contains(read.Body.String(), `"reason":"`+apiChequeReason+`"`) {
		t.Fatalf("read dishonoured cheque = %d %s", read.Code, read.Body)
	}
	assertDishonourEventOnly(t, env, chequeRef)
	repeat := tillHistoryCall(t, env, chequeOfficerToken, path, apiChequeDishonourBody)
	if repeat.Code != http.StatusConflict || !strings.Contains(repeat.Body.String(), "invalid_state") {
		t.Fatalf("repeat dishonour = %d %s", repeat.Code, repeat.Body)
	}
}

func assertChequeDishonourRefusals(t *testing.T, env *testEnv, path string) {
	t.Helper()
	unknown := tillHistoryCall(t, env, chequeOfficerToken, path, `{"reason":"not_a_reason"}`)
	if unknown.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(unknown.Body.String(), "dishonour_reason_unknown") ||
		!strings.Contains(unknown.Body.String(), `"pointer":"/reason"`) {
		t.Fatalf("unknown reason = %d %s", unknown.Code, unknown.Body)
	}
	blank := tillHistoryCall(t, env, chequeOfficerToken, path, `{"reason":" "}`)
	if blank.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(blank.Body.String(), "dishonour_reason_unknown") {
		t.Fatalf("blank reason = %d %s", blank.Code, blank.Body)
	}
	refused := tillHistoryCall(t, env, chequeNoRoleToken, path, apiChequeDishonourBody)
	if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), "role_missing") {
		t.Fatalf("non-officer dishonour = %d %s", refused.Code, refused.Body)
	}
	missingPath := chequePathFor(paymentsmodule.ChequeDishonourPath, "cheque-missing")
	missing := tillHistoryCall(t, env, chequeOfficerToken, missingPath, apiChequeDishonourBody)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing cheque = %d %s", missing.Code, missing.Body)
	}
}

func assertDishonourEventOnly(t *testing.T, env *testEnv, chequeRef string) {
	t.Helper()
	var events, instructions, reported, problemReports int
	err := env.payments.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.outbox WHERE event_type = $1 AND subject = $2),
		(SELECT count(*) FROM payments.instruction),
		(SELECT count(*) FROM payments.outbox WHERE event_type = $3),
		(SELECT count(*) FROM payments.payment_problem_report)`,
		paymentsmodule.ChequeDishonouredType, chequeRef,
		"io.civiclevy.payments.payment_problem_reported").
		Scan(&events, &instructions, &reported, &problemReports)
	if err != nil || events != 1 || instructions != 0 || reported != 0 || problemReports != 0 {
		t.Fatalf("events=%d instructions=%d reported=%d problems=%d, %v",
			events, instructions, reported, problemReports, err)
	}
	var receipts int
	if err := env.ledger.QueryRow(t.Context(),
		`SELECT count(*) FROM accounting.receipt`).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("ledger receipts = %d, %v; want 0", receipts, err)
	}
}
