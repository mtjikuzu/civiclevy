package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	tillTestOffice       = "A"
	tillTestFloat        = "250.00"
	tillTestEmpty        = "{}"
	tillTestJSONType     = "application/json"
	tillTestRequestID    = "req-till"
	tillTestSupervisorID = "principal-till-supervisor"
	tillCashierID        = "principal-till-cashier"
	tillCashierTwoID     = "principal-till-cashier-2"
	tillCashierThreeID   = "principal-till-cashier-3"
	tillTestNoRoleID     = "principal-till-no-role"
	tillTestBothID       = "principal-till-both"
	tillTestMissing      = "missing"
	tillTestPrepareJSON  = `{"float":"` + tillTestFloat + `"}`
)

func tillSupervisor() auth.Principal {
	return auth.Principal{
		ID: tillTestSupervisorID, Roles: []auth.Role{auth.Role(RoleTillSupervisor)},
		Office: tillTestOffice, Offices: []auth.Office{tillTestOffice},
	}
}

func tillCashier(id string) auth.Principal {
	return auth.Principal{
		ID: domain.PrincipalID(id), Roles: []auth.Role{auth.Role(RoleCashier)},
		Office: tillTestOffice, Offices: []auth.Office{tillTestOffice},
	}
}

func tillBothRoles(id string) auth.Principal {
	return auth.Principal{
		ID: domain.PrincipalID(id), Roles: []auth.Role{auth.Role(RoleTillSupervisor), auth.Role(RoleCashier)},
		Office: tillTestOffice, Offices: []auth.Office{tillTestOffice},
	}
}

func tillNoRole(id string) auth.Principal {
	return auth.Principal{
		ID: domain.PrincipalID(id), Roles: []auth.Role{auth.RoleApplicant},
		Office: tillTestOffice, Offices: []auth.Office{tillTestOffice},
	}
}

func tillTestService(t *testing.T) (*Store, *TillService, http.Handler) {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	svc := NewTillService(TillDeps{Store: st, Pack: pack, Clock: c})
	return st, svc, NewTillHandler(svc)
}

func tillRequest(t *testing.T, h http.Handler, actor auth.Principal, method, path, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := api.WithRequestID(t.Context(), tillTestRequestID)
	if actor.ID != "" {
		ctx = auth.WithPrincipal(ctx, actor)
	}
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", tillTestJSONType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func tillPath(template, name, value string) string {
	return strings.Replace(template, "{"+name+"}", value, 1)
}

func tillDecodeTill(t *testing.T, rec *httptest.ResponseRecorder) Till {
	t.Helper()
	if rec.Code != http.StatusCreated {
		t.Fatalf("till answer = %d %s, want %d", rec.Code, rec.Body, http.StatusCreated)
	}
	var till Till
	if err := json.Unmarshal(rec.Body.Bytes(), &till); err != nil {
		t.Fatal(err)
	}
	return till
}

func tillDecodeSession(t *testing.T, rec *httptest.ResponseRecorder, want int) TillSession {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("session answer = %d %s, want %d", rec.Code, rec.Body, want)
	}
	var session TillSession
	if err := json.Unmarshal(rec.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	return session
}

func tillCreate(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := tillRequest(t, h, tillSupervisor(), http.MethodPost, TillsPath, tillTestEmpty)
	till := tillDecodeTill(t, rec)
	if till.Reference == "" || till.Office != tillTestOffice || till.CreatedAt.IsZero() {
		t.Fatalf("created till = %+v", till)
	}
	return till.Reference
}

func tillPrepare(t *testing.T, h http.Handler, till string) TillSession {
	t.Helper()
	rec := tillRequest(t, h, tillSupervisor(), http.MethodPost,
		tillPath(TillSessionsPath, tillPathTillParam, till), tillTestPrepareJSON)
	return tillDecodeSession(t, rec, http.StatusCreated)
}

func tillAct(t *testing.T, h http.Handler, actor auth.Principal, template, session, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	rec := tillRequest(t, h, actor, http.MethodPost,
		tillPath(template, tillPathSessionParam, session), body)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s answer = %d %s, want %d", template, rec.Code, rec.Body, http.StatusOK)
	}
	return rec
}

