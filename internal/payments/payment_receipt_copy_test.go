package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func receiptCopyOfficer(id string) auth.Principal {
	return auth.Principal{
		ID: domain.PrincipalID(id), Roles: []auth.Role{RolePaymentsOfficer}, Office: "A",
	}
}

func receiptCopyBody(reason string) string {
	return fmt.Sprintf(`{"reason":%q}`, reason)
}

func receiptCopyRequest(t *testing.T, h http.Handler, actor auth.Principal, method, identifier,
	body string,
) *httptest.ResponseRecorder {
	t.Helper()
	path := strings.Replace(PaymentReceiptCopiesPath, "{receipt}", identifier, 1)
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if actor.ID != "" {
		req = req.WithContext(auth.WithPrincipal(req.Context(), actor))
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func postReceiptCopyOK(t *testing.T, h http.Handler, actor auth.Principal, identifier,
	body string,
) PaymentReceiptCopyView {
	t.Helper()
	rec := receiptCopyRequest(t, h, actor, http.MethodPost, identifier, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("issue copy = %d %s", rec.Code, rec.Body)
	}
	var view PaymentReceiptCopyView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode receipt copy: %v", err)
	}
	return view
}

func assertReceiptCopy(t *testing.T, got PaymentReceiptCopyView, receipt string, number int,
	reason, actor string, issuedAt time.Time,
) {
	t.Helper()
	if got.ReceiptNumber != receipt || !got.Copy || got.CopyNumber != number ||
		got.Reason != reason || got.Actor != actor || !got.IssuedAt.Equal(issuedAt) {
		t.Fatalf("receipt copy = %+v, want %s copy %d %s by %s at %s",
			got, receipt, number, reason, actor, issuedAt)
	}
}

func assertReceiptCopies(t *testing.T, copies []PaymentReceiptCopyView, count int) {
	t.Helper()
	if len(copies) != count {
		t.Fatalf("receipt copies = %+v, want %d", copies, count)
	}
}

func receiptRowSnapshot(t *testing.T, st *Store, number string) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `SELECT to_jsonb(r)::text FROM payments.receipt r
		WHERE number = $1`, number).Scan(&snapshot); err != nil {
		t.Fatalf("read receipt row snapshot: %v", err)
	}
	return snapshot
}

func TestPaymentReceiptCopiesAreNumberedAndListed(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	allocated := issueAllocatedReceipt(t, f)
	base := readReceiptOK(t, f, allocated.payment.Reference)
	assertReceiptCopies(t, base.Copies, 0)
	original := receiptRowSnapshot(t, f.st, base.Number)
	issuedAt := f.clock.Now().UTC()
	first := postReceiptCopyOK(t, f.handler, receiptCopyOfficer(receiptCopyTestActorOne),
		base.Number, receiptCopyBody(receiptCopyTestReasonOne))
	assertReceiptCopy(t, first, base.Number, 1, receiptCopyTestReasonOne,
		receiptCopyTestActorOne, issuedAt)
	second := postReceiptCopyOK(t, f.handler, receiptCopyOfficer(receiptCopyTestActorTwo),
		allocated.payment.Reference, receiptCopyBody(" "+receiptCopyTestReasonTwo+" "))
	assertReceiptCopy(t, second, base.Number, 2, receiptCopyTestReasonTwo,
		receiptCopyTestActorTwo, issuedAt)
	after := readReceiptOK(t, f, base.Number)
	assertReceiptCopies(t, after.Copies, 2)
	assertReceiptCopy(t, after.Copies[0], base.Number, 1, receiptCopyTestReasonOne,
		receiptCopyTestActorOne, issuedAt)
	assertReceiptCopy(t, after.Copies[1], base.Number, 2, receiptCopyTestReasonTwo,
		receiptCopyTestActorTwo, issuedAt)
	assertReceiptOriginalUnchanged(t, base, after, original, receiptRowSnapshot(t, f.st, base.Number))
}

func assertReceiptOriginalUnchanged(t *testing.T, before, after PaymentReceiptView,
	original, current string,
) {
	t.Helper()
	if current != original {
		t.Fatalf("original receipt row changed: before=%s after=%s", original, current)
	}
	before.Copies, after.Copies = nil, nil
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("original receipt view changed: before=%+v after=%+v", before, after)
	}
}

func TestPaymentReceiptCopyRequiresConfiguredReason(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	allocated := issueAllocatedReceipt(t, f)
	officer := receiptCopyOfficer(receiptCopyTestActorOne)
	for _, body := range []string{`{}`, receiptCopyBody("   ")} {
		rec := receiptCopyRequest(t, f.handler, officer, http.MethodPost,
			allocated.payment.Reference, body)
		assertPaymentCancelProblem(t, rec, http.StatusUnprocessableEntity,
			paymentReceiptCopyReasonPointer, paymentReceiptCopyReasonRequired)
	}
	unknown := receiptCopyRequest(t, f.handler, officer, http.MethodPost,
		allocated.payment.Reference, receiptCopyBody(receiptCopyTestOtherCode))
	assertPaymentCancelProblem(t, unknown, http.StatusUnprocessableEntity,
		paymentReceiptCopyReasonPointer, paymentReceiptCopyReasonUnknown)
	view := readReceiptOK(t, f, allocated.payment.Reference)
	assertReceiptCopies(t, view.Copies, 0)
}

