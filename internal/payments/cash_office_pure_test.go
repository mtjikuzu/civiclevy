package payments

import (
	"context"
	"encoding/json"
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
	coChequeMode  = countrypack.CashOfficeModeCheque
	coCashMode    = countrypack.CashOfficeModeCash
	coCardMode    = countrypack.CashOfficeModeCard
	coValidAmount = "125.50"
	coAmountPoint = "/amount"
	coModePoint   = "/mode"
	coBeforeDay   = "2026-06-29"
	coSunsetDay   = "2026-06-30"
)

func cashOfficePack(t *testing.T, sunset string) *countrypack.Pack {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	policy := &pack.Payments.CashOffice
	policy.Enabled = true
	policy.Modes[coChequeMode] = countrypack.CashOfficeMode{SunsetDay: sunset}
	policy.Modes[coCardMode] = countrypack.CashOfficeMode{}
	return pack
}

type cashOfficeValueCase struct {
	name       string
	day        string
	request    CashOfficePaymentRequest
	wantMode   string
	wantAmount string
	wantReason string
	wantPoint  string
}

func TestCashOfficePaymentValueRules(t *testing.T) {
	t.Parallel()
	pack := cashOfficePack(t, coSunsetDay)
	tests := []cashOfficeValueCase{
		{"accepted before sunset", coBeforeDay, CashOfficePaymentRequest{Mode: coChequeMode, Amount: coValidAmount}, coChequeMode, coValidAmount, "", ""},
		{"accepted card with open sunset", "2026-07-01", CashOfficePaymentRequest{Mode: coCardMode, Amount: "10"}, coCardMode, "10.00", "", ""},
		{"sunset day excluded", coSunsetDay, CashOfficePaymentRequest{Mode: coChequeMode, Amount: coValidAmount}, "", "", string(domain.ReasonModeSunset), coModePoint},
		{"after sunset with bad amount still mode_sunset", "2026-07-01", CashOfficePaymentRequest{Mode: coChequeMode, Amount: "bad"}, "", "", string(domain.ReasonModeSunset), coModePoint},
		{"before sunset with zero amount", coBeforeDay, CashOfficePaymentRequest{Mode: coChequeMode, Amount: "0.00"}, "", "", reasonCashOfficeAmount, coAmountPoint},
		{"negative amount", coBeforeDay, CashOfficePaymentRequest{Mode: coCashMode, Amount: "-1.00"}, "", "", reasonCashOfficeAmount, coAmountPoint},
		{"unknown mode", coBeforeDay, CashOfficePaymentRequest{Mode: "crypto", Amount: coValidAmount}, "", "", reasonCashOfficeMode, coModePoint},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertCashOfficeValueCase(t, pack, tc)
		})
	}
}

func assertCashOfficeValueCase(t *testing.T, pack *countrypack.Pack, tc cashOfficeValueCase) {
	t.Helper()
	value, issues, err := cashOfficePaymentValue(pack, tc.day, tc.request)
	if tc.wantReason == string(domain.ReasonModeSunset) {
		assertCashOfficeConflict(t, err, domain.ReasonModeSunset, tc.wantPoint)
		return
	}
	if tc.wantReason != "" {
		requireCashOfficeIssue(t, value, issues, err, tc)
		return
	}
	if err != nil || len(issues) != 0 || value.Mode != tc.wantMode || value.Day != tc.day || value.Amount != tc.wantAmount {
		t.Fatalf("value = %+v issues=%+v err=%v, want %s %s", value, issues, err, tc.wantMode, tc.wantAmount)
	}
}

func requireCashOfficeIssue(t *testing.T, value cashOfficeValue, issues []api.FieldError, err error, tc cashOfficeValueCase) {
	t.Helper()
	if err != nil || len(issues) == 0 {
		t.Fatalf("value = %+v issues=%+v err=%v, want validation %s at %s", value, issues, err, tc.wantReason, tc.wantPoint)
	}
	if issues[0].Pointer != tc.wantPoint || issues[0].Reason != tc.wantReason {
		t.Fatalf("issue = %+v, want %s at %s", issues[0], tc.wantReason, tc.wantPoint)
	}
}

