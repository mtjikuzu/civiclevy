package payments

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	paymentTestActorID  = "payment-intake"
	paymentTestReaderID = "payment-reader"
	paymentTestRequest  = "payment-req"
	paymentCountQuery   = `SELECT count(*) FROM payments.payment`
	paymentHistoryQuery = `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment' AND action = 'payment_received'`
)

func paymentTestService(t *testing.T, st *Store) (*PaymentService, *countrypack.Pack) {
	t.Helper()
	pack, c := paymentTestPack(t)
	svc := NewPaymentService(PaymentDeps{Store: st, Pack: pack, Clock: c})
	return svc, pack
}

func paymentTestActor() auth.Principal {
	return auth.Principal{ID: paymentTestActorID, Roles: []auth.Role{auth.RoleService}, Office: "A"}
}

func paymentTestReader() auth.Principal {
	return auth.Principal{ID: paymentTestReaderID, Roles: []auth.Role{RolePaymentsOfficer}, Office: "A"}
}

func recordPayment(t *testing.T, svc *PaymentService, req RecordPaymentRequest) Payment {
	t.Helper()
	created, err := svc.Record(t.Context(), paymentTestActor(), paymentTestRequest, req)
	if err != nil {
		t.Fatalf("record payment: %v", err)
	}
	return created
}

func paymentCount(t *testing.T, st *Store, query string, args ...any) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestPaymentReceivedRecordsNoOutboxEvidence(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack := paymentTestService(t, st)
	created := recordPayment(t, svc, bankPaymentRequest())
	assertRecordedPayment(t, created, pack)
	if got := paymentCount(t, st, `SELECT count(*) FROM payments.outbox`); got != 0 {
		t.Fatalf("outbox rows = %d, want 0", got)
	}
	if got := paymentCount(t, st, paymentCountQuery); got != 1 {
		t.Fatalf("payment rows = %d, want 1", got)
	}
	if got := paymentCount(t, st, `SELECT count(*) FROM payments.payment_part
		WHERE payment_reference = $1 AND identity_kind = 'bank_account'`, created.Reference); got != 1 {
		t.Fatalf("payment parts = %d, want 1", got)
	}
	if got := paymentCount(t, st, `SELECT count(*) FROM history_record
		WHERE target = $1 AND action = 'payment_received'
		AND next_state = 'received'`, created.Reference); got != 1 {
		t.Fatalf("payment history rows = %d, want 1", got)
	}
}

func assertRecordedPayment(t *testing.T, created Payment, pack *countrypack.Pack) {
	t.Helper()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if !strings.HasPrefix(created.Reference, paymentReferencePrefix) ||
		created.State != PaymentStateReceived || created.Channel != paymentTestChannel ||
		created.BankAccount != paymentTestBank || created.ValueOn != paymentTestDay ||
		created.Amount != paymentTestAmount || created.Currency != pack.Currency ||
		created.PayerReference != paymentTestPayer || created.Provider != "" ||
		created.ProviderReference != "" || created.EntryReference != paymentTestBankRef ||
		created.Revision != 1 || !created.CreatedAt.Equal(at) || !created.UpdatedAt.Equal(at) {
		t.Fatalf("created payment = %+v", created)
	}
}

func TestPaymentIdentityReplayReturnsFirst(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	first := recordPayment(t, svc, bankPaymentRequest())
	spaced := bankPaymentRequest()
	spaced.Amount = " " + paymentTestAmount + " "
	spaced.EntryReference = " " + paymentTestBankRef + " "
	again := recordPayment(t, svc, spaced)
	if !reflect.DeepEqual(again, first) {
		t.Fatalf("bank replay = %+v, want %+v", again, first)
	}
	provider := recordPayment(t, svc, providerPaymentRequest())
	providerAgain := recordPayment(t, svc, providerPaymentRequest())
	if !reflect.DeepEqual(providerAgain, provider) || provider.Provider != paymentTestProvider ||
		provider.ProviderReference != paymentTestProvRef || provider.EntryReference != "" ||
		provider.Reference == first.Reference {
		t.Fatalf("provider replay = %+v first = %+v", providerAgain, provider)
	}
	if got := paymentCount(t, st, paymentCountQuery); got != 2 {
		t.Fatalf("payment rows = %d, want 2", got)
	}
	if got := paymentCount(t, st, paymentHistoryQuery); got != 2 {
		t.Fatalf("received history rows = %d, want 2", got)
	}
}

