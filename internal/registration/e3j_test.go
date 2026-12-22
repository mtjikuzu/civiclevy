package registration

import (
	"net/http"
	"testing"
	"time"
)

const septemberStart = "2027-09-01"

func requestSeptemberSuspension(t *testing.T, token string) (*e3bFixture, *mutableClock, string) {
	t.Helper()
	fx := newE3bFixture(t, "000000391", "Ada", "August")
	clk := useMutableClock(t, fx.s)
	clk.Set(time.Date(2027, time.August, 20, 12, 0, 0, 0, time.UTC))
	tin, ref := fx.app.Taxpayer.TIN, fx.vat.Reference
	rec := fx.s.request(t, token, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "seasonal closure", map[string]any{"event_date": septemberStart}), "")
	assertStatus(t, rec, http.StatusOK)
	req := decodeTypeStatusRequest(t, rec)
	first, _, alias := e3fDecisionPaths(tin, ref, req.Reference)
	if token == tokenOwner {
		first = alias
	}
	reg := e3fApproveStatus(t, fx.s, first)
	return fx, clk, requireSuspensionCaseReference(t, reg)
}

func approveSeptemberSuspension(t *testing.T, token string) (*e3bFixture, *mutableClock, string) {
	t.Helper()
	fx, clk, ref := requestSeptemberSuspension(t, token)
	recordAllSuspensionGatesPassed(t, fx.s, ref)
	path := "/api/v1/suspension-cases/" + ref + "/approve"
	body := e3fReasonBody(t, "all gates passed")
	assertStatus(t, fx.s.request(t, tokenCheckerFields, http.MethodPost, path, body, ""), http.StatusOK)
	c, err := fx.s.svc.GetSuspensionCase(t.Context(), ref)
	if err != nil || c.StartDate != septemberStart || c.State != SuspensionCaseStateCleared || c.FinalChecker == "" || c.ExecutedAt != nil {
		t.Fatalf("scheduled case = %+v, err = %v", c, err)
	}
	assertStatus(t, fx.s.request(t, tokenCheckerFields, http.MethodPost, path, body, ""), http.StatusConflict)
	rec := fx.s.request(t, tokenCheckerFields, http.MethodGet, "/api/v1/suspension-cases/"+ref, "", "")
	assertStatus(t, rec, http.StatusOK)
	if view := decodeSuspensionCaseCheck(t, rec); view.SuspensionPermitted || view.StartDate != septemberStart {
		t.Fatalf("approved view = %+v", view)
	}
	assertSeptemberOutcome(t, fx, ref, SuspensionCaseStateCleared, TypeRegistrationStateActive, 0)
	clk.Set(time.Date(2027, time.August, 31, 12, 0, 0, 0, time.UTC))
	e3gRunDaily(t, fx, "august-31")
	assertSeptemberOutcome(t, fx, ref, SuspensionCaseStateCleared, TypeRegistrationStateActive, 0)
	return fx, clk, ref
}

func assertSeptemberOutcome(t *testing.T, fx *e3bFixture, ref, state, registration string, pauses int) {
	t.Helper()
	if got := e3fCaseState(t, fx.s, ref); got != state {
		t.Fatalf("case = %s, want %s", got, state)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != registration {
		t.Fatalf("registration = %s, want %s", got, registration)
	}
	if got := len(fx.filing.PauseInstructions()); got != pauses {
		t.Fatalf("pauses = %d, want %d", got, pauses)
	}
}

func TestE3jOwnerApprovalOnAugust20SuspendsOnceOnSeptember1(t *testing.T) {
	t.Parallel()
	fx, clk, ref := approveSeptemberSuspension(t, tokenOwner)
	before, err := fx.s.svc.GetSuspensionCase(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	clk.Set(clk.Now().AddDate(0, 0, 1))
	e3gRunDaily(t, fx, "september-1")
	e3gRunDaily(t, fx, "september-1-repeat")
	assertSeptemberOutcome(t, fx, ref, SuspensionCaseStateExecuted, TypeRegistrationStateSuspended, 1)
	after, err := fx.s.svc.GetSuspensionCase(t.Context(), ref)
	if err != nil || after.FinalChecker != before.FinalChecker || after.ExecutedAt == nil || !after.ExecutedAt.Equal(clk.Now()) {
		t.Fatalf("execution = %+v, err = %v", after, err)
	}
}

func TestE3jNewOpenCaseOnAugust31BlocksMakerSuspensionOnSeptember1(t *testing.T) {
	t.Parallel()
	fx, clk, ref := approveSeptemberSuspension(t, tokenMakerA)
	fx.open.SeedOpenCase(OpenCase{Reference: "august-audit", TaxType: "vat", Kind: "audit", State: "open"})
	clk.Set(clk.Now().AddDate(0, 0, 1))
	e3gRunDaily(t, fx, "september-1")
	assertSeptemberOutcome(t, fx, ref, SuspensionCaseStateBlocked, TypeRegistrationStateActive, 0)
}

func TestE3jGatesAloneCannotScheduleAndLateApprovalIsRefused(t *testing.T) {
	t.Parallel()
	fx, clk, ref := requestSeptemberSuspension(t, tokenMakerA)
	clk.Set(time.Date(2027, time.September, 1, 12, 0, 0, 0, time.UTC))
	e3gRunDaily(t, fx, "unapproved")
	assertSeptemberOutcome(t, fx, ref, SuspensionCaseStateCleared, TypeRegistrationStateActive, 0)
	clk.Set(clk.Now().AddDate(0, 0, 1))
	e3gRunDaily(t, fx, "refresh")
	rec := fx.s.request(t, tokenCheckerFields, http.MethodPost, "/api/v1/suspension-cases/"+ref+"/approve", e3fReasonBody(t, "late approval"), "")
	assertStatus(t, rec, http.StatusConflict)
	assertSeptemberOutcome(t, fx, ref, SuspensionCaseStateCleared, TypeRegistrationStateActive, 0)
}

func TestE3jRejectPastStartAtProposalAndSupervisorApproval(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000392", "Eva", "Winter")
	clk := useMutableClock(t, fx.s)
	tin, ref := fx.app.Taxpayer.TIN, fx.vat.Reference
	yesterday := clk.Now().AddDate(0, 0, -1).Format(isoDateLayout)
	rec := fx.s.request(t, tokenOwner, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "seasonal closure", map[string]any{"event_date": yesterday}), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, eventDatePointer); !ok || issue.Reason != "past_date" {
		t.Fatalf("wrong rejection: %s", rec.Body.String())
	}
	req := e3fProposeSuspension(t, fx.s, tokenOwner, tin, ref)
	clk.Set(clk.Now().AddDate(0, 0, 1))
	first, _, _ := e3fDecisionPaths(tin, ref, req.Reference)
	rec = fx.s.request(t, tokenCheckerA, http.MethodPost, first, actionBody(t, 1, "late supervisor"), "")
	assertStatus(t, rec, http.StatusConflict)
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_case`); got != 0 {
		t.Fatalf("created %d late cases", got)
	}
}
