package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	fakeDraft    = "draft-1"
	fakeVAT      = "typereg-1"
	fakeOblig    = "obligation-1"
	fakeReturn   = "return-1"
	fakeTaxpayer = "taxpayer-1"
	fakeTIN      = "000000012"

	fakePayoutCheck = "POST /api/v1/payout-accounts/payout-1/verification"
)

// fakeService answers the calls the walkthrough makes with the shapes the real
// API returns, and lets a test break one route or hold back a background effect.
type fakeService struct {
	mu sync.Mutex
	// fail maps "METHOD /path" to the status that route answers instead.
	fail map[string]int
	// override maps "METHOD /path" to a body that replaces the usual answer.
	override map[string]string
	// notReady is how many times the readiness probe answers 503 first.
	notReady int
	// viewReady is how many times Filing's obligation list answers 409 first.
	viewReady int
	// posted and settled count the polls that see the old state before the new.
	posted, settled int
	// owedAfterPayment, when set, is the amount the ledger still shows owed once
	// the payment has settled.
	owedAfterPayment string
	// paid is set once the payment message arrives.
	paid bool
	// calls records each "METHOD /path" in order.
	calls []string
}

func (f *fakeService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	f.calls = append(f.calls, key)
	if status, ok := f.fail[key]; ok {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"title":"forced failure"}`))
		return
	}
	status, body := f.answer(r)
	if replaced, ok := f.override[key]; ok {
		body = replaced
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (f *fakeService) answer(r *http.Request) (int, string) {
	switch r.Method + " " + r.URL.Path {
	case "GET /readyz":
		if f.notReady > 0 {
			f.notReady--
			return http.StatusServiceUnavailable, `{"status":"unavailable"}`
		}
		return http.StatusOK, `{"status":"ready"}`
	case "GET /api/v1/pack":
		return http.StatusOK, `{"name":"Republic of Example","edition":"EXAMPLE-1"}`
	case "POST /api/v1/parties/drafts":
		return http.StatusCreated, `{"reference":"` + fakeDraft + `","state":"draft","revision":1}`
	case "POST /api/v1/parties/drafts/" + fakeDraft + "/evidence":
		return http.StatusCreated, `{"verified":true}`
	case "POST /api/v1/parties/drafts/" + fakeDraft + "/evidence/TURNOVERPROOF":
		return http.StatusOK, `{"review_state":"verified"}`
	case "POST /api/v1/registrations/" + fakeDraft + "/submit":
		return http.StatusOK, `{"reference":"` + fakeDraft + `","state":"submitted"}`
	case "POST /api/v1/registrations/" + fakeDraft + "/approve":
		return http.StatusOK, `{"reference":"` + fakeDraft + `","state":"completed","taxpayer":{"reference":"` +
			fakeTaxpayer + `","tin":"` + fakeTIN + `","status":"active","registered_on":"2026-12-15"}}`
	}
	return f.answerFiling(r)
}

func (f *fakeService) answerFiling(r *http.Request) (int, string) {
	switch r.Method + " " + r.URL.Path {
	case "POST /api/v1/taxpayers/" + fakeTIN + "/tax-types":
		return http.StatusOK, `{"registrations":[{"reference":"` + fakeVAT + `","type":"vat","state":"pending"}]}`
	case "POST /api/v1/taxpayers/" + fakeTIN + "/tax-types/" + fakeVAT + "/approve":
		return http.StatusOK, `{"reference":"` + fakeVAT + `","type":"vat","state":"active","fin":"VAT-1",` +
			`"effective_start":"2026-12-15","frequency":"monthly"}`
	case "GET /api/v1/registrations/" + fakeVAT + "/obligations":
		if f.viewReady > 0 {
			f.viewReady--
			return http.StatusConflict, `{"errors":[{"reason":"registration_view_not_ready"}]}`
		}
		if r.URL.Query().Get("state") == "open" {
			return http.StatusOK, `{"obligations":[{"reference":"` + fakeOblig + `","return_type":"vat_monthly",` +
				`"state":"open","period_start":"2026-12-15","period_end":"2027-01-01","effective_due_date":"2027-01-20"}]}`
		}
		return http.StatusOK, `{"obligations":[]}`
	case "POST /api/v1/due-work":
		return http.StatusOK, `{}`
	case "POST /api/v1/obligations/" + fakeOblig + "/returns":
		return http.StatusCreated, `{"reference":"` + fakeReturn + `","currency":"example","revision":1}`
	case "PUT /api/v1/returns/" + fakeReturn + "/draft":
		return http.StatusOK, `{"revision":2}`
	case "POST /api/v1/returns/" + fakeReturn + "/validation":
		return http.StatusOK, `{"issues":[],"warnings":[],"computed":{"box_05_net_tax_due":"15000.00"}}`
	case "POST /api/v1/returns/" + fakeReturn + "/submission":
		return http.StatusCreated, `{"version":1,"state":"submitted","filed_on":"2027-01-05","receipt":{"serial":"CLRECEIPT-1"}}`
	case "GET /api/v1/returns/" + fakeReturn + "/versions/1":
		if f.posted > 0 {
			f.posted--
			return http.StatusOK, `{"version":1,"state":"handed_over"}`
		}
		return http.StatusOK, `{"version":1,"state":"posted"}`
	}
	return f.answerLedger(r)
}

func (f *fakeService) answerLedger(r *http.Request) (int, string) {
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/taxpayers/" + fakeTaxpayer + "/account-balance":
		notYetDue, owed := "15000.00", "0.00"
		if f.paid {
			if f.settled > 0 {
				f.settled--
			} else {
				notYetDue = "0.00"
				if f.owedAfterPayment != "" {
					owed = f.owedAfterPayment
				}
			}
		}
		return http.StatusOK, `{"accounts":[{"registration_reference":"other","amount":"1.00"},` +
			`{"registration_reference":"` + fakeVAT + `","currency":"example","amount":"` + owed + `","kind":"none",` +
			`"not_yet_due":"` + notYetDue + `"}]}`
	case "POST /api/v1/simulated-payments/messages":
		f.paid = true
		return http.StatusCreated, `{"event_id":"payments-1"}`
	case "POST /api/v1/payout-accounts":
		return http.StatusCreated, `{"reference":"payout-1","state":"unverified"}`
	case fakePayoutCheck:
		return http.StatusOK, `{"state":"verified"}`
	case "POST /api/v1/taxpayers/" + fakeTIN + "/status-requests":
		return http.StatusOK, `{"reference":"request-1"}`
	case "POST /api/v1/taxpayers/" + fakeTIN + "/status-requests/request-1/approve":
		return http.StatusOK, `{"tin":"` + fakeTIN + `","status":"deregistered","effective_date":"2027-01-05",` +
			`"request":{"decision_state":"approved","decided_by":"principal-checker-a"}}`
	case "GET /api/v1/public/validity":
		return http.StatusOK, `{"valid":false,"status":"deregistered"}`
	}
	return http.StatusNotFound, `{"title":"no such route"}`
}

