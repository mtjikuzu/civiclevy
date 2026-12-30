package payments

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	cbSecret    = "example-callback-key"
	cbTimestamp = "1798632000"
	cbBody      = `{"provider_reference":"TXN-1001","amount":"125.25"}`
	cbSignature = "b37c3a320acba227afef0d5c33da71e2d074bc7ff931d940f005f3697fa5d073"
)

func callbackPack() *countrypack.Pack {
	return &countrypack.Pack{Currency: "example", FractionalDigits: 2}
}

func TestCallbackSignatureVerification(t *testing.T) {
	t.Parallel()
	if got := callbackSignature([]byte(cbSecret), cbTimestamp, []byte(cbBody)); got != cbSignature {
		t.Fatalf("callbackSignature = %q, want %q", got, cbSignature)
	}
	cases := []struct {
		name      string
		secret    []byte
		timestamp string
		signature string
		body      string
		want      bool
	}{
		{"valid", []byte(cbSecret), cbTimestamp, cbSignature, cbBody, true},
		{"valid uppercase hex", []byte(cbSecret), cbTimestamp, strings.ToUpper(cbSignature), cbBody, true},
		{"empty secret", nil, cbTimestamp, cbSignature, cbBody, false},
		{"empty timestamp", []byte(cbSecret), "", cbSignature, cbBody, false},
		{"empty signature", []byte(cbSecret), cbTimestamp, "", cbBody, false},
		{"malformed signature", []byte(cbSecret), cbTimestamp, "not-hex", cbBody, false},
		{"wrong secret", []byte("other-key"), cbTimestamp, cbSignature, cbBody, false},
		{"wrong timestamp", []byte(cbSecret), "1798632001", cbSignature, cbBody, false},
		{"wrong body", []byte(cbSecret), cbTimestamp, cbSignature, cbBody + " ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := verifyCallbackSignature(tc.secret, tc.timestamp, tc.signature, []byte(tc.body))
			if got != tc.want {
				t.Fatalf("verifyCallbackSignature = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestParseCallbackTimestamp(t *testing.T) {
	t.Parallel()
	got, err := parseCallbackTimestamp(cbTimestamp)
	if err != nil || got.Unix() != 1798632000 || got.Location() != time.UTC {
		t.Fatalf("parseCallbackTimestamp = %v, %v", got, err)
	}
	for _, raw := range []string{"", " ", " 1798632000", "1798632000 ", "tomorrow", "1.5"} {
		if _, err := parseCallbackTimestamp(raw); err == nil {
			t.Errorf("parseCallbackTimestamp(%q) succeeded", raw)
		}
	}
}

func TestCallbackTimestampFreshWindow(t *testing.T) {
	t.Parallel()
	now := time.Unix(1798632000, 0).UTC()
	window := 5 * time.Minute
	cases := []struct {
		name   string
		offset time.Duration
		want   bool
	}{
		{"now", 0, true},
		{"earlier edge", -window, true},
		{"later edge", window, true},
		{"too old", -window - time.Second, false},
		{"too new", window + time.Second, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := callbackTimestampFresh(now.Add(tc.offset), now, window)
			if got != tc.want {
				t.Fatalf("callbackTimestampFresh = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestParseProviderCallbackCanonicalBody(t *testing.T) {
	t.Parallel()
	left, err := parseProviderCallback([]byte(`{"amount":"125.25","provider_reference":" TXN-1001 ","extra":{"b":1,"a":2}}`), callbackPack())
	if err != nil || left.ProviderReference != "TXN-1001" || left.AmountMinor != 12525 {
		t.Fatalf("parsed callback = %+v, %v", left, err)
	}
	right, err := parseProviderCallback([]byte(`{
		"provider_reference": " TXN-1001 ", "amount": "125.25", "extra": { "a": 2, "b": 1 }
	}`), callbackPack())
	if err != nil || string(left.CanonicalBody) != string(right.CanonicalBody) {
		t.Fatalf("canonical bodies differ: %s vs %s (%v)", left.CanonicalBody, right.CanonicalBody, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(left.CanonicalBody, &decoded); err != nil || decoded["extra"] == nil {
		t.Fatalf("canonical body = %s, %v", left.CanonicalBody, err)
	}
	if callbackContentSHA256(left.CanonicalBody) != callbackContentSHA256(right.CanonicalBody) {
		t.Fatal("canonical content hashes differ")
	}
}

func TestParseProviderCallbackRejectsBadBodies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		want error
	}{
		{"malformed", `{"provider_reference":`, api.ErrBadJSON},
		{"empty", ``, api.ErrBadJSON},
		{"multiple values", `{"provider_reference":"TXN-1","amount":"1.00"}{}`, api.ErrMultipleJSONValues},
		{"not object", `[]`, api.ErrBadJSON},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseProviderCallback([]byte(tc.body), callbackPack())
			if !errors.Is(err, tc.want) {
				t.Fatalf("parseProviderCallback error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestParseProviderCallbackFieldValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		body    string
		pointer string
		reason  string
	}{
		{"missing reference", `{"amount":"10.00"}`, "/provider_reference", "missing"},
		{"blank reference", `{"provider_reference":" ","amount":"10.00"}`, "/provider_reference", "missing"},
		{"non-string reference", `{"provider_reference":1,"amount":"10.00"}`, "/provider_reference", "invalid"},
		{"invalid channel", `{"provider_reference":"TXN-1","amount":"1","channel":false}`, "/channel", "invalid"},
		{"missing amount", `{"provider_reference":"TXN-1"}`, "/amount", "missing"},
		{"non-string amount", `{"provider_reference":"TXN-1","amount":10}`, "/amount", "invalid_amount"},
		{"malformed amount", `{"provider_reference":"TXN-1","amount":"ten"}`, "/amount", "invalid_amount"},
		{"zero amount", `{"provider_reference":"TXN-1","amount":"0.00"}`, "/amount", "invalid_amount"},
		{"negative amount", `{"provider_reference":"TXN-1","amount":"-1.00"}`, "/amount", "invalid_amount"},
		{"excess precision", `{"provider_reference":"TXN-1","amount":"1.001"}`, "/amount", "invalid_amount"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseProviderCallback([]byte(tc.body), callbackPack())
			var validation *callbackValidationError
			if !errors.As(err, &validation) || len(validation.Issues) != 1 {
				t.Fatalf("parseProviderCallback error = %v, want one validation issue", err)
			}
			issue := validation.Issues[0]
			if issue.Pointer != tc.pointer || issue.Reason != tc.reason || issue.Detail == "" {
				t.Fatalf("issue = %+v, want %s at %s", issue, tc.reason, tc.pointer)
			}
			if validation.Error() != "callback validation failed" {
				t.Fatalf("validation error text = %q", validation.Error())
			}
		})
	}
}

func TestProviderCallbackHandlerUnavailableDependencies(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{Payments: countrypack.PaymentsPolicy{
		Channels: []countrypack.PaymentChannel{{Code: "bank_transfer", Provider: "example_bank"}},
	}}
	const callbackPath = "/api/v1/payment-providers/example_bank/callbacks"
	cases := []struct {
		name    string
		handler http.Handler
		method  string
		path    string
		want    int
	}{
		{"nil pack", NewProviderCallbackHandler(&Store{}, nil, nil, nil), http.MethodPost, callbackPath, http.StatusServiceUnavailable},
		{"nil db", NewProviderCallbackHandler(nil, pack, nil, map[string]string{"example_bank": "key"}), http.MethodPost, callbackPath, http.StatusServiceUnavailable},
		{"method before dependencies", NewProviderCallbackHandler(&Store{}, nil, nil, nil), http.MethodGet, callbackPath, http.StatusMethodNotAllowed},
		{"fallback not found", NewProviderCallbackHandler(nil, pack, nil, nil), http.MethodGet, "/missing", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody)
			rec := httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s %s = %d %s, want %d", tc.method, tc.path, rec.Code, rec.Body, tc.want)
			}
		})
	}
	if _, err := recordProviderEvent(t.Context(), nil, providerEvent{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("recordProviderEvent without store = %v", err)
	}
	original := map[string]string{"example_bank": "key"}
	cloned := cloneProviderSecrets(original)
	cloned["example_bank"] = "changed"
	if original["example_bank"] != "key" {
		t.Fatal("clone mutated original secrets")
	}
}

func TestParseProviderCallbackCollectsBothIssues(t *testing.T) {
	t.Parallel()
	_, err := parseProviderCallback([]byte(`{}`), callbackPack())
	var validation *callbackValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 2 {
		t.Fatalf("empty object error = %v, want two validation issues", err)
	}
	if validation.Issues[0].Pointer != "/provider_reference" || validation.Issues[1].Pointer != "/amount" {
		t.Fatalf("issues = %+v", validation.Issues)
	}
}

func TestCallbackChannelResolutionAndChannelDates(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	const (
		mobile = "example_mobile"
		legacy = "mobile_money_legacy"
		first  = "2026-01-01"
		sunset = "2026-01-04"
	)
	type channelCase struct {
		name, code, day, want string
	}
	strict := []channelCase{
		{"effective day", legacy, first, legacy},
		{"sunset day", legacy, sunset, ""},
		{"replacement on sunset day", "", sunset, "mobile_money"},
		{"before effective day", "", "2025-12-31", ""},
		{"other provider", paymentTestChannel, first, ""},
		{"unknown explicit code", "missing", first, ""},
	}
	intake := []channelCase{
		{"explicit ended channel", legacy, sunset, legacy},
		{"explicit channel before effective day", legacy, "2025-12-31", legacy},
		{"replacement on sunset day", "", sunset, "mobile_money"},
		{"fallback before effective day", "", "2025-12-31", legacy},
		{"other provider", paymentTestChannel, first, ""},
		{"unknown explicit code", "missing", first, ""},
	}
	for _, tc := range strict {
		t.Run("strict "+tc.name, func(t *testing.T) {
			t.Parallel()
			ch, ok := callbackChannel(pack, mobile, tc.code, tc.day)
			if ok != (tc.want != "") || ch.Code != tc.want {
				t.Fatalf("channel = %q, found=%v, want %q", ch.Code, ok, tc.want)
			}
		})
	}
	for _, tc := range intake {
		t.Run("intake "+tc.name, func(t *testing.T) {
			t.Parallel()
			ch, ok := callbackIntakeChannel(pack, mobile, tc.code, tc.day)
			if ok != (tc.want != "") || ch.Code != tc.want {
				t.Fatalf("channel = %q, found=%v, want %q", ch.Code, ok, tc.want)
			}
		})
	}
	if _, ok := callbackChannel(nil, mobile, legacy, first); ok {
		t.Fatal("nil pack matched a channel")
	}
	if _, ok := callbackIntakeChannel(nil, mobile, legacy, first); ok {
		t.Fatal("nil pack matched an intake channel")
	}
}

func TestCallbackPaymentOutOfEffectChannelStillRecords(t *testing.T) {
	t.Parallel()
	pack, c := paymentTestPack(t)
	const card = "card"
	for i := range pack.Payments.Channels {
		if pack.Payments.Channels[i].Code == card {
			pack.Payments.Channels[i].SunsetDay = "2026-12-01"
		}
	}
	event := providerEvent{
		Provider: paymentTestProvider, ReceivedAt: c.Now(),
		parsedProviderCallback: parsedProviderCallback{
			ProviderReference: paymentTestProvRef, AmountMinor: 100,
		},
	}
	cmd, err := callbackPaymentCommand(pack, event)
	if err != nil || !cmd.cleared || cmd.value.Channel != card ||
		cmd.value.ValueOn != paymentTestDay || cmd.value.BankAccount == "" {
		t.Fatalf("callback payment = %+v, err=%v", cmd, err)
	}
}

func TestCallbackPaymentUsesVerifiedOrderAndPayer(t *testing.T) {
	t.Parallel()
	pack, c := paymentTestPack(t)
	ref := paymentReferenceFor(t, pack, 25)
	event := providerEvent{
		Provider: paymentTestProvider, ReceivedAt: c.Now(),
		parsedProviderCallback: parsedProviderCallback{
			ProviderReference: paymentTestProvRef, AmountMinor: 100,
			PaymentReference: ref, PayerReference: paymentTestPayer,
		},
	}
	cmd, err := callbackPaymentCommand(pack, event)
	if err != nil || !cmd.cleared || cmd.value.PaymentReference != ref ||
		cmd.value.PayerReference != paymentTestPayer || cmd.value.ValueOn != paymentTestDay {
		t.Fatalf("callback payment = %+v, err=%v", cmd, err)
	}
	event.PaymentReference = wrongCheckDigit(ref)
	event.PayerReference = ""
	cmd, err = callbackPaymentCommand(pack, event)
	if err != nil || cmd.value.PaymentReference != "" || cmd.value.PayerReference != paymentTestProvRef {
		t.Fatalf("untargeted payment = %+v, err=%v", cmd, err)
	}
}
