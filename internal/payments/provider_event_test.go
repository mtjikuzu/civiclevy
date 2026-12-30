package payments_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	pcProvider    = "example_bank"
	pcSecret      = "example-callback-key"
	pcCallbackURL = "/api/v1/payment-providers/" + pcProvider + "/callbacks"
	pcBody        = `{"provider_reference":"TXN-1001","amount":"125.25","provider_status":"cleared"}`
	pcReasonSig   = "signature_invalid"
	pcReasonOld   = "callback_replayed"
	pcReasonRef   = "payment_reference_conflict"
)

type providerCallbackFixture struct {
	pack    *countrypack.Pack
	store   *payments.Store
	handler http.Handler
	now     time.Time
}

func newProviderCallbackFixture(t *testing.T) providerCallbackFixture {
	t.Helper()
	st, err := payments.OpenStore(t.Context(), storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CallbackWindowMinutes = 5
	handler := payments.NewProviderCallbackHandler(st, pack, c, map[string]string{pcProvider: pcSecret})
	return providerCallbackFixture{store: st, handler: handler, now: now, pack: pack}
}

func providerCallbackHMAC(secret, timestamp, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func providerCallbackRequest(t *testing.T, url, body string, at time.Time,
	secret, signatureOverride string,
) *http.Request {
	t.Helper()
	timestamp := strconv.FormatInt(at.Unix(), 10)
	signature := signatureOverride
	if signature == "" {
		signature = providerCallbackHMAC(secret, timestamp, body)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(payments.CallbackTimestampHeader, timestamp)
	req.Header.Set(payments.CallbackSignatureHeader, signature)
	return req
}

func (f providerCallbackFixture) post(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f providerCallbackFixture) eventCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.store.QueryRow(t.Context(),
		`SELECT count(*) FROM payments.provider_event`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func assertCallbackProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, reason string) {
	t.Helper()
	if rec.Code != status || rec.Header().Get("Content-Type") != api.ProblemMediaType {
		t.Fatalf("callback response = %d %s, want %d problem", rec.Code, rec.Body, status)
	}
	var problem struct {
		Errors []api.FieldError `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode callback problem: %v", err)
	}
	for _, issue := range problem.Errors {
		if issue.Reason == reason {
			return
		}
	}
	t.Fatalf("callback problem errors = %+v, want reason %q", problem.Errors, reason)
}

func TestProviderCallbackWrongSignatureStoresNothing(t *testing.T) {
	t.Parallel()
	f := newProviderCallbackFixture(t)
	cases := []struct {
		name      string
		secret    string
		signature string
	}{
		{"wrong secret", "other-callback-key", ""},
		{"tampered body", pcSecret, providerCallbackHMAC(pcSecret, strconv.FormatInt(f.now.Unix(), 10), pcBody+" ")},
		{"malformed signature", pcSecret, "not-hex"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := providerCallbackRequest(t, pcCallbackURL, pcBody, f.now, tc.secret, tc.signature)
			assertCallbackProblem(t, f.post(t, req), http.StatusForbidden, pcReasonSig)
			if count := f.eventCount(t); count != 0 {
				t.Fatalf("stored events after bad signature = %d, want 0", count)
			}
		})
	}
}

func TestProviderCallbackStaleTimestampRefused(t *testing.T) {
	t.Parallel()
	f := newProviderCallbackFixture(t)
	req := providerCallbackRequest(t, pcCallbackURL, pcBody, f.now.Add(-10*time.Minute), pcSecret, "")
	assertCallbackProblem(t, f.post(t, req), http.StatusForbidden, pcReasonOld)
	if count := f.eventCount(t); count != 0 {
		t.Fatalf("stored events after stale callback = %d, want 0", count)
	}
}

func TestProviderCallbackRepeatsReturnFirstAnswerAndStoreWholeBody(t *testing.T) {
	t.Parallel()
	f := newProviderCallbackFixture(t)
	var firstStatus int
	var firstBody string
	for attempt := range 3 {
		at := f.now.Add(time.Duration(attempt) * time.Second)
		rec := f.post(t, providerCallbackRequest(t, pcCallbackURL, pcBody, at, pcSecret, ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("callback attempt %d = %d %s, want 200", attempt+1, rec.Code, rec.Body)
		}
		if attempt == 0 {
			firstStatus, firstBody = rec.Code, rec.Body.String()
			continue
		}
		if rec.Code != firstStatus || rec.Body.String() != firstBody {
			t.Fatalf("callback attempt %d = %d %s, want first answer %d %s",
				attempt+1, rec.Code, rec.Body, firstStatus, firstBody)
		}
	}
	if count := f.eventCount(t); count != 1 {
		t.Fatalf("stored events after three deliveries = %d, want 1", count)
	}
	f.assertPayment(t, payments.PaymentStateCleared, 1)
	var provider, reference, extra, amount, contentSHA, signature string
	var amountMinor int64
	var rawBody []byte
	var signedAt, receivedAt time.Time
	err := f.store.QueryRow(t.Context(), `SELECT provider, provider_reference,
		body->>'provider_status', body->>'amount', amount_minor, content_sha256,
		signature, signed_at, received_at, body
		FROM payments.provider_event WHERE provider = $1`, pcProvider).Scan(
		&provider, &reference, &extra, &amount, &amountMinor, &contentSHA,
		&signature, &signedAt, &receivedAt, &rawBody)
	if err != nil {
		t.Fatalf("read stored provider event: %v", err)
	}
	if provider != pcProvider || reference != "TXN-1001" || extra != "cleared" ||
		amount != "125.25" || amountMinor != 12525 || len(contentSHA) != 64 ||
		signature == "" || !signedAt.Equal(f.now) || !receivedAt.Equal(f.now) {
		t.Fatalf("stored event = %s/%s/%s/%s/%d/%s/%s/%v/%v",
			provider, reference, extra, amount, amountMinor, contentSHA, signature, signedAt, receivedAt)
	}
	var storedBody map[string]any
	if err := json.Unmarshal(rawBody, &storedBody); err != nil || storedBody["provider_reference"] != "TXN-1001" {
		t.Fatalf("stored whole body = %s, %v", rawBody, err)
	}
}

func TestProviderCallbackSameReferenceDifferentAmountConflicts(t *testing.T) {
	t.Parallel()
	f := newProviderCallbackFixture(t)
	first := f.post(t, providerCallbackRequest(t, pcCallbackURL, pcBody, f.now, pcSecret, ""))
	if first.Code != http.StatusOK {
		t.Fatalf("first callback = %d %s", first.Code, first.Body)
	}
	changed := strings.Replace(pcBody, "125.25", "125.26", 1)
	second := f.post(t, providerCallbackRequest(t, pcCallbackURL, changed, f.now, pcSecret, ""))
	assertCallbackProblem(t, second, http.StatusConflict, pcReasonRef)
	if count := f.eventCount(t); count != 1 {
		t.Fatalf("stored events after conflict = %d, want 1", count)
	}
	var amountMinor int64
	if err := f.store.QueryRow(t.Context(), `SELECT amount_minor FROM payments.provider_event
		WHERE provider = $1 AND provider_reference = $2`, pcProvider, "TXN-1001").Scan(&amountMinor); err != nil ||
		amountMinor != 12525 {
		t.Fatalf("stored amount after conflict = %d, %v; want 12525", amountMinor, err)
	}
}

func TestProviderCallbackRejectsUnknownProviderAndInvalidRequests(t *testing.T) {
	t.Parallel()
	f := newProviderCallbackFixture(t)
	t.Run("unknown provider", func(t *testing.T) {
		t.Parallel()
		target := "/api/v1/payment-providers/unknown_provider/callbacks"
		rec := f.post(t, providerCallbackRequest(t, target, pcBody, f.now, pcSecret, ""))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("unknown provider = %d %s, want 404", rec.Code, rec.Body)
		}
	})
	t.Run("wrong method", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, pcCallbackURL, nil)
		rec := f.post(t, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("GET callback = %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
		}
	})
	t.Run("channel belongs to another provider", func(t *testing.T) {
		t.Parallel()
		body := strings.Replace(pcBody, "{", `{"channel":"card",`, 1)
		rec := f.post(t, providerCallbackRequest(t, pcCallbackURL, body, f.now, pcSecret, ""))
		assertCallbackProblem(t, rec, http.StatusConflict, "channel_not_allowed")
	})
	t.Run("malformed body", func(t *testing.T) {
		t.Parallel()
		rec := f.post(t, providerCallbackRequest(t, pcCallbackURL, `{"provider_reference":`, f.now, pcSecret, ""))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed callback = %d %s, want 400", rec.Code, rec.Body)
		}
	})
	t.Run("missing fields", func(t *testing.T) {
		t.Parallel()
		rec := f.post(t, providerCallbackRequest(t, pcCallbackURL, `{}`, f.now, pcSecret, ""))
		assertCallbackProblem(t, rec, http.StatusUnprocessableEntity, "missing")
	})
	t.Run("body too large", func(t *testing.T) {
		t.Parallel()
		large := `{"padding":"` + strings.Repeat("a", api.MaxRequestBytes) + `"}`
		rec := f.post(t, providerCallbackRequest(t, pcCallbackURL, large, f.now, pcSecret, ""))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("large callback = %d %s, want 413", rec.Code, rec.Body)
		}
	})
	if count := f.eventCount(t); count != 0 {
		t.Fatalf("stored events after invalid requests = %d, want 0", count)
	}
}

func TestProviderCallbackReceiveOnlyChannelIgnoresClearedStatus(t *testing.T) {
	t.Parallel()
	f := newProviderCallbackFixture(t)
	body := strings.Replace(pcBody, "{", `{"channel":"cheque",`, 1)
	rec := f.post(t, providerCallbackRequest(t, pcCallbackURL, body, f.now, pcSecret, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body)
	}
	f.assertPayment(t, payments.PaymentStateReceived, 0)
}

func (f providerCallbackFixture) assertPayment(t *testing.T, state string, evidence int) {
	t.Helper()
	var total, matching, messages int
	err := f.store.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (WHERE state=$1),
		(SELECT count(*) FROM payments.outbox WHERE event_type=$2)
		FROM payments.payment`, state, payments.PaymentClearedType).Scan(&total, &matching, &messages)
	if err != nil || total != 1 || matching != 1 || messages != evidence {
		t.Fatalf("payments=%d in %s=%d evidence=%d, want 1/1/%d, err=%v", total, state, matching, messages, evidence, err)
	}
}

func TestCallbackPaymentConflictRollsBackProviderEvent(t *testing.T) {
	t.Parallel()
	f := newProviderCallbackFixture(t)
	c := clock.NewFixedClock(f.now)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	svc := payments.NewPaymentService(payments.PaymentDeps{Store: f.store, Pack: pack, Clock: c})
	_, err = svc.Record(t.Context(), auth.Principal{ID: payments.Source}, "prior", payments.RecordPaymentRequest{
		Provider: pcProvider, ProviderReference: "TXN-1001", PayerReference: "TXN-1001",
		Channel: "bank_transfer", BankAccount: "collections", ValueOn: "2026-12-15", Amount: "10.00",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := f.post(t, providerCallbackRequest(t, pcCallbackURL, pcBody, f.now, pcSecret, ""))
	assertCallbackProblem(t, rec, http.StatusConflict, pcReasonRef)
	if f.eventCount(t) != 0 {
		t.Fatal("payment conflict left a provider event")
	}
	f.assertPayment(t, payments.PaymentStateReceived, 0)
}
