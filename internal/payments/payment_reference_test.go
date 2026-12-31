package payments

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	paymentReferenceURLPrefix = "/api/v1/payment-references/"
	paymentReferenceAltClient = "192.0.2.2:5555"
	paymentReferenceRetry     = "60"
	paymentReferenceNoStore   = "no-store"
	paymentReferenceAccount   = "ACC-1"
)

func newPaymentReferenceFixture(t *testing.T, registry *paymentReferenceTestRegistry,
) (*Store, *countrypack.Pack, clock.Clock, http.Handler) {
	t.Helper()
	st := openHistoryStore(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if registry == nil {
		registry = &paymentReferenceTestRegistry{}
	}
	return st, pack, c, NewPaymentReferenceHandler(st, pack, c, registry)
}

func paymentReferenceFor(t *testing.T, pack *countrypack.Pack, number int64) string {
	t.Helper()
	reference, err := buildPaymentOrderReference(pack, orderTestVAT, number)
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

func insertPaymentReferenceOrder(t *testing.T, st *Store, row storedPaymentOrder) {
	t.Helper()
	_, err := st.Exec(t.Context(), `INSERT INTO payments.payment_order
		(reference, kind, state, account_reference, registration_reference, tax_type,
		 currency, amount_minor, open_by_component, due_date, created_at, updated_at,
		 valid_from, valid_until)
		VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, ''), $7, $8,
			'{}'::jsonb, $9::date, $10, $11, NULLIF($12, '')::date, NULLIF($13, '')::date)`,
		row.Reference, row.Kind, row.State, row.AccountReference, row.RegistrationReference,
		row.TaxType, row.Currency, row.AmountMinor, row.DueDate, row.CreatedAt,
		row.UpdatedAt, row.ValidFrom, row.ValidUntil)
	if err != nil {
		t.Fatalf("insert payment order %s: %v", row.Reference, err)
	}
}

func paymentReferenceRequest(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func wrongCheckDigit(reference string) string {
	last := reference[len(reference)-1]
	if last == '0' {
		return reference[:len(reference)-1] + "1"
	}
	return reference[:len(reference)-1] + string(last-1)
}

func TestPaymentReferenceLookupReturnsMaskedProjection(t *testing.T) {
	t.Parallel()
	registry := &paymentReferenceTestRegistry{
		registration: RegistrationFacts{TaxpayerReference: prefTaxpayer},
		payerName:    protected.Name(prefRawName),
	}
	st, pack, c, h := newPaymentReferenceFixture(t, registry)
	reference := paymentReferenceFor(t, pack, 17)
	insertPaymentReferenceOrder(t, st, storedPaymentOrder{
		Reference: reference, Kind: PaymentOrderKindLiability, State: PaymentOrderStateIssued,
		AccountReference: paymentReferenceAccount, RegistrationReference: prefRegistration,
		TaxType: orderTestVAT, Currency: pack.Currency,
		AmountMinor: prefAmountMinor, DueDate: prefDueDate,
		CreatedAt: c.Now().UTC(), UpdatedAt: c.Now().UTC(),
	})
	rec := paymentReferenceRequest(t, h, http.MethodGet, paymentReferenceURLPrefix+reference)
	if rec.Code != http.StatusOK {
		t.Fatalf("lookup status = %d %s", rec.Code, rec.Body)
	}
	assertPaymentReferenceOKHeaders(t, rec)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	want := map[string]any{
		"state":           PaymentOrderStateIssued,
		"amount_rule":     countrypack.AmountRulePartialAllowed,
		"expected_amount": "1200.00",
		"payer_name":      "Example P.",
	}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("lookup reply = %+v, want %+v", body, want)
	}
	if registry.seenRegistration != prefRegistration || registry.seenTaxpayer != prefTaxpayer {
		t.Fatalf("registry saw registration %q taxpayer %q", registry.seenRegistration, registry.seenTaxpayer)
	}
	assertPaymentReferenceNoLeak(t, rec.Body.String())
}

func assertPaymentReferenceOKHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Header().Get("Cache-Control") != paymentReferenceNoStore {
		t.Fatalf("Cache-Control = %q, want %s", rec.Header().Get("Cache-Control"), paymentReferenceNoStore)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
}

func assertPaymentReferenceNoLeak(t *testing.T, body string) {
	t.Helper()
	for _, leaked := range []string{prefRegistration, prefTaxpayer, prefRawName, paymentReferenceAccount} {
		if strings.Contains(body, leaked) {
			t.Fatalf("lookup reply leaked %q: %s", leaked, body)
		}
	}
}

func TestPaymentReferenceLookupInvalidCheckDigitReadsNoOrder(t *testing.T) {
	t.Parallel()
	registry := &paymentReferenceTestRegistry{}
	st, pack, c, h := newPaymentReferenceFixture(t, registry)
	reference := wrongCheckDigit(paymentReferenceFor(t, pack, 17))
	insertPaymentReferenceOrder(t, st, storedPaymentOrder{
		Reference: reference, Kind: PaymentOrderKindLiability, State: PaymentOrderStateIssued,
		RegistrationReference: prefRegistration, Currency: pack.Currency,
		AmountMinor: prefAmountMinor, DueDate: prefDueDate,
		CreatedAt: c.Now().UTC(), UpdatedAt: c.Now().UTC(),
	})
	rec := paymentReferenceRequest(t, h, http.MethodGet, paymentReferenceURLPrefix+reference)
	assertPaymentReferenceIssue(t, rec, http.StatusUnprocessableEntity,
		paymentReferencePointer, reasonPaymentReferenceInvalid)
	if registry.seenRegistration != "" {
		t.Fatal("invalid reference still read the order registry facts")
	}
}

func TestPaymentReferenceLookupRefusesExpiredAndClosed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		kind         string
		state        string
		ageDays      int
		validityDays int
		wantReason   domain.Code
	}{
		{"expired composed", PaymentOrderKindComposed, PaymentOrderStateIssued, 15, 14, domain.ReasonPaymentReferenceExpired},
		{"expired state", PaymentOrderKindComposed, PaymentOrderStateExpired, 15, 14, domain.ReasonPaymentReferenceExpired},
		{"paid", PaymentOrderKindLiability, PaymentOrderStatePaid, 0, 0, domain.ReasonOrderClosed},
		{"cancelled", PaymentOrderKindLiability, PaymentOrderStateCancelled, 0, 0, domain.ReasonOrderClosed},
	}
	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, pack, c, h := newPaymentReferenceFixture(t, &paymentReferenceTestRegistry{})
			created := c.Now().UTC().AddDate(0, 0, -tc.ageDays)
			row := storedPaymentOrder{
				Reference: paymentReferenceFor(t, pack, int64(index+20)), Kind: tc.kind,
				State: tc.state, RegistrationReference: prefRegistration, Currency: pack.Currency,
				AmountMinor: prefAmountMinor, DueDate: prefDueDate,
				CreatedAt: created, UpdatedAt: created,
			}
			if tc.validityDays > 0 {
				row.ValidFrom = countrypack.StatutoryDay(pack, created)
				row.ValidUntil = countrypack.StatutoryDayPlus(pack, created, tc.validityDays)
			}
			insertPaymentReferenceOrder(t, st, row)
			rec := paymentReferenceRequest(t, h, http.MethodGet, paymentReferenceURLPrefix+row.Reference)
			assertPaymentReferenceIssue(t, rec, http.StatusConflict,
				paymentReferencePointer, string(tc.wantReason))
		})
	}
}

