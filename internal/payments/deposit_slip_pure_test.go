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
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	depositPureDay       = "2026-12-15"
	depositPureOffice    = "A"
	depositPureCashMode  = countrypack.CashOfficeModeCash
	depositPurePreparer  = "principal-deposit-preparer"
	depositPureApprover  = "principal-deposit-approver"
	depositPureReceiptNo = "BANK-RECEIPT-001"
)

func depositPurePack(t *testing.T) *countrypack.Pack {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CashOffice.Enabled = true
	return pack
}

func depositPureActor() auth.Principal {
	return auth.Principal{
		ID: domain.PrincipalID(depositPurePreparer), Roles: []auth.Role{RoleTillSupervisor},
		Office: depositPureOffice, Offices: []auth.Office{depositPureOffice},
	}
}

func TestDepositSlipGroupRules(t *testing.T) {
	t.Parallel()
	pack := depositPurePack(t)
	actor := depositPureActor()
	scoped := depositPureActor()
	scoped.Office = "B"
	scoped.Offices = []auth.Office{"B"}
	noOffice := depositPureActor()
	noOffice.Office = ""
	noOffice.Offices = nil
	cases := []struct {
		name       string
		actor      auth.Principal
		request    CreateDepositSlipRequest
		want       depositSlipGroup
		wantIssue  string
		wantPoint  string
		wantForbid domain.Code
	}{
		{"explicit office", actor, CreateDepositSlipRequest{Day: depositPureDay,
			Office: depositPureOffice, Mode: depositPureCashMode},
			depositSlipGroup{Day: depositPureDay, Office: depositPureOffice, Mode: depositPureCashMode},
			"", "", ""},
		{"office defaults to caller", actor, CreateDepositSlipRequest{Day: depositPureDay,
			Mode: depositPureCashMode},
			depositSlipGroup{Day: depositPureDay, Office: depositPureOffice, Mode: depositPureCashMode},
			"", "", ""},
		{"fields trimmed", actor, CreateDepositSlipRequest{Day: " " + depositPureDay + " ",
			Office: " " + depositPureOffice + " ", Mode: " " + depositPureCashMode + " "},
			depositSlipGroup{Day: depositPureDay, Office: depositPureOffice, Mode: depositPureCashMode},
			"", "", ""},
		{"missing day", actor, CreateDepositSlipRequest{Mode: depositPureCashMode},
			depositSlipGroup{}, paymentReasonRequired, depositSlipDayPointer, ""},
		{"malformed day", actor, CreateDepositSlipRequest{Day: "2026-02-30",
			Mode: depositPureCashMode},
			depositSlipGroup{}, paymentReasonInvalid, depositSlipDayPointer, ""},
		{"unknown mode", actor, CreateDepositSlipRequest{Day: depositPureDay, Mode: "crypto"},
			depositSlipGroup{}, reasonCashOfficeMode, depositSlipModePointer, ""},
		{"missing office", noOffice, CreateDepositSlipRequest{Day: depositPureDay,
			Mode: depositPureCashMode},
			depositSlipGroup{}, paymentReasonRequired, depositSlipOfficePointer, ""},
		{"office outside scope", actor, CreateDepositSlipRequest{Day: depositPureDay,
			Office: "B", Mode: depositPureCashMode},
			depositSlipGroup{}, "", "", domain.ReasonOfficeScope},
		{"scoped actor", scoped, CreateDepositSlipRequest{Day: depositPureDay,
			Office: "B", Mode: depositPureCashMode},
			depositSlipGroup{Day: depositPureDay, Office: "B", Mode: depositPureCashMode},
			"", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, issues, err := depositSlipGroupFor(pack, tc.actor, tc.request)
			assertDepositGroupResult(t, got, issues, err, tc.want, tc.wantIssue,
				tc.wantPoint, tc.wantForbid)
		})
	}
}