func TestPaymentReceiptCopyAccessAndErrors(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	allocated := issueAllocatedReceipt(t, f)
	officer := receiptCopyOfficer(receiptCopyTestActorOne)
	valid := receiptCopyBody(receiptCopyTestReasonOne)
	assertReceiptCopyRefusals(t, f, allocated.payment.Reference, valid)
	assertReceiptCopyRequestErrors(t, f, officer, valid)
	if view := readReceiptOK(t, f, allocated.payment.Reference); len(view.Copies) != 0 {
		t.Fatalf("refused copies were recorded: %+v", view.Copies)
	}
}

func assertReceiptCopyRefusals(t *testing.T, f receiptTestFixture, payment, valid string) {
	t.Helper()
	anonymous := receiptCopyRequest(t, f.handler, auth.Principal{}, http.MethodPost, payment, valid)
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous copy = %d %s", anonymous.Code, anonymous.Body)
	}
	actors := []auth.Principal{
		{ID: "applicant-1", Roles: []auth.Role{auth.RoleApplicant}},
		{ID: "refund-officer-1", Roles: []auth.Role{RoleRefundOfficer}},
	}
	for _, actor := range actors {
		rec := receiptCopyRequest(t, f.handler, actor, http.MethodPost, payment, valid)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "role_missing") {
			t.Fatalf("copy by %+v = %d %s", actor, rec.Code, rec.Body)
		}
	}
	wrongMethod := receiptCopyRequest(t, f.handler, paymentTestReader(), http.MethodGet, payment, "")
	if wrongMethod.Code != http.StatusMethodNotAllowed ||
		wrongMethod.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("get copies = %d %s", wrongMethod.Code, wrongMethod.Body)
	}
}

func assertReceiptCopyRequestErrors(t *testing.T, f receiptTestFixture,
	officer auth.Principal, valid string,
) {
	t.Helper()
	malformed := receiptCopyRequest(t, f.handler, officer, http.MethodPost, "payment-receipt-1", `{`)
	if malformed.Code != http.StatusBadRequest {
		t.Fatalf("malformed copy = %d %s", malformed.Code, malformed.Body)
	}
	missing := receiptCopyRequest(t, f.handler, officer, http.MethodPost, "payment-receipt-missing", valid)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing receipt copy = %d %s", missing.Code, missing.Body)
	}
	pending := recordPayment(t, f.pay, bankPaymentRequest())
	notReady := receiptCopyRequest(t, f.handler, officer, http.MethodPost, pending.Reference, valid)
	if notReady.Code != http.StatusConflict || !strings.Contains(notReady.Body.String(), "receipt_not_ready") {
		t.Fatalf("pending receipt copy = %d %s", notReady.Code, notReady.Body)
	}
	unavailable := NewPaymentReceiptHandler(NewPaymentReceiptService(PaymentReceiptDeps{}))
	rec := receiptCopyRequest(t, unavailable, officer, http.MethodPost, pending.Reference, valid)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable copy = %d %s", rec.Code, rec.Body)
	}
	assertReceiptCopyDirectErrors(t, f, officer, pending.Reference)
}

func assertReceiptCopyDirectErrors(t *testing.T, f receiptTestFixture,
	officer auth.Principal, payment string,
) {
	t.Helper()
	request := PaymentReceiptCopyRequest{Reason: receiptCopyTestReasonOne}
	if _, err := f.svc.IssueCopy(t.Context(), officer, paymentTestRequest, " ", request); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank receipt copy error = %v, want not found", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.svc.IssueCopy(canceled, officer, paymentTestRequest, payment, request); err == nil {
		t.Fatal("canceled receipt copy succeeded")
	}
}

func TestPaymentReceiptCopyStoreErrors(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	allocated := issueAllocatedReceipt(t, f)
	view := readReceiptOK(t, f, allocated.payment.Reference)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := loadPaymentReceiptCopies(canceled, f.st, view.Number); err == nil {
		t.Fatal("load copies with canceled context succeeded")
	}
	stop := errors.New("roll back")
	err := f.st.WithTx(t.Context(), func(_ context.Context, tx pgx.Tx) error {
		if _, err := lockAndNextReceiptCopyNumber(canceled, tx, view.Number); err == nil {
			t.Fatal("canceled copy lock succeeded")
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("canceled copy lock transaction error = %v, want %v", err, stop)
	}
	duplicate := PaymentReceiptCopyView{
		ReceiptNumber: view.Number, Copy: true, CopyNumber: 1,
		Reason: receiptCopyTestReasonOne, Actor: receiptCopyTestActorOne,
		IssuedAt: f.clock.Now().UTC(),
	}
	err = f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := insertPaymentReceiptCopy(ctx, tx, duplicate); err != nil {
			return err
		}
		return insertPaymentReceiptCopy(ctx, tx, duplicate)
	})
	if err == nil {
		t.Fatal("duplicate receipt copy number accepted")
	}
}