func (f *fakeService) called(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call == key {
			return true
		}
	}
	return false
}

// run starts the fake, runs the walkthrough against it and returns the
// narration, the instants the walkthrough set the clock to and the error.
func (f *fakeService) run(t *testing.T) (string, []time.Time, error) {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	var out bytes.Buffer
	var instants []time.Time
	err := Run(t.Context(), Options{
		BaseURL: server.URL,
		SetClock: func(_ context.Context, at time.Time) error {
			instants = append(instants, at)
			return nil
		},
		Out:     &out,
		Timeout: time.Second,
		Poll:    time.Millisecond,
	})
	return out.String(), instants, err
}

func TestRunNarratesEveryStepAndMovesTheClockTwice(t *testing.T) {
	t.Parallel()
	f := &fakeService{notReady: 2, viewReady: 2, posted: 2, settled: 2}
	out, instants, err := f.run(t)
	if err != nil {
		t.Fatalf("Run = %v, want nil\n%s", err, out)
	}
	for _, want := range []string{
		"LOCAL EVALUATION ONLY",
		"Step 1 of 9: Check the service is ready",
		"Step 9 of 9: Check the public record",
		"TIN:", fakeTIN,
		"VAT-1, returns monthly",
		"receipt CLRECEIPT-1",
		"15000.00 example",
		"deregistered from 2027-01-05",
		"two payments officers verified the account",
		"Walkthrough complete",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("narration lacks %q:\n%s", want, out)
		}
	}
	if len(instants) != 2 || !instants[0].Equal(registrationInstant) || !instants[1].Equal(filingInstant) {
		t.Fatalf("clock set to %v, want %v then %v", instants, registrationInstant, filingInstant)
	}
}