func assertDepositGroupResult(t *testing.T, got depositSlipGroup, issues []api.FieldError,
	err error, want depositSlipGroup, wantIssue, wantPoint string, wantForbid domain.Code,
) {
	t.Helper()
	if wantForbid != "" {
		assertDepositForbidden(t, err, wantForbid, depositSlipOfficePointer)
		return
	}
	if wantIssue != "" {
		if err != nil || len(issues) != 1 || issues[0].Reason != wantIssue ||
			issues[0].Pointer != wantPoint {
			t.Fatalf("group issues = %+v err=%v, want %s at %s", issues, err, wantIssue, wantPoint)
		}
		return
	}
	if err != nil || len(issues) != 0 || got != want {
		t.Fatalf("group = %+v issues=%+v err=%v, want %+v", got, issues, err, want)
	}
}

func assertDepositForbidden(t *testing.T, err error, reason domain.Code, pointer string) {
	t.Helper()
	if api.Status(err) != http.StatusForbidden {
		t.Fatalf("status = %d for %v, want 403", api.Status(err), err)
	}
	fields, ok := api.ConflictFields(err)
	if !ok || len(fields) != 1 || fields[0].Reason != string(reason) ||
		fields[0].Pointer != pointer {
		t.Fatalf("forbidden fields = %+v ok=%t, want %s at %s", fields, ok, reason, pointer)
	}
}

func TestDepositSlipInputRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		raw       string
		want      string
		wantIssue bool
	}{
		{"approve", DepositSlipDecisionApprove, DepositSlipDecisionApprove, false},
		{"reject trimmed", " " + DepositSlipDecisionReject + " ", DepositSlipDecisionReject, false},
		{"blank decision", " ", "", true},
		{"unknown decision", "approve_later", "", true},
	} {
		t.Run("decision "+tc.name, func(t *testing.T) {
			t.Parallel()
			got, issue := depositSlipDecisionFor(tc.raw)
			if (issue != nil) != tc.wantIssue || got != tc.want {
				t.Fatalf("decision(%q) = %q issue=%+v, want %q issue=%t",
					tc.raw, got, issue, tc.want, tc.wantIssue)
			}
			if issue != nil && (issue.Pointer != depositSlipDecisionPointer ||
				issue.Reason != paymentReasonInvalid) {
				t.Fatalf("decision issue = %+v", issue)
			}
		})
	}
	receipt, issue := depositSlipBankReceiptFor("  " + depositPureReceiptNo + "  ")
	if issue != nil || receipt != depositPureReceiptNo {
		t.Fatalf("receipt = %q issue=%+v", receipt, issue)
	}
	if _, issue := depositSlipBankReceiptFor("  "); issue == nil ||
		issue.Pointer != depositSlipBankReceiptPointer || issue.Reason != paymentReasonRequired {
		t.Fatalf("blank receipt issue = %+v", issue)
	}
}

func TestDepositSlipTransitions(t *testing.T) {
	t.Parallel()
	preparer := domain.PrincipalID(depositPurePreparer)
	approver := domain.PrincipalID(depositPureApprover)
	for _, tc := range []struct {
		name     string
		current  string
		decision string
		actor    domain.PrincipalID
		want     string
		action   string
	}{
		{"approve", DepositSlipStatePrepared, DepositSlipDecisionApprove, approver,
			DepositSlipStateApproved, depositSlipApprovedAction},
		{"reject", DepositSlipStatePrepared, DepositSlipDecisionReject, approver,
			DepositSlipStateRejected, depositSlipRejectedAction},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := depositSlipDecisionTransition(tc.current, tc.decision, tc.actor, preparer)
			if err != nil || out.State != tc.want || out.Action != tc.action ||
				len(out.ChangedFields) != 3 {
				t.Fatalf("outcome = %+v err=%v, want %s %s", out, err, tc.want, tc.action)
			}
		})
	}
	if _, err := depositSlipDecisionTransition(DepositSlipStatePrepared,
		DepositSlipDecisionApprove, preparer, preparer); err == nil {
		t.Fatal("preparer decision succeeded")
	} else {
		assertDepositForbidden(t, err, domain.ReasonPreparerIsApprover,
			depositSlipPreparedByPointer)
	}
	if _, err := depositSlipDecisionTransition(DepositSlipStateApproved,
		DepositSlipDecisionApprove, approver, preparer); err == nil {
		t.Fatal("decided slip decision succeeded")
	} else {
		assertTillConflict(t, err, domain.ReasonInvalidState, depositSlipStatePointer)
	}
	next, err := depositSlipReceiptTransition(DepositSlipStateApproved)
	if err != nil || next != DepositSlipStateReceipted {
		t.Fatalf("receipt transition = %q err=%v", next, err)
	}
	for _, state := range []string{DepositSlipStatePrepared, DepositSlipStateRejected,
		DepositSlipStateReceipted} {
		if _, err := depositSlipReceiptTransition(state); err == nil {
			t.Fatalf("receipt transition from %s succeeded", state)
		} else {
			assertTillConflict(t, err, domain.ReasonInvalidState, depositSlipStatePointer)
		}
	}
}

