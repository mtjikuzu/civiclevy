package payments

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestChequeStateTransitions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		from, next ChequeState
		wantAction string
		wantState  bool
	}{
		{"received deposits", ChequeStateReceived, ChequeStateDeposited, chequeDepositedAction, true},
		{"deposited clears", ChequeStateDeposited, ChequeStateCleared, chequeClearedAction, true},
		{"deposited dishonours", ChequeStateDeposited, ChequeStateDishonoured, chequeDishonouredAction, true},
		{"cleared dishonours", ChequeStateCleared, ChequeStateDishonoured, chequeDishonouredAction, true},
		{"received cannot clear", ChequeStateReceived, ChequeStateCleared, "", false},
		{"received cannot dishonour", ChequeStateReceived, ChequeStateDishonoured, "", false},
		{"deposited cannot deposit again", ChequeStateDeposited, ChequeStateDeposited, "", false},
		{"cleared cannot move", ChequeStateCleared, ChequeStateReceived, "", false},
		{"dishonoured cannot move", ChequeStateDishonoured, ChequeStateCleared, "", false},
		{"unknown state refuses", ChequeState("unknown"), ChequeStateDeposited, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertChequeTransition(t, tc.from, tc.next, tc.wantAction, tc.wantState)
		})
	}
}

func assertChequeTransition(t *testing.T, from, next ChequeState,
	wantAction string, wantState bool,
) {
	t.Helper()
	action, err := from.Transition(next)
	if !wantState {
		assertTillConflict(t, err, domain.ReasonInvalidState, chequeStatePointer)
		return
	}
	if err != nil || action != wantAction {
		t.Fatalf("transition %s -> %s = %q, %v; want %q", from, next, action, err, wantAction)
	}
}

func TestChequeDishonourReasonValidation(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	for _, tc := range []struct {
		name      string
		reason    string
		wantIssue bool
	}{
		{"configured reason", chequeTestReason, false},
		{"configured trimmed", " payment_stopped ", false},
		{"blank reason", " ", true},
		{"unknown reason", "not_a_reason", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issues := chequeDishonourIssues(pack, ChequeDishonourRequest{Reason: tc.reason})
			if !tc.wantIssue {
				if len(issues) != 0 {
					t.Fatalf("issues = %+v", issues)
				}
				return
			}
			if len(issues) != 1 || issues[0].Pointer != chequeReasonPointer ||
				issues[0].Reason != string(domain.ReasonDishonourReasonUnknown) {
				t.Fatalf("issues = %+v", issues)
			}
		})
	}
}

func TestChequeIsPersonal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind string
		want bool
	}{
		{"personal", true}, {"crossed", true}, {"", true},
		{"bank", false}, {"bank_cheque", false}, {"bank_draft", false},
		{"cashiers_cheque", false}, {"certified_cheque", false}, {"bank draft", false},
	} {
		if got := chequeIsPersonal(tc.kind); got != tc.want {
			t.Fatalf("chequeIsPersonal(%q) = %t, want %t", tc.kind, got, tc.want)
		}
	}
}

func TestChequeNumberValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value string
		want  bool
	}{
		{"digits", "000123", true},
		{"long digits", "123456789012345678901234567890123", true},
		{"letters", "CHQ-001", false},
		{"blank", "", false},
		{"space inside", "123 456", false},
		{"punctuation", "123/456", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := validChequeNumber(tc.value); got != tc.want {
				t.Fatalf("validChequeNumber(%q) = %t, want %t", tc.value, got, tc.want)
			}
		})
	}
}

func chequeCounterRequest() CounterPaymentRequest {
	return CounterPaymentRequest{
		Session: "session-1", Mode: countrypack.CashOfficeModeCheque,
		Amount: chequeTestAmount, Reference: prefValidRef,
		Drawer: chequeTestDrawer, DrawerBank: chequeTestDrawerBank,
		ChequeNumber: chequeTestNumber, Kind: chequeTestKind, MaturityDay: prefTomorrow,
	}
}

func TestCounterPaymentChequeValidation(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	pack.Payments.CashOffice.Enabled = true
	for _, tc := range []struct {
		name          string
		mutate        func(*CounterPaymentRequest)
		pointer       string
		reason        domain.Code
		includeHidden bool
	}{
		{"valid", func(*CounterPaymentRequest) {}, "", "", true},
		{"invalid number", func(r *CounterPaymentRequest) { r.ChequeNumber = "bad number" },
			chequeNumberPointer, domain.ReasonChequeNumberInvalid, false},
		{"missing drawer", func(r *CounterPaymentRequest) { r.Drawer = " " },
			chequeDrawerPointer, "required", false},
		{"missing drawer bank", func(r *CounterPaymentRequest) { r.DrawerBank = "" },
			chequeDrawerBankPointer, "required", false},
		{"missing kind", func(r *CounterPaymentRequest) { r.Kind = "" },
			chequeKindPointer, "required", false},
		{"invalid maturity day", func(r *CounterPaymentRequest) { r.MaturityDay = "2026-02-30" },
			chequeMaturityDayPointer, "invalid_date", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := chequeCounterRequest()
			tc.mutate(&req)
			assertCounterChequeIssues(t, pack, req, tc.pointer, tc.reason, tc.includeHidden)
		})
	}
}