func TestRunWaitsForFilingBeforeMovingTheClock(t *testing.T) {
	t.Parallel()
	f := &fakeService{viewReady: 3}
	if out, _, err := f.run(t); err != nil {
		t.Fatalf("Run = %v, want nil\n%s", err, out)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	probes, dueWork := 0, -1
	for i, call := range f.calls {
		switch call {
		case "GET /api/v1/registrations/" + fakeVAT + "/obligations":
			if dueWork < 0 {
				probes++
			}
		case "POST /api/v1/due-work":
			dueWork = i
		}
	}
	if dueWork < 0 || probes < 4 {
		t.Fatalf("due work at call %d after %d view probes, want it after the view became ready (4 probes)", dueWork, probes)
	}
}

func TestRunFailsAtTheStepWhoseCallFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		fail string
		step string
	}{
		{"registration", "POST /api/v1/parties/drafts", "step 2"},
		{"evidence", "POST /api/v1/parties/drafts/" + fakeDraft + "/evidence", "step 2"},
		{"approval", "POST /api/v1/registrations/" + fakeDraft + "/approve", "step 2"},
		{"VAT request", "POST /api/v1/taxpayers/" + fakeTIN + "/tax-types", "step 3"},
		{"due work", "POST /api/v1/due-work", "step 4"},
		{"return draft", "PUT /api/v1/returns/" + fakeReturn + "/draft", "step 5"},
		{"submission", "POST /api/v1/returns/" + fakeReturn + "/submission", "step 5"},
		{"balance", "GET /api/v1/taxpayers/" + fakeTaxpayer + "/account-balance", "step 6"},
		{"payment", "POST /api/v1/simulated-payments/messages", "step 7"},
		{"register payout", "POST /api/v1/payout-accounts", "step 8"},
		{"verify payout", fakePayoutCheck, "step 8"},
		{"closure", "POST /api/v1/taxpayers/" + fakeTIN + "/status-requests", "step 8"},
		{"public lookup", "GET /api/v1/public/validity", "step 9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeService{fail: map[string]int{tc.fail: http.StatusInternalServerError}}
			out, _, err := f.run(t)
			if err == nil || !strings.Contains(err.Error(), tc.step) || !strings.Contains(err.Error(), "500") {
				t.Fatalf("Run = %v, want a %s failure naming status 500\n%s", err, tc.step, out)
			}
			if strings.Contains(out, "Walkthrough complete") {
				t.Fatalf("narration claims success after a failed step:\n%s", out)
			}
		})
	}
}

func TestRunRefusesAnswersThatContradictTheJourney(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		route    string
		body     string
		step     string
		contains string
	}{
		{"application held", "POST /api/v1/registrations/" + fakeDraft + "/approve", `{"state":"held"}`, "step 2", "completed"},
		{"no TIN", "POST /api/v1/registrations/" + fakeDraft + "/approve", `{"state":"completed"}`, "step 2", "no TIN"},
		{"taxpayer not active", "POST /api/v1/registrations/" + fakeDraft + "/approve", `{"state":"completed","taxpayer":{"tin":"1","status":"held"}}`, "step 2", "active"},
		{"two VAT registrations", "POST /api/v1/taxpayers/" + fakeTIN + "/tax-types", `{"registrations":[]}`, "step 3", "one VAT registration"},
		{"VAT not active", "POST /api/v1/taxpayers/" + fakeTIN + "/tax-types/" + fakeVAT + "/approve", `{"state":"pending"}`, "step 3", "active"},
		{"blocking issue", "POST /api/v1/returns/" + fakeReturn + "/validation", `{"issues":[{"reason":"x"}]}`, "step 5", "blocking issues"},
		{"no receipt", "POST /api/v1/returns/" + fakeReturn + "/submission", `{"version":1}`, "step 5", "receipt"},
		{"no account", "GET /api/v1/taxpayers/" + fakeTaxpayer + "/account-balance", `{"accounts":[]}`, "step 6", "no account"},
		{"payout not ready", fakePayoutCheck, `{"state":"cooling_off"}`, "step 8", "verified"},
		{"still active", "POST /api/v1/taxpayers/" + fakeTIN + "/status-requests/request-1/approve", `{"status":"active"}`, "step 8", "deregistered"},
		{"public record valid", "GET /api/v1/public/validity", `{"valid":true,"status":"active"}`, "step 9", "deregistered"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeService{override: map[string]string{tc.route: tc.body}}
			out, _, err := f.run(t)
			if err == nil || !strings.Contains(err.Error(), tc.step) || !strings.Contains(err.Error(), tc.contains) {
				t.Fatalf("Run = %v, want a %s failure mentioning %q\n%s", err, tc.step, tc.contains, out)
			}
		})
	}
}