func TestPaymentIdentityChangedContentConflicts(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	bank := recordPayment(t, svc, bankPaymentRequest())
	changedBank := bankPaymentRequest()
	changedBank.Amount = "999.00"
	_, err := svc.Record(t.Context(), paymentTestActor(), paymentTestRequest, changedBank)
	assertPaymentConflict(t, err, paymentEntryRefPointer)
	provider := recordPayment(t, svc, providerPaymentRequest())
	changedProvider := providerPaymentRequest()
	changedProvider.PayerReference = "Another payer"
	_, err = svc.Record(t.Context(), paymentTestActor(), paymentTestRequest, changedProvider)
	assertPaymentConflict(t, err, paymentProviderRefPointer)
	if got := paymentCount(t, st, paymentCountQuery); got != 2 {
		t.Fatalf("payment rows = %d, want 2", got)
	}
	if got := paymentCount(t, st, paymentHistoryQuery); got != 2 {
		t.Fatalf("received history rows = %d, want 2", got)
	}
	if bank.Reference == provider.Reference {
		t.Fatalf("bank and provider payments share reference %q", bank.Reference)
	}
}

func assertPaymentConflict(t *testing.T, err error, pointer string) {
	t.Helper()
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) || conflict.Conflict().Reason != domain.ReasonPaymentReferenceConflict ||
		conflict.Conflict().Pointer != pointer {
		t.Fatalf("conflict = %#v, %v", conflict, err)
	}
}

func TestPaymentRecordRejectsFutureValueDay(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	req := bankPaymentRequest()
	req.ValueOn = paymentTestFutureDay
	payment, err := svc.Record(t.Context(), paymentTestActor(), paymentTestRequest, req)
	assertPaymentValidation(t, payment, err, paymentValueOnPointer, paymentReasonValueFuture)
	zero := bankPaymentRequest()
	zero.Amount = "0.00"
	payment, err = svc.Record(t.Context(), paymentTestActor(), paymentTestRequest, zero)
	assertPaymentValidation(t, payment, err, paymentAmountPointer, paymentReasonAmountInvalid)
	if got := paymentCount(t, st, paymentCountQuery); got != 0 {
		t.Fatalf("payment rows = %d, want 0", got)
	}
}

func assertPaymentValidation(t *testing.T, payment Payment, err error, pointer, reason string) {
	t.Helper()
	var validation *fieldValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
		validation.Issues[0].Pointer != pointer || validation.Issues[0].Reason != reason ||
		payment.Reference != "" {
		t.Fatalf("validation = %#v, payment=%+v err=%v", validation, payment, err)
	}
}

func TestPaymentGetReadsAndAudits(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	created := recordPayment(t, svc, bankPaymentRequest())
	read, err := svc.Get(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference)
	if err != nil || !reflect.DeepEqual(read, created) {
		t.Fatalf("read = %+v, %v; want %+v", read, err, created)
	}
	if got := paymentCount(t, st, `SELECT count(*) FROM audit_record
		WHERE target = $1 AND action = 'protected_read' AND actor = $2`,
		created.Reference, paymentTestReaderID); got != 1 {
		t.Fatalf("read audit rows = %d, want 1", got)
	}
	if _, err := svc.Get(t.Context(), paymentTestReader(), paymentTestRequest, "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing read = %v", err)
	}
	if _, err := svc.Get(t.Context(), paymentTestReader(), paymentTestRequest, " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank read = %v", err)
	}
	applicant := auth.Principal{ID: "applicant-1", Roles: []auth.Role{auth.RoleApplicant}}
	_, err = svc.Get(t.Context(), applicant, paymentTestRequest, created.Reference)
	if conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("applicant read = %v", err)
	}
}

func TestPaymentHandlerReadsAndErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	created := recordPayment(t, svc, bankPaymentRequest())
	handler := NewPaymentHandler(svc)
	path := strings.Replace(PaymentPath, "{payment}", created.Reference, 1)
	rec := payoutHTTP(t, handler, paymentTestReader(), http.MethodGet, path, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read HTTP = %d %s", rec.Code, rec.Body)
	}
	var decoded Payment
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil || decoded.Reference != created.Reference {
		t.Fatalf("decoded read = %+v, %v", decoded, err)
	}
	assertPaymentHandlerProblem(t, handler, paymentTestReader(), http.MethodGet,
		"/api/v1/payments/missing", http.StatusNotFound, "not found")
	assertPaymentHandlerProblem(t, handler, paymentTestReader(), http.MethodPost,
		path, http.StatusMethodNotAllowed, "")
	anonymous := auth.Principal{}
	assertPaymentHandlerProblem(t, handler, anonymous, http.MethodGet,
		path, http.StatusForbidden, "role_missing")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous read = %d %s", rec.Code, rec.Body)
	}
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/unmatched", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unattended route = %d %s", rec.Code, rec.Body)
	}
}

func assertPaymentHandlerProblem(t *testing.T, handler http.Handler, actor auth.Principal,
	method, path string, status int, reason string,
) {
	t.Helper()
	rec := payoutHTTP(t, handler, actor, method, path, "")
	if rec.Code != status || (reason != "" && !strings.Contains(rec.Body.String(), reason)) {
		t.Fatalf("%s %s = %d %s; want %d %s", method, path, rec.Code, rec.Body, status, reason)
	}
}