func TestCashOfficeDayInputRules(t *testing.T) {
	t.Parallel()
	actor := depositPureActor()
	got, issues, err := cashOfficeDayInputFor(actor, " "+depositPureOffice+" ",
		" "+depositPureDay+" ")
	if err != nil || len(issues) != 0 || got.Office != depositPureOffice ||
		got.Day != depositPureDay {
		t.Fatalf("day input = %+v issues=%+v err=%v", got, issues, err)
	}
	_, issues, err = cashOfficeDayInputFor(actor, "", depositPureDay)
	if err != nil || len(issues) != 1 || issues[0].Pointer != depositSlipOfficePointer ||
		issues[0].Reason != paymentReasonRequired {
		t.Fatalf("missing office issues = %+v err=%v", issues, err)
	}
	_, issues, err = cashOfficeDayInputFor(actor, depositPureOffice, "bad")
	if err != nil || len(issues) != 1 || issues[0].Pointer != depositSlipDayPointer ||
		issues[0].Reason != paymentReasonInvalid {
		t.Fatalf("bad day issues = %+v err=%v", issues, err)
	}
	_, _, err = cashOfficeDayInputFor(actor, "B", depositPureDay)
	assertDepositForbidden(t, err, domain.ReasonOfficeScope, depositSlipOfficePointer)
}

func TestDepositSlipViewAndNumber(t *testing.T) {
	t.Parallel()
	if got := depositSlipNumber(7); got != "DS-000007" {
		t.Fatalf("number(7) = %q", got)
	}
	if got := depositSlipNumber(1234567); got != "DS-1234567" {
		t.Fatalf("number(1234567) = %q", got)
	}
	row := storedDepositSlip{
		Reference: "depositslip-1", Number: "DS-000007", Day: depositPureDay,
		Office: depositPureOffice, Mode: depositPureCashMode, AmountMinor: 12550,
		Currency: "example", FractionalDigits: 2, PaymentReferences: []string{"payment-1"},
		State: DepositSlipStatePrepared, PreparedBy: depositPurePreparer, Revision: 1,
		CreatedAt: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
	}
	view := depositSlipView(row)
	if view.Amount != "125.50" || view.PaymentCount != 1 ||
		view.PaymentReferences[0] != "payment-1" || view.Number != "DS-000007" {
		t.Fatalf("view = %+v", view)
	}
	view.PaymentReferences[0] = "mutated"
	if row.PaymentReferences[0] != "payment-1" {
		t.Fatal("view shares payment references with stored row")
	}
	bad := row
	bad.Currency = ""
	if got := depositSlipView(bad); got.Amount != "" {
		t.Fatalf("invalid currency amount = %q, want empty", got.Amount)
	}
	day := cashOfficeDayView(storedCashOfficeDay{Office: depositPureOffice,
		Day: depositPureDay, State: CashOfficeDayStateClosed, Revision: 1})
	if day.Office != depositPureOffice || day.Day != depositPureDay ||
		day.State != CashOfficeDayStateClosed {
		t.Fatalf("day view = %+v", day)
	}
}

