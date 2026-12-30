package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	tillPureSessionRef = "session-1"
	tillPureCashier    = "cashier"
	tillPureSupervisor = "supervisor"
)

type tillTransitionCase struct {
	name       string
	from       TillSessionState
	next       TillSessionState
	wantAction string
	wantState  bool
}

func TestTillSessionTransitions(t *testing.T) {
	t.Parallel()
	tests := []tillTransitionCase{
		{"prepared opens", TillSessionStatePrepared, TillSessionStateOpen, tillSessionOpenedAction, true},
		{"open suspends", TillSessionStateOpen, TillSessionStateSuspended, tillSessionSuspendedAction, true},
		{"suspended resumes", TillSessionStateSuspended, TillSessionStateOpen, tillSessionResumedAction, true},
		{"open closes blind", TillSessionStateOpen, TillSessionStateClosedBlind, tillSessionClosedBlindAction, true},
		{"suspended closes blind", TillSessionStateSuspended, TillSessionStateClosedBlind, tillSessionClosedBlindAction, true},
		{"closed blind reconciles", TillSessionStateClosedBlind, TillSessionStateReconciled, tillSessionReconciledAction, true},
		{"prepared cannot suspend", TillSessionStatePrepared, TillSessionStateSuspended, "", false},
		{"prepared cannot close blind", TillSessionStatePrepared, TillSessionStateClosedBlind, "", false},
		{"open cannot reconcile", TillSessionStateOpen, TillSessionStateReconciled, "", false},
		{"closed blind cannot reopen", TillSessionStateClosedBlind, TillSessionStateOpen, "", false},
		{"reconciled cannot reconcile again", TillSessionStateReconciled, TillSessionStateReconciled, "", false},
		{"open cannot return to prepared", TillSessionStateOpen, TillSessionStatePrepared, "", false},
		{"open cannot open again", TillSessionStateOpen, TillSessionStateOpen, "", false},
		{"suspended cannot return to prepared", TillSessionStateSuspended, TillSessionStatePrepared, "", false},
		{"unknown state refuses", TillSessionState("unknown"), TillSessionStateOpen, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertTillTransition(t, tc)
		})
	}
}

func assertTillTransition(t *testing.T, tc tillTransitionCase) {
	t.Helper()
	action, err := tc.from.Transition(tc.next)
	if !tc.wantState {
		assertTillConflict(t, err, domain.ReasonInvalidState, tillStatePointer)
		return
	}
	if err != nil || action != tc.wantAction {
		t.Fatalf("transition %s -> %s = %q, %v; want %q", tc.from, tc.next, action, err, tc.wantAction)
	}
}

func assertTillConflict(t *testing.T, err error, wantReason domain.Code, wantPointer string) {
	t.Helper()
	fields, ok := api.ConflictFields(err)
	if !ok || len(fields) != 1 || fields[0].Reason != string(wantReason) ||
		fields[0].Pointer != wantPointer || api.Status(err) != http.StatusConflict {
		t.Fatalf("error = %v fields = %+v, want %s at %s", err, fields, wantReason, wantPointer)
	}
}

func TestTillFloatAmountRules(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		raw       string
		wantValue string
		wantIssue bool
	}{
		{"whole number", "250", "250.00", false},
		{"scale form", "12.50", "12.50", false},
		{"zero allowed", "0", "0.00", false},
		{"blank", "  ", "", true},
		{"malformed", "bad", "", true},
		{"negative", "-1.00", "", true},
		{"too precise", "1.234", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertTillFloatCase(t, pack, tc.raw, tc.wantValue, tc.wantIssue)
		})
	}
}

func assertTillFloatCase(t *testing.T, pack *countrypack.Pack, raw, want string, wantIssue bool) {
	t.Helper()
	value, issue := tillFloatAmount(pack, raw)
	if wantIssue {
		if issue == nil || issue.Pointer != tillFloatPointer || issue.Reason != tillInvalidAmountReason {
			t.Fatalf("issue for %q = %+v, want %s at %s", raw, issue,
				tillInvalidAmountReason, tillFloatPointer)
		}
		return
	}
	if issue != nil || value != want {
		t.Fatalf("amount for %q = %q issue=%+v, want %q", raw, value, issue, want)
	}
}

