package payments

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const paymentCancellationTestBody = `{"reason":"  Duplicate intake  "}`

func TestPaymentCancellationOfReceivedPayment(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	created := recordPayment(t, svc, bankPaymentRequest())
	handler := NewPaymentHandler(svc)
	assertPaymentCancellationRefusals(t, handler, st, created.Reference)
	cancelled := cancelPaymentOK(t, handler, created.Reference)
	assertCancelledPaymentView(t, cancelled, created)
	assertCancelledPaymentStored(t, st, cancelled)
	assertPaymentCancellationHistory(t, st, cancelled)
	assertNoPaymentOutbox(t, st)
	assertCancelledPaymentReadAndRepeated(t, handler, st, cancelled)
}

func TestPaymentCancellationRefusesClearedPayment(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	created := recordPayment(t, svc, bankPaymentRequest())
	if _, err := st.Exec(t.Context(),
		`UPDATE payments.payment SET state = $2 WHERE reference = $1`,
		created.Reference, PaymentStateCleared); err != nil {
		t.Fatalf("mark cleared: %v", err)
	}
	handler := NewPaymentHandler(svc)
	rec := payoutHTTP(t, handler, paymentTestReader(), http.MethodPost,
		paymentCancellationURL(created.Reference), paymentCancellationTestBody)
	assertPaymentCancelProblem(t, rec, http.StatusConflict, paymentStatePointer,
		string(domain.ReasonPaymentAlreadyCleared))
	assertPaymentStoredState(t, st, created.Reference, PaymentStateCleared)
	if got := paymentCancelledHistoryCount(t, st, created.Reference); got != 0 {
		t.Fatalf("cancellation history = %d, want 0", got)
	}
	assertNoPaymentOutbox(t, st)
}

func paymentCancellationURL(reference string) string {
	return strings.Replace(PaymentCancellationPath, "{payment}", reference, 1)
}

func cancelPaymentOK(t *testing.T, handler http.Handler, reference string) Payment {
	t.Helper()
	rec := payoutHTTP(t, handler, paymentTestReader(), http.MethodPost,
		paymentCancellationURL(reference), paymentCancellationTestBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body)
	}
	var cancelled Payment
	if err := json.Unmarshal(rec.Body.Bytes(), &cancelled); err != nil {
		t.Fatalf("decode cancelled payment: %v", err)
	}
	return cancelled
}

func assertCancelledPaymentView(t *testing.T, cancelled, created Payment) {
	t.Helper()
	if cancelled.Reference != created.Reference || cancelled.State != PaymentStateCancelled ||
		cancelled.Revision != 2 || cancelled.Channel != created.Channel ||
		cancelled.BankAccount != created.BankAccount || cancelled.ValueOn != created.ValueOn ||
		cancelled.Amount != created.Amount || cancelled.Currency != created.Currency ||
		cancelled.PayerReference != created.PayerReference ||
		cancelled.EntryReference != created.EntryReference {
		t.Fatalf("cancelled payment = %+v, created = %+v", cancelled, created)
	}
}