func assertTillProblem(t *testing.T, rec *httptest.ResponseRecorder, status int,
	reason, pointer string,
) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, status)
	}
	if rec.Header().Get("Content-Type") != api.ProblemMediaType {
		t.Fatalf("content type = %q, want problem", rec.Header().Get("Content-Type"))
	}
	if reason == "" {
		return
	}
	var problem struct {
		Errors []api.FieldError `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != reason ||
		problem.Errors[0].Pointer != pointer {
		t.Fatalf("problem = %s, want %s at %s", rec.Body, reason, pointer)
	}
}

func assertTillAnswerHidesFloat(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	body := rec.Body.String()
	if strings.Contains(body, `"float"`) || strings.Contains(body, tillTestFloat) {
		t.Fatalf("cashier answer leaked the float: %s", body)
	}
}

func tillHistoryCount(t *testing.T, st *Store, kind, action string) int {
	t.Helper()
	var rows int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = $1 AND action = $2`, kind, action).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func tillSessionRow(t *testing.T, st *Store, reference string) TillSession {
	t.Helper()
	var session TillSession
	err := st.QueryRow(t.Context(), `SELECT state, cashier, suspension_cause, revision
		FROM payments.till_session WHERE reference = $1`, reference).
		Scan(&session.State, &session.Cashier, &session.SuspensionCause, &session.Revision)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestTillSessionFloatHiddenAndLifecycle(t *testing.T) {
	t.Parallel()
	st, _, h := tillTestService(t)
	till := tillCreate(t, h)
	prepared := tillPrepare(t, h, till)
	assertTillPreparedSession(t, prepared)
	cashier := tillCashier(tillCashierID)
	assertTillSessionOpened(t, h, cashier, prepared.Reference)
	assertTillSessionReads(t, h, cashier, prepared.Reference)
	assertTillLogoutSuspension(t, h, cashier, prepared.Reference)
	assertTillSessionResumed(t, h, cashier, prepared.Reference)
	assertTillForcedSuspension(t, h, prepared.Reference)
	assertTillStoredLifecycle(t, st, prepared.Reference)
	assertTillLifecycleHistory(t, st)
}

func assertTillPreparedSession(t *testing.T, prepared TillSession) {
	t.Helper()
	if prepared.State != string(TillSessionStatePrepared) || prepared.Float != tillTestFloat ||
		prepared.Cashier != "" || prepared.Supervisor != tillTestSupervisorID ||
		prepared.Revision != 1 || prepared.OpenedAt != nil || prepared.SuspendedAt != nil {
		t.Fatalf("prepared session = %+v", prepared)
	}
}

func assertTillSessionOpened(t *testing.T, h http.Handler, cashier auth.Principal, reference string) {
	t.Helper()
	rec := tillAct(t, h, cashier, TillSessionOpeningPath, reference, tillTestEmpty)
	opened := tillDecodeSession(t, rec, http.StatusOK)
	if opened.State != string(TillSessionStateOpen) || opened.Cashier != tillCashierID ||
		opened.OpenedAt == nil || opened.Float != "" || opened.Revision != 2 {
		t.Fatalf("opened session = %+v", opened)
	}
	assertTillAnswerHidesFloat(t, rec)
}

func assertTillSessionReads(t *testing.T, h http.Handler, cashier auth.Principal, reference string) {
	t.Helper()
	readRec := tillRequest(t, h, cashier, http.MethodGet,
		tillPath(TillSessionPath, tillPathSessionParam, reference), "")
	read := tillDecodeSession(t, readRec, http.StatusOK)
	if read.State != string(TillSessionStateOpen) || read.Cashier != tillCashierID ||
		read.Float != "" || read.Revision != 2 {
		t.Fatalf("cashier read = %+v", read)
	}
	assertTillAnswerHidesFloat(t, readRec)
	supervisorRead := tillDecodeSession(t, tillRequest(t, h, tillSupervisor(), http.MethodGet,
		tillPath(TillSessionPath, tillPathSessionParam, reference), ""), http.StatusOK)
	if supervisorRead.Float != tillTestFloat || supervisorRead.State != string(TillSessionStateOpen) {
		t.Fatalf("supervisor read = %+v", supervisorRead)
	}
}

func assertTillLogoutSuspension(t *testing.T, h http.Handler, cashier auth.Principal,
	reference string,
) {
	t.Helper()
	rec := tillAct(t, h, cashier, TillSessionSuspensionPath, reference, `{"cause":"logout"}`)
	suspended := tillDecodeSession(t, rec, http.StatusOK)
	if suspended.State != string(TillSessionStateSuspended) ||
		suspended.SuspensionCause != tillCauseLogout || suspended.SuspendedAt == nil ||
		suspended.Float != "" || suspended.Revision != 3 {
		t.Fatalf("suspended session = %+v", suspended)
	}
	assertTillAnswerHidesFloat(t, rec)
}

func assertTillSessionResumed(t *testing.T, h http.Handler, cashier auth.Principal,
	reference string,
) {
	t.Helper()
	resumed := tillDecodeSession(t, tillAct(t, h, cashier, TillSessionResumptionPath,
		reference, tillTestEmpty), http.StatusOK)
	if resumed.State != string(TillSessionStateOpen) || resumed.SuspendedAt != nil ||
		resumed.SuspensionCause != "" || resumed.Float != "" || resumed.Revision != 4 {
		t.Fatalf("resumed session = %+v", resumed)
	}
}

func assertTillForcedSuspension(t *testing.T, h http.Handler, reference string) {
	t.Helper()
	forced := tillDecodeSession(t, tillAct(t, h, tillSupervisor(), TillSessionSuspensionPath,
		reference, tillTestEmpty), http.StatusOK)
	if forced.State != string(TillSessionStateSuspended) ||
		forced.SuspensionCause != tillCauseForced || forced.Float != tillTestFloat ||
		forced.Revision != 5 {
		t.Fatalf("forced suspension = %+v", forced)
	}
}

func assertTillStoredLifecycle(t *testing.T, st *Store, reference string) {
	t.Helper()
	stored := tillSessionRow(t, st, reference)
	if stored.State != string(TillSessionStateSuspended) || stored.Cashier != tillCashierID ||
		stored.SuspensionCause != tillCauseForced || stored.Revision != 5 {
		t.Fatalf("stored session = %+v", stored)
	}
}

func assertTillLifecycleHistory(t *testing.T, st *Store) {
	t.Helper()
	if got := tillHistoryCount(t, st, tillTargetKind, tillCreatedAction); got != 1 {
		t.Fatalf("till history = %d, want 1", got)
	}
	for action, want := range map[string]int{
		tillSessionPreparedAction:  1,
		tillSessionOpenedAction:    1,
		tillSessionResumedAction:   1,
		tillSessionSuspendedAction: 2,
	} {
		if got := tillHistoryCount(t, st, tillSessionTargetKind, action); got != want {
			t.Fatalf("%s history = %d, want %d", action, got, want)
		}
	}
}

func TestTillCashierCannotOpenSecondTill(t *testing.T) {
	t.Parallel()
	st, _, h := tillTestService(t)
	cashier := tillCashier(tillCashierID)
	firstTill := tillCreate(t, h)
	secondTill := tillCreate(t, h)
	first := tillPrepare(t, h, firstTill)
	second := tillPrepare(t, h, secondTill)
	if opened := tillDecodeSession(t, tillAct(t, h, cashier, TillSessionOpeningPath,
		first.Reference, tillTestEmpty), http.StatusOK); opened.State != string(TillSessionStateOpen) {
		t.Fatalf("first open = %+v", opened)
	}
	rec := tillRequest(t, h, cashier, http.MethodPost,
		tillPath(TillSessionOpeningPath, tillPathSessionParam, second.Reference), tillTestEmpty)
	assertTillProblem(t, rec, http.StatusConflict, string(domain.ReasonCashierHasOpenTill), tillCashierPointer)
	if got := tillSessionRow(t, st, second.Reference); got.State != string(TillSessionStatePrepared) {
		t.Fatalf("second session state = %q, want prepared", got.State)
	}
}

func TestTillOneOpenSessionPerTillAndSupervisorExclusion(t *testing.T) {
	t.Parallel()
	_, _, h := tillTestService(t)
	cashier := tillCashier(tillCashierID)
	till := tillCreate(t, h)
	first := tillPrepare(t, h, till)
	second := tillPrepare(t, h, till)
	tillAct(t, h, cashier, TillSessionOpeningPath, first.Reference, tillTestEmpty)
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierTwoID), http.MethodPost,
		tillPath(TillSessionOpeningPath, tillPathSessionParam, second.Reference), tillTestEmpty),
		http.StatusConflict, string(domain.ReasonTillAlreadyOpen), tillPointer)
	assertTillProblem(t, tillRequest(t, h, cashier, http.MethodPost,
		tillPath(TillSessionOpeningPath, tillPathSessionParam, first.Reference), tillTestEmpty),
		http.StatusConflict, string(domain.ReasonInvalidState), tillStatePointer)
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodPost,
		tillPath(TillSessionsPath, tillPathTillParam, till), tillTestPrepareJSON),
		http.StatusConflict, string(domain.ReasonTillAlreadyOpen), tillPointer)
	both := tillBothRoles(tillTestBothID)
	otherTill := tillCreate(t, h)
	ownSession := tillDecodeSession(t, tillRequest(t, h, both, http.MethodPost,
		tillPath(TillSessionsPath, tillPathTillParam, otherTill), tillTestPrepareJSON),
		http.StatusCreated)
	assertTillProblem(t, tillRequest(t, h, both, http.MethodPost,
		tillPath(TillSessionOpeningPath, tillPathSessionParam, ownSession.Reference), tillTestEmpty),
		http.StatusForbidden, string(domain.ReasonSupervisorIsCashier), tillSupervisorPointer)
}