func TestTillSuspensionCauseRules(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		raw        string
		supervisor bool
		want       string
		wantOK     bool
	}{
		{"cashier default manual", "", false, tillCauseManual, true},
		{"supervisor default forced", "", true, tillCauseForced, true},
		{"cashier manual", tillCauseManual, false, tillCauseManual, true},
		{"supervisor manual becomes forced", tillCauseManual, true, tillCauseForced, true},
		{"cashier logout", tillCauseLogout, false, tillCauseLogout, true},
		{"supervisor logout becomes forced", tillCauseLogout, true, tillCauseForced, true},
		{"supervisor forced", tillCauseForced, true, tillCauseForced, true},
		{"cashier forced refused", tillCauseForced, false, "", false},
		{"unknown refused", "other", false, "", false},
		{"unknown supervisor refused", "other", true, "", false},
		{"trimmed logout", " logout ", false, tillCauseLogout, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := tillSuspensionCause(tc.raw, tc.supervisor)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("cause(%q, %t) = %q, %t; want %q, %t",
					tc.raw, tc.supervisor, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func tillPureSessionRow() storedTillSession {
	prepared := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	opened := prepared.Add(5 * time.Minute)
	suspended := prepared.Add(10 * time.Minute)
	return storedTillSession{
		Reference: "tillsession-pure", Till: "till-pure", Supervisor: tillPureSupervisor,
		Cashier: tillPureCashier, FloatAmount: "250.00", ExpectedCash: "350.00",
		PackVersion: "EXAMPLE-1", State: string(TillSessionStateSuspended),
		SuspensionCause: tillCauseManual, Revision: 3, PreparedAt: prepared,
		OpenedAt: &opened, SuspendedAt: &suspended, UpdatedAt: suspended,
	}
}

func TestTillSessionViewHidesFloatFromCashier(t *testing.T) {
	t.Parallel()
	row := tillPureSessionRow()
	row.Variance = "-10.00"
	cashier := tillSessionView(row, false)
	if cashier.Float != "" || cashier.ExpectedCash != "" || cashier.Variance != "" ||
		cashier.Reference != row.Reference || cashier.State != row.State ||
		cashier.Cashier != row.Cashier || cashier.SuspensionCause != row.SuspensionCause ||
		cashier.OpenedAt == nil || cashier.SuspendedAt == nil {
		t.Fatalf("cashier view = %+v", cashier)
	}
	data, err := json.Marshal(cashier)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "float") || strings.Contains(string(data), row.FloatAmount) ||
		strings.Contains(string(data), "expected_cash") ||
		strings.Contains(string(data), row.ExpectedCash) ||
		strings.Contains(string(data), "variance") || strings.Contains(string(data), row.Variance) {
		t.Fatalf("cashier view leaked the float, expected cash or variance: %s", data)
	}
	supervisor := tillSessionView(row, true)
	if supervisor.Float != row.FloatAmount || supervisor.ExpectedCash != row.ExpectedCash ||
		supervisor.Variance != row.Variance {
		t.Fatalf("supervisor view = %+v", supervisor)
	}
}

func TestTillCountedAmountRules(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name       string
		raw        string
		pointer    string
		required   bool
		wantValue  string
		wantReason string
	}{
		{"required count", "340", tillCountedCashPointer, true, "340.00", ""},
		{"optional absent defaults zero", "", tillCountedChequesPointer, false, "0.00", ""},
		{"missing required count", " ", tillCountedCashPointer, true, "", string(domain.ReasonCountRequired)},
		{"malformed count", "bad", tillCountedCashPointer, true, "", tillInvalidAmountReason},
		{"negative count", "-1.00", tillCountedCashPointer, true, "", tillInvalidAmountReason},
		{"too precise", "1.234", tillCountedCashPointer, true, "", tillInvalidAmountReason},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, issue := tillCountedAmount(pack, tc.raw, tc.pointer, tc.required)
			if tc.wantReason == "" {
				if issue != nil || got != tc.wantValue {
					t.Fatalf("count(%q) = %q issue=%+v, want %q", tc.raw, got, issue, tc.wantValue)
				}
				return
			}
			if issue == nil || issue.Pointer != tc.pointer || issue.Reason != tc.wantReason {
				t.Fatalf("count(%q) issue = %+v, want %s at %s", tc.raw, issue, tc.wantReason, tc.pointer)
			}
		})
	}
}

func TestParseSignedMoney(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, raw, want string
		wantErr         bool
	}{
		{"negative", "-10.00", "-10.00", false},
		{"zero", "0.00", "0.00", false},
		{"positive", "10.00", "10.00", false},
		{"malformed", "bad", "", true},
		{"double sign", "--1.00", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseSignedMoney(pack, tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseSignedMoney(%q) = %q, want error", tc.raw, got.String())
				}
				return
			}
			if err != nil || got.String() != tc.want {
				t.Fatalf("parseSignedMoney(%q) = %q, %v; want %q", tc.raw, got.String(), err, tc.want)
			}
		})
	}
}

func TestTillVarianceCountedLessExpected(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, expected, counted, want string
	}{
		{"shortage", "350.00", "340.00", "-10.00"},
		{"balanced", "350.00", "350.00", "0.00"},
		{"surplus", "350.00", "360.00", "10.00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tillVariance(pack, tc.expected, tc.counted)
			if err != nil || got.String() != tc.want {
				t.Fatalf("variance(%q, %q) = %q, %v; want %q", tc.expected, tc.counted, got.String(), err, tc.want)
			}
		})
	}
	if _, err := tillVariance(pack, "bad", "1.00"); err == nil {
		t.Fatal("malformed expected cash accepted")
	}
	if _, err := tillVariance(pack, "1.00", "bad"); err == nil {
		t.Fatal("malformed counted cash accepted")
	}
}

