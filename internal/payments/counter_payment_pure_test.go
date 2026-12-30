package payments

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	counterTestDay       = "2026-12-15"
	counterTestBefore    = "2026-12-14"
	counterTestAmount    = "100.00"
	counterTestSunsetDay = "2026-12-15"
	counterTestRef       = "/reference"
)

type counterValueCase struct {
	name         string
	day          string
	request      CounterPaymentRequest
	wantAmount   string
	wantConflict domain.Code
	wantIssue    string
	wantPointer  string
	wantIssues   int
}

func counterTestPack(t *testing.T, mutate func(*countrypack.Pack)) *countrypack.Pack {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CashOffice.Enabled = true
	if mutate != nil {
		mutate(pack)
	}
	return pack
}

func counterTestReference(t *testing.T, pack *countrypack.Pack) string {
	t.Helper()
	reference, err := buildPaymentOrderReference(pack, "vat", 1)
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

func counterValueCases(t *testing.T, pack *countrypack.Pack) []counterValueCase {
	t.Helper()
	reference := counterTestReference(t, pack)
	valid := CounterPaymentRequest{
		Session: "session-1", Mode: countrypack.CashOfficeModeCash,
		Amount: counterTestAmount, Reference: reference,
	}
	return []counterValueCase{
		{name: "cash accepted", day: counterTestBefore, request: valid, wantAmount: "100.00"},
		{name: "card trimmed", day: counterTestDay, request: CounterPaymentRequest{
			Session: " session-1 ", Mode: " " + countrypack.CashOfficeModeCard + " ",
			Amount: " 10 ", Reference: " " + reference + " ",
		}, wantAmount: "10.00"},
		{name: "cheque sunset day", day: counterTestSunsetDay, request: counterRequestWithMode(valid,
			countrypack.CashOfficeModeCheque), wantConflict: domain.ReasonModeSunset, wantPointer: counterPaymentModePointer},
		{name: "cheque after sunset bad amount", day: "2026-12-16", request: counterRequestWithMode(
			counterRequestWithAmount(valid, "bad"), countrypack.CashOfficeModeCheque),
			wantConflict: domain.ReasonModeSunset, wantPointer: counterPaymentModePointer},
		{name: "unknown mode", day: counterTestDay, request: counterRequestWithMode(valid, "crypto"),
			wantIssue: reasonCashOfficeMode, wantPointer: counterPaymentModePointer, wantIssues: 1},
		{name: "zero amount", day: counterTestDay, request: counterRequestWithAmount(valid, "0.00"),
			wantIssue: reasonCashOfficeAmount, wantPointer: counterPaymentAmountPointer, wantIssues: 1},
		{name: "negative amount", day: counterTestDay, request: counterRequestWithAmount(valid, "-1.00"),
			wantIssue: reasonCashOfficeAmount, wantPointer: counterPaymentAmountPointer, wantIssues: 1},
		{name: "malformed amount", day: counterTestDay, request: counterRequestWithAmount(valid, "bad"),
			wantIssue: reasonCashOfficeAmount, wantPointer: counterPaymentAmountPointer, wantIssues: 1},
		{name: "wrong check digit", day: counterTestDay, request: counterRequestWithReference(valid,
			wrongCheckDigit(reference)), wantIssue: reasonPaymentReferenceInvalid, wantPointer: counterTestRef, wantIssues: 1},
		{name: "blank reference", day: counterTestDay, request: counterRequestWithReference(valid, " "),
			wantIssue: reasonPaymentReferenceInvalid, wantPointer: counterTestRef, wantIssues: 1},
		{name: "blank session", day: counterTestDay, request: counterRequestWithSession(valid, " "),
			wantIssue: paymentReasonRequired, wantPointer: counterPaymentSessionPointer, wantIssues: 1},
		{name: "several issues", day: counterTestDay, request: CounterPaymentRequest{},
			wantIssues: 4},
	}
}

func counterRequestWithMode(req CounterPaymentRequest, mode string) CounterPaymentRequest {
	req.Mode = mode
	return req
}

func counterRequestWithAmount(req CounterPaymentRequest, amount string) CounterPaymentRequest {
	req.Amount = amount
	return req
}

func counterRequestWithReference(req CounterPaymentRequest, reference string) CounterPaymentRequest {
	req.Reference = reference
	return req
}

func counterRequestWithSession(req CounterPaymentRequest, session string) CounterPaymentRequest {
	req.Session = session
	return req
}

func TestCounterPaymentValueRules(t *testing.T) {
	t.Parallel()
	pack := counterTestPack(t, func(pack *countrypack.Pack) {
		pack.Payments.CashOffice.Modes[countrypack.CashOfficeModeCheque] =
			countrypack.CashOfficeMode{SunsetDay: counterTestSunsetDay}
	})
	for _, tc := range counterValueCases(t, pack) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertCounterValueCase(t, pack, tc)
		})
	}
}