func TestTillResumeRefusalsAndCauseValidation(t *testing.T) {
	t.Parallel()
	_, _, h := tillTestService(t)
	cashier := tillCashier(tillCashierID)
	tillOne := tillCreate(t, h)
	first := tillPrepare(t, h, tillOne)
	tillAct(t, h, cashier, TillSessionOpeningPath, first.Reference, tillTestEmpty)
	tillAct(t, h, cashier, TillSessionSuspensionPath, first.Reference, tillTestEmpty)
	tillTwo := tillCreate(t, h)
	second := tillPrepare(t, h, tillTwo)
	tillAct(t, h, cashier, TillSessionOpeningPath, second.Reference, tillTestEmpty)
	assertTillProblem(t, tillRequest(t, h, cashier, http.MethodPost,
		tillPath(TillSessionResumptionPath, tillPathSessionParam, first.Reference), tillTestEmpty),
		http.StatusConflict, string(domain.ReasonCashierHasOpenTill), tillCashierPointer)
	assertTillProblem(t, tillRequest(t, h, cashier, http.MethodPost,
		tillPath(TillSessionSuspensionPath, tillPathSessionParam, second.Reference), `{"cause":"other"}`),
		http.StatusUnprocessableEntity, tillInvalidCauseReason, tillCausePointer)
	assertTillProblem(t, tillRequest(t, h, cashier, http.MethodPost,
		tillPath(TillSessionSuspensionPath, tillPathSessionParam, second.Reference), `{"cause":"forced"}`),
		http.StatusUnprocessableEntity, tillInvalidCauseReason, tillCausePointer)
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierTwoID), http.MethodPost,
		tillPath(TillSessionSuspensionPath, tillPathSessionParam, second.Reference), tillTestEmpty),
		http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, cashier, http.MethodPost,
		tillPath(TillSessionSuspensionPath, tillPathSessionParam, tillTestMissing), tillTestEmpty),
		http.StatusNotFound, "", "")
	tillAct(t, h, cashier, TillSessionSuspensionPath, second.Reference, tillTestEmpty)
	tillThree := tillCreate(t, h)
	third := tillPrepare(t, h, tillThree)
	cashierTwo := tillCashier(tillCashierTwoID)
	tillAct(t, h, cashierTwo, TillSessionOpeningPath, third.Reference, tillTestEmpty)
	tillAct(t, h, cashierTwo, TillSessionSuspensionPath, third.Reference, tillTestEmpty)
	fourth := tillPrepare(t, h, tillThree)
	cashierThree := tillCashier(tillCashierThreeID)
	tillAct(t, h, cashierThree, TillSessionOpeningPath, fourth.Reference, tillTestEmpty)
	assertTillProblem(t, tillRequest(t, h, cashierTwo, http.MethodPost,
		tillPath(TillSessionResumptionPath, tillPathSessionParam, third.Reference), tillTestEmpty),
		http.StatusConflict, string(domain.ReasonTillAlreadyOpen), tillPointer)
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodPost,
		tillPath(TillSessionResumptionPath, tillPathSessionParam, third.Reference), tillTestEmpty),
		http.StatusForbidden, string(domain.ReasonSupervisorIsCashier), tillSupervisorPointer)
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierThreeID), http.MethodPost,
		tillPath(TillSessionResumptionPath, tillPathSessionParam, third.Reference), tillTestEmpty),
		http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, tillNoRole(tillTestNoRoleID), http.MethodPost,
		tillPath(TillSessionSuspensionPath, tillPathSessionParam, fourth.Reference), tillTestEmpty),
		http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, cashierThree, http.MethodPost,
		tillPath(TillSessionResumptionPath, tillPathSessionParam, fourth.Reference), tillTestEmpty),
		http.StatusConflict, string(domain.ReasonInvalidState), tillStatePointer)
}

func TestTillAuthorizationAndRequestErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, svc, h := tillTestService(t)
	assertTillProblem(t, tillRequest(t, h, auth.Principal{}, http.MethodPost, TillsPath, tillTestEmpty),
		http.StatusUnauthorized, "", "")
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost, TillsPath, tillTestEmpty),
		http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodPost, TillsPath, "{"),
		http.StatusBadRequest, "", "")
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodPost, TillsPath, `{"extra":1}`),
		http.StatusBadRequest, "", "")
	rec := tillRequest(t, h, tillSupervisor(), http.MethodGet, TillsPath, "")
	assertTillProblem(t, rec, http.StatusMethodNotAllowed, "", "")
	if rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("allow = %q, want POST", rec.Header().Get("Allow"))
	}
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodPost,
		"/api/v1/tills/unknown", tillTestEmpty), http.StatusNotFound, "", "")
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodPost,
		tillPath(TillSessionsPath, tillPathTillParam, tillTestMissing), `{"float":"1.00"}`),
		http.StatusNotFound, "", "")
	till := tillCreate(t, h)
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		tillPath(TillSessionsPath, tillPathTillParam, till), `{"float":"1.00"}`),
		http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodPost,
		tillPath(TillSessionsPath, tillPathTillParam, till), `{"float":"bad"}`),
		http.StatusUnprocessableEntity, tillInvalidAmountReason, tillFloatPointer)
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodPost,
		tillPath(TillSessionsPath, tillPathTillParam, till), `{"float":"-1.00"}`),
		http.StatusUnprocessableEntity, tillInvalidAmountReason, tillFloatPointer)
	prepared := tillPrepare(t, h, till)
	assertTillRequestDecodeErrors(t, h, till, prepared.Reference)
	assertTillMethodAndPrincipalErrors(t, h, till, prepared.Reference)
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierID), http.MethodPost,
		tillPath(TillSessionOpeningPath, tillPathSessionParam, tillTestMissing), tillTestEmpty),
		http.StatusNotFound, "", "")
	assertTillProblem(t, tillRequest(t, h, tillNoRole(tillTestNoRoleID), http.MethodPost,
		tillPath(TillSessionOpeningPath, tillPathSessionParam, prepared.Reference), tillTestEmpty),
		http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, tillNoRole(tillTestNoRoleID), http.MethodGet,
		tillPath(TillSessionPath, tillPathSessionParam, prepared.Reference), ""),
		http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierTwoID), http.MethodGet,
		tillPath(TillSessionPath, tillPathSessionParam, prepared.Reference), ""),
		http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodGet,
		tillPath(TillSessionPath, tillPathSessionParam, tillTestMissing), ""), http.StatusNotFound, "", "")
	cashier := tillCashier(tillCashierID)
	tillAct(t, h, cashier, TillSessionOpeningPath, prepared.Reference, tillTestEmpty)
	assertTillProblem(t, tillRequest(t, h, tillCashier(tillCashierTwoID), http.MethodGet,
		tillPath(TillSessionPath, tillPathSessionParam, prepared.Reference), ""),
		http.StatusForbidden, string(domain.ReasonRoleMissing), tillRolesPointer)
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodGet,
		tillPath(TillSessionOpeningPath, tillPathSessionParam, prepared.Reference), ""),
		http.StatusMethodNotAllowed, "", "")
	assertTillProblem(t, tillRequest(t, h, tillSupervisor(), http.MethodPost,
		tillPath(TillSessionPath, tillPathSessionParam, prepared.Reference), tillTestEmpty),
		http.StatusMethodNotAllowed, "", "")
	nilHandler := NewTillHandler(nil)
	assertTillProblem(t, tillRequest(t, nilHandler, tillSupervisor(), http.MethodPost, TillsPath, tillTestEmpty),
		http.StatusServiceUnavailable, "", "")
	assertTillProblem(t, tillRequest(t, nilHandler, tillSupervisor(), http.MethodGet,
		tillPath(TillSessionPath, tillPathSessionParam, prepared.Reference), ""),
		http.StatusServiceUnavailable, "", "")
	assertTillServiceErrors(t, svc, prepared.Reference)
	assertTillRevisionConflict(ctx, t, st, prepared.Reference)
	if _, err := svc.CreateTill(cancelledContext(ctx), tillSupervisor(), tillTestRequestID); err == nil {
		t.Fatal("cancelled till creation succeeded")
	}
}