func TestTillRowHelpersMoveStateAndRevision(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	row := storedTillSession{
		Reference: "tillsession-pure", Till: "till-pure", Supervisor: tillPureSupervisor,
		State: string(TillSessionStatePrepared), Revision: 1, PreparedAt: at, UpdatedAt: at,
	}
	opened := openedSessionRow(row, tillPureCashier, at.Add(time.Minute))
	if opened.State != string(TillSessionStateOpen) || opened.Cashier != tillPureCashier ||
		opened.OpenedAt == nil || !opened.OpenedAt.Equal(at.Add(time.Minute)) ||
		opened.SuspendedAt != nil || opened.SuspensionCause != "" || opened.Revision != 2 ||
		row.State != string(TillSessionStatePrepared) {
		t.Fatalf("opened row = %+v", opened)
	}
	suspended := suspendedSessionRow(opened, tillCauseLogout, at.Add(2*time.Minute))
	if suspended.State != string(TillSessionStateSuspended) ||
		suspended.SuspendedAt == nil || !suspended.SuspendedAt.Equal(at.Add(2*time.Minute)) ||
		suspended.SuspensionCause != tillCauseLogout || suspended.Revision != 3 {
		t.Fatalf("suspended row = %+v", suspended)
	}
	resumed := resumedSessionRow(suspended, at.Add(3*time.Minute))
	if resumed.State != string(TillSessionStateOpen) || resumed.SuspendedAt != nil ||
		resumed.SuspensionCause != "" || resumed.Revision != 4 ||
		resumed.OpenedAt == nil || !resumed.OpenedAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("resumed row = %+v", resumed)
	}
	till := storedTill{Reference: row.Reference, Office: "A", CreatedAt: at}
	view := tillView(till)
	if view.Reference != till.Reference || view.Office != till.Office || !view.CreatedAt.Equal(at) {
		t.Fatalf("till view = %+v", view)
	}
}

func TestTillSessionDBErrorMessageMapping(t *testing.T) {
	t.Parallel()
	if got := tillSessionDBError(nil); got != nil {
		t.Fatalf("nil error mapped to %v", got)
	}
	tests := []struct {
		name       string
		err        error
		wantReason domain.Code
		wantPtr    string
		wantSame   bool
	}{
		{"till unique", &pgconn.PgError{Code: "23505", ConstraintName: tillSessionOpenTillIndex},
			domain.ReasonTillAlreadyOpen, tillPointer, false},
		{"cashier unique", &pgconn.PgError{Code: "23505", ConstraintName: tillSessionOpenCashierIndex},
			domain.ReasonCashierHasOpenTill, tillCashierPointer, false},
		{"other unique", &pgconn.PgError{Code: "23505", ConstraintName: "other"}, "", "", true},
		{"other code", &pgconn.PgError{Code: "23514"}, "", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tillSessionDBError(tc.err)
			if tc.wantSame {
				if !errors.Is(got, tc.err) {
					t.Fatalf("mapped %v, want original %v", got, tc.err)
				}
				return
			}
			assertTillConflict(t, got, tc.wantReason, tc.wantPtr)
		})
	}
	sentinel := errors.New("database failed")
	if got := tillSessionDBError(sentinel); !errors.Is(got, sentinel) {
		t.Fatalf("plain error mapped to %v", got)
	}
}

func TestTillServiceUnavailable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var nilService *TillService
	empty := NewTillService(TillDeps{})
	withWriter := NewTillService(TillDeps{Writer: audit.NewWriter(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))})
	for _, svc := range []*TillService{nilService, empty, withWriter} {
		assertTillUnavailable(ctx, t, svc)
	}
}

func assertTillUnavailable(ctx context.Context, t *testing.T, svc *TillService) {
	t.Helper()
	if _, err := svc.CreateTill(ctx, tillSupervisor(), tillTestRequestID); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("CreateTill unavailable = %v", err)
	}
	if _, err := svc.PrepareSession(ctx, tillSupervisor(), tillTestRequestID, tillPureSessionRef,
		PrepareTillSessionRequest{Float: "1"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("PrepareSession unavailable = %v", err)
	}
	if _, err := svc.OpenSession(ctx, tillCashier(tillCashierID), tillTestRequestID, tillPureSessionRef); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("OpenSession unavailable = %v", err)
	}
	if _, err := svc.SuspendSession(ctx, tillCashier(tillCashierID), tillTestRequestID, tillPureSessionRef,
		SuspendTillSessionRequest{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("SuspendSession unavailable = %v", err)
	}
	if _, err := svc.ResumeSession(ctx, tillCashier(tillCashierID), tillTestRequestID, tillPureSessionRef); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("ResumeSession unavailable = %v", err)
	}
	if _, err := svc.CloseSession(ctx, tillCashier(tillCashierID), tillTestRequestID, tillPureSessionRef,
		CloseTillSessionRequest{CountedCash: "1"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("CloseSession unavailable = %v", err)
	}
	if _, err := svc.ReconcileSession(ctx, tillSupervisor(), tillTestRequestID, tillPureSessionRef,
		ReconcileTillSessionRequest{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("ReconcileSession unavailable = %v", err)
	}
	if _, err := svc.GetSession(ctx, tillCashier(tillCashierID), tillPureSessionRef); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("GetSession unavailable = %v", err)
	}
}