func TestRunRefusesALedgerThatStillShowsDebtAfterPayment(t *testing.T) {
	t.Parallel()
	f := &fakeService{owedAfterPayment: "5.00"}
	out, _, err := f.run(t)
	if err == nil || !strings.Contains(err.Error(), "step 7") || !strings.Contains(err.Error(), "amount owed after payment") {
		t.Fatalf("Run = %v, want a step 7 failure about the amount owed\n%s", err, out)
	}
}

func TestRunStopsAtTheFirstFailedStep(t *testing.T) {
	t.Parallel()
	f := &fakeService{fail: map[string]int{"POST /api/v1/taxpayers/" + fakeTIN + "/tax-types": http.StatusForbidden}}
	if _, _, err := f.run(t); err == nil {
		t.Fatal("Run = nil, want the VAT request failure")
	}
	if f.called("POST /api/v1/due-work") {
		t.Fatal("the walkthrough kept going after step 3 failed")
	}
}

func TestRunFailsWhenTheServiceNeverBecomesReady(t *testing.T) {
	t.Parallel()
	f := &fakeService{notReady: 1 << 20}
	out, _, err := f.run(t)
	if err == nil || !strings.Contains(err.Error(), "step 1") || !strings.Contains(err.Error(), "readiness") {
		t.Fatalf("Run = %v, want a readiness timeout in step 1\n%s", err, out)
	}
}

func TestRunFailsWhenTheLedgerNeverSettles(t *testing.T) {
	t.Parallel()
	f := &fakeService{settled: 1 << 20}
	out, _, err := f.run(t)
	if err == nil || !strings.Contains(err.Error(), "step 7") || !strings.Contains(err.Error(), "settle") {
		t.Fatalf("Run = %v, want a settlement timeout in step 7\n%s", err, out)
	}
}

func TestRunReportsAClockItCannotSet(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(&fakeService{})
	t.Cleanup(server.Close)
	err := Run(t.Context(), Options{
		BaseURL:  server.URL,
		SetClock: func(context.Context, time.Time) error { return http.ErrNotSupported },
		Timeout:  time.Second, Poll: time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "demonstration clock") {
		t.Fatalf("Run = %v, want a clock failure", err)
	}
}

func TestRunNeedsAServiceAndAClock(t *testing.T) {
	t.Parallel()
	if err := Run(t.Context(), Options{SetClock: func(context.Context, time.Time) error { return nil }}); err == nil {
		t.Fatal("Run without a service address = nil, want an error")
	}
	if err := Run(t.Context(), Options{BaseURL: "http://127.0.0.1:1"}); err == nil {
		t.Fatal("Run without a clock setter = nil, want an error")
	}
}

func TestRunRefusesAnAnswerItCannotDecode(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	t.Cleanup(server.Close)
	err := Run(t.Context(), Options{
		BaseURL:  server.URL,
		SetClock: func(context.Context, time.Time) error { return nil },
		Timeout:  time.Second, Poll: time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "decode") {
		t.Fatalf("Run = %v, want a decode failure", err)
	}
}

func TestStatusErrorQuotesAShortenedBody(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 2*maxErrorBody)
	err := &statusError{method: http.MethodGet, path: "/p", got: 500, want: 200, body: abbreviate([]byte(long))}
	if !strings.Contains(err.Error(), "GET /p answered 500, want 200") || len(err.Error()) > maxErrorBody+100 {
		t.Fatalf("statusError = %q, want a short message naming the route and statuses", err)
	}
	if !isStatus(err, 500) || isStatus(err, 404) || isStatus(nil, 500) {
		t.Fatal("isStatus does not match on the status the error carries")
	}
}

func TestIndividualProfileIsSyntheticAndComplete(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(individualProfile())
	if err != nil {
		t.Fatalf("encode profile: %v", err)
	}
	text := string(raw)
	for _, want := range []string{`"Ada"`, `"Lovelace"`, "example.test", "000000001"} {
		if !strings.Contains(text, want) {
			t.Errorf("profile lacks %s: %s", want, text)
		}
	}
}
