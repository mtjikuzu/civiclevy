package wiring

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
)

const callbackEntry = "TXN-501"

func TestProviderCallbackPostsReceiptOnClearingAccount(t *testing.T) {
	t.Parallel()
	svc, registry, ledger, pack := paymentNoticeServices(t)
	handler := server.New(svc.Clock, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	order := createNonTaxOrderOverHTTP(t, handler)
	postBankCallback(t, handler, svc, callbackEntry, order.Reference)
	ref := clearedCallbackPart(t, svc, order.Reference)
	drainPaymentAnswers(t, svc.Dispatcher)
	assertNonTaxReceipt(t, ledger, ref)
	if countRows(t, ledger, `SELECT count(*) FROM ledger_line l
		JOIN cash_reference c ON c.line_id=l.id
		WHERE l.bank_account='collections' AND l.side='debit' AND c.bank_reference=$1`, callbackEntry) != 1 {
		t.Fatal("missing provider reference on receipt cash line")
	}
}

func TestProviderCallbackBadCheckDigitsPostToSuspense(t *testing.T) {
	t.Parallel()
	svc, registry, ledger, pack := paymentNoticeServices(t)
	handler := server.New(svc.Clock, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	order := createNonTaxOrderOverHTTP(t, handler)
	postBankCallback(t, handler, svc, callbackEntry, "RF00"+order.Reference[4:])
	ref := clearedCallbackPart(t, svc, "")
	if countRows(t, svc.PaymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE data->>'payment_reference'=$1 AND NOT (data ? 'target')`, ref) != 1 {
		t.Fatal("invalid reference should leave the evidence untargeted")
	}
	drainPaymentAnswers(t, svc.Dispatcher)
	if countRows(t, ledger, `SELECT count(*) FROM receipt WHERE payment_reference=$1
		AND state='suspense' AND credit_id IS NULL AND amount_minor=5000`, ref) != 1 {
		t.Fatal("missing suspense receipt")
	}
}

func postBankCallback(t *testing.T, handler http.Handler, svc *Services, entry, reference string) {
	t.Helper()
	body := fmt.Sprintf(`{"provider_reference":%q,"amount":"50.00","payment_reference":%q}`, entry, reference)
	postSignedCallback(t, handler, svc, "example_bank", body)
}

func postSignedCallback(t *testing.T, handler http.Handler, svc *Services, provider, body string) {
	t.Helper()
	timestamp := strconv.FormatInt(svc.Clock.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte("wiring-callback-key"))
	mac.Write([]byte(timestamp + "." + body))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/payment-providers/"+provider+"/callbacks", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(payments.CallbackTimestampHeader, timestamp)
	req.Header.Set(payments.CallbackSignatureHeader, hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body)
	}
}

func clearedCallbackPart(t *testing.T, svc *Services, order string) string {
	t.Helper()
	db := svc.PaymentsStore
	var ref string
	err := db.QueryRow(t.Context(), `SELECT p.reference FROM payments.payment p
		JOIN payments.payment_part pt ON pt.payment_reference=p.reference
		WHERE p.state='cleared' AND p.channel='bank_transfer' AND p.bank_account='collections'
		AND p.amount_minor=5000 AND coalesce(p.payment_reference,'')=$1
		AND pt.provider='example_bank' AND pt.provider_reference=$2`, order, callbackEntry).Scan(&ref)
	if err != nil {
		t.Fatalf("read cleared callback payment: %v", err)
	}
	if countRows(t, db, `SELECT count(*) FROM payments.payment`) != 1 ||
		countRows(t, db, `SELECT count(*) FROM payments.outbox WHERE event_type=$1`, payments.PaymentClearedType) != 1 {
		t.Fatal("expected one payment and one cleared event")
	}
	return ref + "-1"
}