func TestDepositSlipHandlerRefusesDisabledAndInvalidRequests(t *testing.T) {
	t.Parallel()
	disabledPack, err := testpack.Default(clock.NewFixedClock(
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	disabled := NewDepositSlipHandler(NewDepositSlipService(DepositSlipDeps{
		Pack: disabledPack, Clock: clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)),
	}))
	for _, path := range []string{DepositSlipsPath, depositSlipPath(DepositSlipDecisionPath, "slip-1"),
		depositSlipPath(DepositSlipBankReceiptPath, "slip-1"),
		depositSlipDayPath(depositPureOffice, depositPureDay)} {
		rec := tillRequest(t, disabled, depositPureActor(), http.MethodPost,
			path, "{}")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("disabled %s = %d %s, want 404", path, rec.Code, rec.Body)
		}
	}
	pack := depositPurePack(t)
	svc := NewDepositSlipService(DepositSlipDeps{Pack: pack,
		Clock: clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))})
	handler := NewDepositSlipHandler(svc)
	rec := tillRequest(t, handler, depositPureActor(), http.MethodGet,
		DepositSlipsPath, "")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET deposit slips = %d %s, want 405", rec.Code, rec.Body)
	}
	rec = tillRequest(t, handler, depositPureActor(), http.MethodPost,
		DepositSlipsPath, "{")
	assertTillProblem(t, rec, http.StatusBadRequest, "", "")
	rec = tillRequest(t, handler, auth.Principal{}, http.MethodPost, DepositSlipsPath, "{}")
	assertTillProblem(t, rec, http.StatusUnauthorized, "", "")
	rec = tillRequest(t, handler, depositPureActor(), http.MethodPost,
		DepositSlipsPath, `{"day":"`+depositPureDay+`","mode":"`+depositPureCashMode+`"}`)
	assertTillProblem(t, rec, http.StatusServiceUnavailable, "", "")
	rec = tillRequest(t, handler, depositPureActor(), http.MethodPost,
		depositSlipDayPath(depositPureOffice, depositPureDay), "{")
	assertTillProblem(t, rec, http.StatusBadRequest, "", "")
	authSvc := NewDepositSlipService(DepositSlipDeps{Store: new(Store), Pack: pack,
		Clock: clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))})
	if _, err := authSvc.CreateSlip(t.Context(), auth.Principal{}, "req",
		CreateDepositSlipRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous create = %v, want forbidden", err)
	}
	if _, err := authSvc.CloseOfficeDay(t.Context(), auth.Principal{}, "req",
		depositPureOffice, depositPureDay); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous close = %v, want forbidden", err)
	}
	if _, err := authSvc.Decide(t.Context(), auth.Principal{}, "req", "slip-1",
		DepositSlipDecisionRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous decide = %v, want forbidden", err)
	}
	if _, err := authSvc.RecordBankReceipt(t.Context(), auth.Principal{}, "req", "slip-1",
		DepositSlipBankReceiptRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous receipt = %v, want forbidden", err)
	}
	noRole := depositPureActor()
	noRole.Roles = []auth.Role{auth.RoleApplicant}
	rec = tillRequest(t, NewDepositSlipHandler(authSvc), noRole, http.MethodPost,
		DepositSlipsPath,
		`{"day":"`+depositPureDay+`","mode":"`+depositPureCashMode+`"}`)
	assertTillProblem(t, rec, http.StatusForbidden, string(domain.ReasonRoleMissing),
		depositSlipRolesPointer)
}

func depositSlipPath(template, slip string) string {
	return strings.Replace(template, "{"+depositSlipPathSlipParam+"}", slip, 1)
}

func depositSlipDayPath(office, day string) string {
	path := strings.Replace(CashOfficeDayClosePath,
		"{"+fieldOffice+"}", office, 1)
	return strings.Replace(path, "{"+depositSlipDayField+"}", day, 1)
}

func depositSlipDecode(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) DepositSlip {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("deposit slip answer = %d %s, want %d", rec.Code, rec.Body, wantStatus)
	}
	var slip DepositSlip
	if err := json.Unmarshal(rec.Body.Bytes(), &slip); err != nil {
		t.Fatal(err)
	}
	return slip
}