func assertCounterValueCase(t *testing.T, pack *countrypack.Pack, tc counterValueCase) {
	t.Helper()
	value, issues, err := counterPaymentValueFor(pack, tc.day, tc.request)
	if tc.wantConflict != "" {
		assertTillConflict(t, err, tc.wantConflict, tc.wantPointer)
		return
	}
	if tc.wantIssues > 0 {
		assertCounterValidation(t, value, err, issues, tc)
		return
	}
	if err != nil || len(issues) != 0 || value.Amount != tc.wantAmount ||
		value.Day != tc.day || value.Currency != pack.Currency ||
		value.PackVersion != pack.Edition || value.AmountMinor <= 0 ||
		value.FractionalDigits != pack.FractionalDigits {
		t.Fatalf("value = %+v issues=%+v err=%v, want amount %q", value, issues, err, tc.wantAmount)
	}
}

func assertCounterValidation(t *testing.T, value counterPaymentValue, err error,
	issues []api.FieldError, tc counterValueCase,
) {
	t.Helper()
	if err != nil || len(issues) != tc.wantIssues || value.Reference != "" {
		t.Fatalf("value = %+v issues=%+v err=%v, want %d issues", value, issues, err, tc.wantIssues)
	}
	if tc.wantIssue == "" {
		return
	}
	if issues[0].Pointer != tc.wantPointer || issues[0].Reason != tc.wantIssue {
		t.Fatalf("first issue = %+v, want %s at %s", issues[0], tc.wantIssue, tc.wantPointer)
	}
}

func TestCounterPaymentBankAccount(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mode    string
		mutate  func(*countrypack.Pack)
		want    string
		wantErr bool
	}{
		{"cash on hand", countrypack.CashOfficeModeCash, nil, "cash", false},
		{"card cash on hand", countrypack.CashOfficeModeCard, nil, "cash", false},
		{"cheque channel", countrypack.CashOfficeModeCheque, nil, "collections", false},
		{"cheque fallback", countrypack.CashOfficeModeCheque, func(pack *countrypack.Pack) {
			pack.Payments.Channels = nil
		}, "cash", false},
		{"missing cash on hand", countrypack.CashOfficeModeCash, func(pack *countrypack.Pack) {
			pack.Accounting.BankAccounts = nil
		}, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pack := counterTestPack(t, tc.mutate)
			got, err := counterPaymentBankAccount(pack, tc.mode)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrUnavailable) {
					t.Fatalf("bank account for %s = %q, %v; want unavailable", tc.mode, got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("bank account for %s = %q, %v; want %q", tc.mode, got, err, tc.want)
			}
		})
	}
	if _, err := counterPaymentBankAccount(nil, countrypack.CashOfficeModeCash); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack bank account = %v", err)
	}
}

func TestAddExpectedCashRules(t *testing.T) {
	t.Parallel()
	pack := counterTestPack(t, nil)
	tests := []struct {
		name    string
		current string
		amount  string
		want    string
		wantErr bool
	}{
		{"adds", "250.00", counterTestAmount, "350.00", false},
		{"bad current", "bad", counterTestAmount, "", true},
		{"bad amount", "250.00", "bad", "", true},
		{"overflow", "90000000000000000.00", "90000000000000000.00", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := addExpectedCash(pack, tc.current, tc.amount)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("addExpectedCash(%q, %q) = %q, want error", tc.current, tc.amount, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("addExpectedCash(%q, %q) = %q, %v; want %q",
					tc.current, tc.amount, got, err, tc.want)
			}
		})
	}
	if _, err := addExpectedCash(nil, "250.00", counterTestAmount); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack expected cash = %v", err)
	}
}

func TestChequeStrikeWindowStart(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		day     string
		window  int
		want    string
		wantErr bool
	}{
		{"thirty day window", counterTestDay, 30, "2026-11-16", false},
		{"one day window", counterTestDay, 1, counterTestDay, false},
		{"month boundary", "2026-03-01", 30, "2026-01-31", false},
		{"zero window", counterTestDay, 0, "", true},
		{"negative window", counterTestDay, -1, "", true},
		{"invalid day", "bad", 30, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := chequeStrikeWindowStart(tc.day, tc.window)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("start(%q, %d) = %q, want error", tc.day, tc.window, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("start(%q, %d) = %q, %v; want %q", tc.day, tc.window, got, err, tc.want)
			}
		})
	}
}