func assertTillRequestDecodeErrors(t *testing.T, h http.Handler, till, session string) {
	t.Helper()
	tests := []struct {
		name  string
		actor auth.Principal
		path  string
	}{
		{"prepare", tillSupervisor(), tillPath(TillSessionsPath, tillPathTillParam, till)},
		{"open", tillCashier(tillCashierID), tillPath(TillSessionOpeningPath, tillPathSessionParam, session)},
		{"suspend", tillCashier(tillCashierID), tillPath(TillSessionSuspensionPath, tillPathSessionParam, session)},
		{"resume", tillCashier(tillCashierID), tillPath(TillSessionResumptionPath, tillPathSessionParam, session)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertTillProblem(t, tillRequest(t, h, tc.actor, http.MethodPost, tc.path, "{"),
				http.StatusBadRequest, "", "")
		})
	}
}

func assertTillMethodAndPrincipalErrors(t *testing.T, h http.Handler, till, session string) {
	t.Helper()
	postPaths := []string{
		tillPath(TillSessionsPath, tillPathTillParam, till),
		tillPath(TillSessionOpeningPath, tillPathSessionParam, session),
		tillPath(TillSessionSuspensionPath, tillPathSessionParam, session),
		tillPath(TillSessionResumptionPath, tillPathSessionParam, session),
	}
	for _, path := range postPaths {
		t.Run("unauthenticated "+path, func(t *testing.T) {
			t.Parallel()
			assertTillProblem(t, tillRequest(t, h, auth.Principal{}, http.MethodPost, path, tillTestEmpty),
				http.StatusUnauthorized, "", "")
		})
		rec := tillRequest(t, h, tillSupervisor(), http.MethodGet, path, "")
		assertTillProblem(t, rec, http.StatusMethodNotAllowed, "", "")
		if rec.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("allow for %s = %q, want POST", path, rec.Header().Get("Allow"))
		}
	}
	getPath := tillPath(TillSessionPath, tillPathSessionParam, session)
	assertTillProblem(t, tillRequest(t, h, auth.Principal{}, http.MethodGet, getPath, ""),
		http.StatusUnauthorized, "", "")
}