func assertPaymentReferenceIssue(t *testing.T, rec *httptest.ResponseRecorder,
	status int, pointer, reason string,
) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, status, rec.Body)
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v; body=%s", err, rec.Body)
	}
	if len(problem.Errors) != 1 || problem.Errors[0].Pointer != pointer ||
		problem.Errors[0].Reason != reason {
		t.Fatalf("problem = %+v, want %s at %s", problem, reason, pointer)
	}
}

func TestPaymentReferenceLookupNotFound(t *testing.T) {
	t.Parallel()
	_, pack, _, h := newPaymentReferenceFixture(t, nil)
	reference := paymentReferenceFor(t, pack, 31)
	rec := paymentReferenceRequest(t, h, http.MethodGet, paymentReferenceURLPrefix+reference)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown reference status = %d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != paymentReferenceNoStore {
		t.Fatalf("unknown reference Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}

func TestPaymentReferenceHandlerRefusals(t *testing.T) {
	t.Parallel()
	_, pack, c, h := newPaymentReferenceFixture(t, nil)
	reference := paymentReferenceFor(t, pack, 32)
	post := paymentReferenceRequest(t, h, http.MethodPost, paymentReferenceURLPrefix+reference)
	if post.Code != http.StatusMethodNotAllowed || post.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST = %d Allow %q", post.Code, post.Header().Get("Allow"))
	}
	unrelated := paymentReferenceRequest(t, h, http.MethodGet, "/unrelated")
	if unrelated.Code != http.StatusNotFound {
		t.Fatalf("unrelated path = %d", unrelated.Code)
	}
	unavailable := NewPaymentReferenceHandler(nil, pack, c, &paymentReferenceTestRegistry{})
	rec := paymentReferenceRequest(t, unavailable, http.MethodGet, paymentReferenceURLPrefix+reference)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable = %d %s", rec.Code, rec.Body)
	}
}

func TestPaymentReferenceLookupRateLimit(t *testing.T) {
	t.Parallel()
	registry := &paymentReferenceTestRegistry{
		registration: RegistrationFacts{TaxpayerReference: prefTaxpayer},
		payerName:    protected.Name(prefRawName),
	}
	st, pack, c, h := newPaymentReferenceFixture(t, registry)
	pack.PublicLookup.PerClientPerMinute = 1
	reference := paymentReferenceFor(t, pack, 41)
	insertPaymentReferenceOrder(t, st, storedPaymentOrder{
		Reference: reference, Kind: PaymentOrderKindLiability, State: PaymentOrderStateIssued,
		RegistrationReference: prefRegistration, Currency: pack.Currency,
		AmountMinor: prefAmountMinor, DueDate: prefDueDate,
		CreatedAt: c.Now().UTC(), UpdatedAt: c.Now().UTC(),
	})
	path := paymentReferenceURLPrefix + reference
	if first := paymentReferenceRequest(t, h, http.MethodGet, path); first.Code != http.StatusOK {
		t.Fatalf("first lookup = %d %s", first.Code, first.Body)
	}
	limited := paymentReferenceRequest(t, h, http.MethodGet, path)
	assertPaymentReferenceRateLimited(t, limited)
	other := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	other.RemoteAddr = paymentReferenceAltClient
	otherRec := httptest.NewRecorder()
	h.ServeHTTP(otherRec, other)
	if otherRec.Code != http.StatusOK {
		t.Fatalf("other client = %d %s", otherRec.Code, otherRec.Body)
	}
}

func assertPaymentReferenceRateLimited(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("limited lookup = %d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Retry-After"); got != paymentReferenceRetry {
		t.Fatalf("Retry-After = %q, want %s", got, paymentReferenceRetry)
	}
	if rec.Header().Get("Cache-Control") != paymentReferenceNoStore {
		t.Fatalf("limited Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}
