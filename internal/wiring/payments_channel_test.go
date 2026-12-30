package wiring

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	channelCallbackProvider   = "example_bank"
	channelCallbackSecret     = "wiring-callback-key"
	channelCallbackPath       = "/api/v1/payment-providers/" + channelCallbackProvider + "/callbacks"
	channelSuspenseReason     = "channel_not_in_effect"
	channelCallbackAmountBody = `{"provider_reference":%q,"amount":"50.00","channel":%q,"payment_reference":%q}`
)

func TestProviderCallbackOutOfEffectChannelShowsSuspenseReason(t *testing.T) {
	t.Parallel()
	svc, registry, ledger, pack := paymentNoticeServices(t)
	setChannelSunset(pack, countrypack.PaymentChannelBankTransfer, "2026-12-01")
	handler := server.New(svc.Clock, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	order := createNonTaxOrderOverHTTP(t, handler)
	postChannelCallback(t, handler, svc, order.Reference)
	ref := clearedCallbackPart(t, svc, order.Reference)
	if countRows(t, svc.PaymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1 AND NOT (data ? 'target')`, payments.PaymentClearedType) != 1 {
		t.Fatal("out-of-effect channel evidence should have no target")
	}
	drainPaymentAnswers(t, svc.Dispatcher)
	assertChannelSuspenseQueue(t, handler, ledger, ref)
}

func setChannelSunset(pack *countrypack.Pack, code, sunset string) {
	for i := range pack.Payments.Channels {
		if pack.Payments.Channels[i].Code == code {
			pack.Payments.Channels[i].SunsetDay = sunset
		}
	}
}

func postChannelCallback(t *testing.T, handler http.Handler, svc *Services, reference string) {
	t.Helper()
	body := fmt.Sprintf(channelCallbackAmountBody, callbackEntry, countrypack.PaymentChannelBankTransfer, reference)
	timestamp := strconv.FormatInt(svc.Clock.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(channelCallbackSecret))
	mac.Write([]byte(timestamp + "." + body))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, channelCallbackPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(payments.CallbackTimestampHeader, timestamp)
	req.Header.Set(payments.CallbackSignatureHeader, hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body)
	}
}

func assertChannelSuspenseQueue(t *testing.T, handler http.Handler, ledger *store.Store, reference string) {
	t.Helper()
	if countRows(t, ledger, `SELECT count(*) FROM suspense_item i
		JOIN receipt r ON r.id = i.receipt_id
		JOIN ledger_entry e ON e.id = r.entry_id
		WHERE r.payment_reference = $1 AND r.state = 'suspense'
		  AND e.reason = $2`, reference, channelSuspenseReason) != 1 {
		t.Fatal("suspense receipt missing channel_not_in_effect reason")
	}
	rec := serve(t, handler, http.MethodGet, accounting.SuspenseItemsPath, "accounting-a", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("suspense queue = %d %s", rec.Code, rec.Body)
	}
	var items []struct {
		PaymentReference string `json:"payment_reference"`
		Reason           string `json:"reason"`
	}
	err := json.Unmarshal(rec.Body.Bytes(), &items)
	if err != nil || len(items) != 1 || items[0].PaymentReference != reference ||
		items[0].Reason != channelSuspenseReason {
		t.Fatalf("suspense queue = %+v, %v", items, err)
	}
}