func assertCancelledPaymentStored(t *testing.T, st *Store, cancelled Payment) {
	t.Helper()
	assertPaymentStoredState(t, st, cancelled.Reference, PaymentStateCancelled)
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT revision FROM payments.payment WHERE reference = $1`,
		cancelled.Reference).Scan(&revision); err != nil || revision != 2 {
		t.Fatalf("payment revision = %d, %v; want 2", revision, err)
	}
}

func assertPaymentStoredState(t *testing.T, st *Store, reference, want string) {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(),
		`SELECT state FROM payments.payment WHERE reference = $1`, reference).Scan(&state); err != nil {
		t.Fatalf("read payment state: %v", err)
	}
	if state != want {
		t.Fatalf("payment state = %q, want %q", state, want)
	}
}

func assertPaymentCancellationHistory(t *testing.T, st *Store, cancelled Payment) {
	t.Helper()
	if got := paymentCancelledHistoryCount(t, st, cancelled.Reference); got != 1 {
		t.Fatalf("cancellation history = %d, want 1", got)
	}
	var actor, outcome, previous, next, reason string
	var targetRevision int
	err := st.QueryRow(t.Context(), `SELECT actor, outcome, previous_state, next_state, reason,
		target_revision FROM history_record WHERE target = $1 AND action = $2`,
		cancelled.Reference, paymentCancelledAction).Scan(
		&actor, &outcome, &previous, &next, &reason, &targetRevision)
	if err != nil || actor != paymentTestReaderID || outcome != "success" ||
		previous != PaymentStateReceived || next != PaymentStateCancelled ||
		reason != "Duplicate intake" || targetRevision != 2 {
		t.Fatalf("cancellation history = %s/%s/%s/%s/%q/%d, %v",
			actor, outcome, previous, next, reason, targetRevision, err)
	}
}

func paymentCancelledHistoryCount(t *testing.T, st *Store, reference string) int {
	t.Helper()
	return paymentCount(t, st, `SELECT count(*) FROM history_record
		WHERE target = $1 AND action = $2`, reference, paymentCancelledAction)
}

func assertNoPaymentOutbox(t *testing.T, st *Store) {
	t.Helper()
	if got := paymentCount(t, st, `SELECT count(*) FROM payments.outbox`); got != 0 {
		t.Fatalf("outbox rows = %d, want 0", got)
	}
}

func assertCancelledPaymentReadAndRepeated(t *testing.T, handler http.Handler,
	st *Store, cancelled Payment,
) {
	t.Helper()
	readPath := strings.Replace(PaymentPath, "{payment}", cancelled.Reference, 1)
	rec := payoutHTTP(t, handler, paymentTestReader(), http.MethodGet, readPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read = %d %s", rec.Code, rec.Body)
	}
	var read Payment
	if err := json.Unmarshal(rec.Body.Bytes(), &read); err != nil ||
		read.State != PaymentStateCancelled || read.Revision != 2 {
		t.Fatalf("read payment = %+v, %v", read, err)
	}
	rec = payoutHTTP(t, handler, paymentTestReader(), http.MethodPost,
		paymentCancellationURL(cancelled.Reference), paymentCancellationTestBody)
	assertPaymentCancelProblem(t, rec, http.StatusConflict, paymentStatePointer,
		string(domain.ReasonInvalidState))
	assertPaymentCancellationHistory(t, st, cancelled)
	assertNoPaymentOutbox(t, st)
}

func assertPaymentCancellationRefusals(t *testing.T, handler http.Handler,
	st *Store, reference string,
) {
	t.Helper()
	cases := []struct {
		name    string
		actor   auth.Principal
		method  string
		path    string
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"blank reason", paymentTestReader(), http.MethodPost,
			paymentCancellationURL(reference), `{"reason":"   "}`,
			http.StatusUnprocessableEntity, paymentCancellationReasonPoint,
			paymentCancellationReasonCode},
		{"wrong role", auth.Principal{ID: "cashier-1", Roles: []auth.Role{RoleCashier}},
			http.MethodPost, paymentCancellationURL(reference), paymentCancellationTestBody,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"unknown reference", paymentTestReader(), http.MethodPost,
			paymentCancellationURL("missing"), paymentCancellationTestBody,
			http.StatusNotFound, "", string(domain.CodeNotFound)},
		{"malformed body", paymentTestReader(), http.MethodPost,
			paymentCancellationURL(reference), `{"reason":`,
			http.StatusBadRequest, "", string(domain.CodeBadRequest)},
		{"wrong method", paymentTestReader(), http.MethodGet,
			paymentCancellationURL(reference), "",
			http.StatusMethodNotAllowed, "", ""},
	}
	for _, tc := range cases {
		rec := payoutHTTP(t, handler, tc.actor, tc.method, tc.path, tc.body)
		if tc.pointer != "" {
			assertPaymentCancelProblem(t, rec, tc.status, tc.pointer, tc.reason)
			continue
		}
		if rec.Code != tc.status {
			t.Fatalf("%s = %d %s, want %d", tc.name, rec.Code, rec.Body, tc.status)
		}
	}
	assertMissingPaymentCancellationPrincipal(t, handler, reference)
	assertPaymentStoredState(t, st, reference, PaymentStateReceived)
	if got := paymentCancelledHistoryCount(t, st, reference); got != 0 {
		t.Fatalf("cancellation history before cancel = %d, want 0", got)
	}
}

func assertMissingPaymentCancellationPrincipal(t *testing.T, handler http.Handler, reference string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		paymentCancellationURL(reference), strings.NewReader(paymentCancellationTestBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous cancel = %d %s, want 401", rec.Code, rec.Body)
	}
}

func assertPaymentCancelProblem(t *testing.T, rec *httptest.ResponseRecorder,
	status int, pointer, reason string,
) {
	t.Helper()
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem %s: %v", rec.Body, err)
	}
	if rec.Code != status || len(problem.Errors) != 1 ||
		problem.Errors[0].Pointer != pointer || problem.Errors[0].Reason != reason {
		t.Fatalf("problem = %d %s; want %d %s at %s",
			rec.Code, rec.Body, status, reason, pointer)
	}
}