func TestCashOfficeHandlerRefusesWhenDisabled(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	h := NewCashOfficeHandler(nil, pack, c)
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), method, CashOfficePaymentsPath, strings.NewReader(`{}`))
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s disabled cash office = %d, want 404", method, rec.Code)
		}
	}
}

func TestCashOfficeHandlerValidatesAccessAndRequest(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	pack := cashOfficePack(t, "2026-06-30")
	h := NewCashOfficeHandler(nil, pack, c)
	principal := auth.Principal{ID: "cashier-1", Roles: []auth.Role{RoleCashier}, Office: "A", Offices: []auth.Office{"A"}}
	rec := serveCashOffice(t, h, principal, `{"mode":"cash","amount":"1.00"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil store = %d %s, want 503", rec.Code, rec.Body)
	}
	assertCashOfficeProblem(t, serveCashOffice(t, h, auth.Principal{}, `{"mode":"cash","amount":"1.00"}`),
		http.StatusUnauthorized, "")
	assertCashOfficeProblem(t, serveCashOffice(t, h, auth.Principal{ID: "maker-1", Roles: []auth.Role{auth.RoleMaker}},
		`{"mode":"cash","amount":"1.00"}`), http.StatusForbidden, string(domain.ReasonRoleMissing))
	assertCashOfficeProblem(t, serveCashOffice(t, h, principal, "{"),
		http.StatusBadRequest, "")
	assertCashOfficeProblem(t, serveCashOffice(t, h, principal, `{"unknown":true}`),
		http.StatusBadRequest, "")
	get := httptest.NewRequestWithContext(cashOfficeContext(t, principal), http.MethodGet, CashOfficePaymentsPath, nil)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, get)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET cash office = %d, want 405", getRec.Code)
	}
	missing := httptest.NewRequestWithContext(cashOfficeContext(t, principal), http.MethodPost,
		"/api/v1/cash-office/unknown", nil)
	missingRec := httptest.NewRecorder()
	h.ServeHTTP(missingRec, missing)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("unknown cash office route = %d, want 404", missingRec.Code)
	}
	noClock := cashOfficeHandler{pack: pack}
	noClockRec := httptest.NewRecorder()
	noClock.serve(noClockRec, httptest.NewRequestWithContext(cashOfficeContext(t, principal),
		http.MethodPost, CashOfficePaymentsPath, strings.NewReader(`{}`)))
	if noClockRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("cash office without clock = %d, want 503", noClockRec.Code)
	}
}

func serveCashOffice(t *testing.T, h http.Handler, principal auth.Principal, body string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := cashOfficeContext(t, principal)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, CashOfficePaymentsPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func cashOfficeContext(t *testing.T, principal auth.Principal) context.Context {
	t.Helper()
	ctx := t.Context()
	if principal.ID != "" {
		ctx = auth.WithPrincipal(ctx, principal)
	}
	return ctx
}

func assertCashOfficeConflict(t *testing.T, err error, reason domain.Code, pointer string) {
	t.Helper()
	fields, ok := api.ConflictFields(err)
	if !ok || len(fields) != 1 || fields[0].Reason != string(reason) || fields[0].Pointer != pointer {
		t.Fatalf("error = %v fields=%+v, want conflict %s at %s", err, fields, reason, pointer)
	}
	if api.Status(err) != http.StatusConflict {
		t.Fatalf("status = %d, want 409", api.Status(err))
	}
}

func assertCashOfficeProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, reason string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, status)
	}
	var problem struct {
		Errors []api.FieldError `json:"errors"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &problem)
	if reason != "" && (len(problem.Errors) == 0 || problem.Errors[0].Reason != reason) {
		t.Fatalf("problem = %s, want reason %q", rec.Body, reason)
	}
}