func TestChequeStrikesBlock(t *testing.T) {
	t.Parallel()
	tests := []struct {
		strikes, limit int
		want           bool
	}{
		{0, 3, false}, {2, 3, false}, {3, 3, true}, {4, 3, true}, {3, 0, false},
	}
	for _, tc := range tests {
		if got := chequeStrikesBlock(tc.strikes, tc.limit); got != tc.want {
			t.Fatalf("chequeStrikesBlock(%d, %d) = %t, want %t",
				tc.strikes, tc.limit, got, tc.want)
		}
	}
}

func TestCounterPaymentServiceUnavailable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	request := CounterPaymentRequest{}
	var nilService *CounterPaymentService
	empty := NewCounterPaymentService(CounterPaymentDeps{})
	clocked := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	withPack := NewCounterPaymentService(CounterPaymentDeps{Pack: counterTestPack(t, nil), Clock: clocked})
	for _, svc := range []*CounterPaymentService{nilService, empty, withPack} {
		if _, err := svc.Record(ctx, tillCashier(tillCashierID), "req", request); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("Record unavailable = %v", err)
		}
	}
}

func TestCounterPaymentHandlerGuards(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack := counterTestPack(t, nil)
	cashier := tillCashier(tillCashierID)
	disabledPack := counterTestPack(t, nil)
	disabledPack.Payments.CashOffice.Enabled = false
	disabled := NewCounterPaymentHandler(NewCounterPaymentService(CounterPaymentDeps{
		Pack: disabledPack, Clock: c,
	}))
	assertCounterHandlerStatus(t, serveCounterPayment(t, disabled, http.MethodPost,
		CounterPaymentsPath, cashier, `{}`), http.StatusNotFound)
	nilService := NewCounterPaymentHandler(nil)
	assertCounterHandlerStatus(t, serveCounterPayment(t, nilService, http.MethodPost,
		CounterPaymentsPath, cashier, `{}`), http.StatusNotFound)
	nilPack := NewCounterPaymentHandler(NewCounterPaymentService(CounterPaymentDeps{Clock: c}))
	assertCounterHandlerStatus(t, serveCounterPayment(t, nilPack, http.MethodPost,
		CounterPaymentsPath, cashier, `{}`), http.StatusNotFound)
	h := NewCounterPaymentHandler(NewCounterPaymentService(CounterPaymentDeps{Pack: pack, Clock: c}))
	assertCounterHandlerStatus(t, serveCounterPayment(t, h, http.MethodPost,
		CounterPaymentsPath, cashier, `{}`), http.StatusServiceUnavailable)
	assertCounterHandlerStatus(t, serveCounterPayment(t, h, http.MethodGet,
		CounterPaymentsPath, cashier, ``), http.StatusMethodNotAllowed)
	assertCounterHandlerStatus(t, serveCounterPayment(t, h, http.MethodPost,
		CounterPaymentsPath, auth.Principal{}, `{}`), http.StatusUnauthorized)
	assertCounterHandlerStatus(t, serveCounterPayment(t, h, http.MethodPost,
		CounterPaymentsPath, cashier, `{`), http.StatusBadRequest)
	assertCounterHandlerStatus(t, serveCounterPayment(t, h, http.MethodPost,
		CounterPaymentsPath, cashier, `{"unknown":true}`), http.StatusBadRequest)
	assertCounterHandlerStatus(t, serveCounterPayment(t, h, http.MethodPost,
		"/unmatched", cashier, `{}`), http.StatusNotFound)
}

func serveCounterPayment(t *testing.T, h http.Handler, method, path string,
	principal auth.Principal, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := cashOfficeContext(t, principal)
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertCounterHandlerStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, want)
	}
	if rec.Code == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("allow = %q, want POST", rec.Header().Get("Allow"))
	}
}

func TestCounterPaymentViewCopiesValue(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	value := counterPaymentValue{
		Session: "session-1", Mode: countrypack.CashOfficeModeCash,
		Amount: counterTestAmount, Reference: "ref-1", Day: counterTestDay,
		Currency: "example", PackVersion: "EXAMPLE-1",
	}
	view := counterPaymentView(value, "payment-1", at)
	if view.Reference != "payment-1" || view.Session != value.Session ||
		view.Mode != value.Mode || view.PaymentReference != value.Reference ||
		view.Amount != value.Amount || view.Currency != value.Currency ||
		view.State != PaymentStateReceived || !view.RecordedAt.Equal(at) {
		t.Fatalf("view = %+v", view)
	}
}