func assertCounterChequeIssues(t *testing.T, pack *countrypack.Pack,
	req CounterPaymentRequest, pointer string, reason domain.Code, wantValue bool,
) {
	t.Helper()
	value, issues, err := counterPaymentValueFor(pack, prefToday, req)
	if err != nil {
		t.Fatal(err)
	}
	if wantValue {
		if len(issues) != 0 || value.Cheque.Drawer != chequeTestDrawer ||
			value.Cheque.DrawerBank != chequeTestDrawerBank ||
			value.Cheque.ChequeNumber != chequeTestNumber || value.Cheque.Kind != chequeTestKind ||
			value.Cheque.MaturityDay != prefTomorrow {
			t.Fatalf("value = %+v issues = %+v", value, issues)
		}
		return
	}
	if len(issues) != 1 || issues[0].Pointer != pointer ||
		issues[0].Reason != string(reason) {
		t.Fatalf("issues = %+v, want %s at %s", issues, reason, pointer)
	}
}

func TestCounterPaymentCashIgnoresChequeFields(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	req := CounterPaymentRequest{
		Session: "session-1", Mode: countrypack.CashOfficeModeCash,
		Amount: "100.00", Reference: prefValidRef,
	}
	value, issues, err := counterPaymentValueFor(pack, prefToday, req)
	if err != nil || len(issues) != 0 || value.Cheque.Drawer != "" ||
		value.Cheque.ChequeNumber != "" || value.ChequePresent {
		t.Fatalf("value = %+v issues = %+v err = %v", value, issues, err)
	}
}

func TestCounterPaymentChequeWithoutDetailsKeepsLegacyBehaviour(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	pack.Payments.CashOffice.Enabled = true
	req := CounterPaymentRequest{
		Session: "session-1", Mode: countrypack.CashOfficeModeCheque,
		Amount: chequeTestAmount, Reference: prefValidRef,
	}
	value, issues, err := counterPaymentValueFor(pack, prefToday, req)
	if err != nil || len(issues) != 0 || value.ChequePresent || value.Cheque.Drawer != "" {
		t.Fatalf("value = %+v issues = %+v err = %v", value, issues, err)
	}
}

func TestChequeViewRendersPaymentScale(t *testing.T) {
	t.Parallel()
	view, err := chequeView(chequeViewRow{
		Reference: "cheque-1", Payment: "payment-1", PaymentReference: prefValidRef,
		AmountMinor: 50000, Currency: clearTestCurrency, FractionalDigits: 2,
		Drawer: chequeTestDrawer, DrawerBank: chequeTestDrawerBank,
		ChequeNumber: chequeTestNumber, Kind: chequeTestKind, MaturityDay: prefTomorrow,
		State: string(ChequeStateDeposited), Revision: 2,
	})
	if err != nil || view.Amount != chequeTestAmount || view.State != string(ChequeStateDeposited) {
		t.Fatalf("view = %+v, %v", view, err)
	}
	broken := chequeViewRow{Currency: "", AmountMinor: 50000}
	if _, err := chequeView(broken); err == nil {
		t.Fatal("blank currency rendered")
	}
	stored, err := storedChequeView(storedCheque{Reference: "cheque-1"},
		storedPayment{PaymentReference: prefValidRef, AmountMinor: 50000,
			Currency: clearTestCurrency, FractionalDigits: 2})
	if err != nil || stored.Amount != chequeTestAmount {
		t.Fatalf("stored view = %+v, %v", stored, err)
	}
}

func TestChequeServiceUnavailableWithoutStore(t *testing.T) {
	t.Parallel()
	svc := NewChequeService(ChequeDeps{})
	if _, err := svc.Get(t.Context(), tillCashier(tillCashierID), "req", "cheque-1"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("get without store = %v", err)
	}
	if _, err := svc.List(t.Context(), tillCashier(tillCashierID), "req"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("list without store = %v", err)
	}
}

func TestChequeHandlerRefusesMethodsAndMissingPrincipal(t *testing.T) {
	t.Parallel()
	handler := chequeHandler{svc: NewChequeService(ChequeDeps{})}
	actorCtx := auth.WithPrincipal(t.Context(), tillCashier(tillCashierID))
	one := tillPath(ChequePath, chequePathParam, "cheque-1")
	for _, tc := range []struct {
		name         string
		handle       func(http.ResponseWriter, *http.Request)
		ctx          context.Context
		method, path string
		want         int
	}{
		{"list method", handler.handleList, t.Context(), http.MethodPost, ChequesPath, http.StatusMethodNotAllowed},
		{"get method", handler.handleGet, t.Context(), http.MethodPost, one, http.StatusMethodNotAllowed},
		{"list principal", handler.handleList, t.Context(), http.MethodGet, ChequesPath, http.StatusUnauthorized},
		{"get principal", handler.handleGet, t.Context(), http.MethodGet, one, http.StatusUnauthorized},
		{"list unavailable", handler.handleList, actorCtx, http.MethodGet, ChequesPath, http.StatusServiceUnavailable},
		{"get unavailable", handler.handleGet, actorCtx, http.MethodGet, one, http.StatusServiceUnavailable},
		{"dishonour method", handler.handleDishonour, t.Context(), http.MethodGet, one + "/dishonour", http.StatusMethodNotAllowed},
		{"dishonour principal", handler.handleDishonour, t.Context(), http.MethodPost, one + "/dishonour", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(tc.ctx, tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			tc.handle(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
		})
	}
}