func assertTillServiceErrors(t *testing.T, svc *TillService, session string) {
	t.Helper()
	ctx := t.Context()
	anonymous := auth.Principal{}
	if _, err := svc.CreateTill(ctx, anonymous, tillTestRequestID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous till = %v", err)
	}
	noOffice := auth.Principal{ID: "principal-no-office", Roles: []auth.Role{auth.Role(RoleTillSupervisor)}}
	_, err := svc.CreateTill(ctx, noOffice, tillTestRequestID)
	fields, ok := api.ConflictFields(err)
	if !ok || len(fields) != 1 || fields[0].Reason != string(domain.ReasonRoleMissing) ||
		fields[0].Pointer != tillOfficePointer || api.Status(err) != http.StatusForbidden {
		t.Fatalf("office-less till = %v fields=%+v", err, fields)
	}
	if _, err := svc.OpenSession(ctx, anonymous, tillTestRequestID, session); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous open = %v", err)
	}
	if _, err := svc.SuspendSession(ctx, anonymous, tillTestRequestID, session,
		SuspendTillSessionRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous suspend = %v", err)
	}
	if _, err := svc.ResumeSession(ctx, anonymous, tillTestRequestID, session); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous resume = %v", err)
	}
	if _, err := svc.GetSession(ctx, anonymous, session); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous read = %v", err)
	}
}

func assertTillRevisionConflict(ctx context.Context, t *testing.T, st *Store, session string) {
	t.Helper()
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockTillSession(ctx, tx, session)
		if err != nil || !found {
			return errors.Join(err, domain.ErrNotFound)
		}
		row.State = string(TillSessionStateSuspended)
		if err := updateTillSession(ctx, tx, 999, row); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("stale revision update = %v, want conflict", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func cancelledContext(ctx context.Context) context.Context {
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}
