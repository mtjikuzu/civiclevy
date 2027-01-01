package clearance

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/server"
)

func handlerTestServer(t *testing.T, svc *Service, c clock.Clock) http.Handler {
	t.Helper()
	resolver := auth.NewStaticResolver(auth.Principal{
		ID:      domain.PrincipalID("principal-service"),
		Roles:   []auth.Role{auth.RoleService},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	})
	return server.New(
		c,
		server.ReadinessFunc(func(context.Context) error { return nil }),
		slog.New(slog.DiscardHandler),
		resolver,
		server.WithRoute("/api/v1/task-notices/", NewHandler(svc)),
	)
}

func TestE1cTaskNoticeHandlerReadsAndAcknowledgesIdempotently(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, db, _ := newTestService(t, c)
	committed, err := svc.commitCase(t.Context(), refundCase("case-http", "retry-http"))
	if err != nil {
		t.Fatalf("CommitCase: %v", err)
	}
	notice := committed.Tasks[0]
	handler := handlerTestServer(t, svc, c)

	getRec := serveTaskRequest(t, handler, http.MethodGet,
		"/api/v1/task-notices/"+strconv.FormatInt(notice.ID, 10), "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET notice status = %d body=%s", getRec.Code, getRec.Body.String())
	}
	var view TaskNotice
	if err := json.Unmarshal(getRec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode GET body: %v", err)
	}
	if view.ID != notice.ID || view.CaseRef != notice.CaseRef {
		t.Fatalf("GET notice = %+v", view)
	}

	ackPath := "/api/v1/task-notices/" + strconv.FormatInt(notice.ID, 10) + "/acknowledge"
	firstRec := serveTaskRequest(t, handler, http.MethodPost, ackPath, "ack-key")
	if firstRec.Code != http.StatusOK {
		t.Fatalf("POST acknowledge status = %d body=%s", firstRec.Code, firstRec.Body.String())
	}
	var first TaskNotice
	if err := json.Unmarshal(firstRec.Body.Bytes(), &first); err != nil {
		t.Fatalf("decode acknowledge body: %v", err)
	}
	if first.AcknowledgementState != AcknowledgementAcknowledged || first.AcknowledgedAt == nil {
		t.Fatalf("acknowledged notice = %+v", first)
	}
	secondRec := serveTaskRequest(t, handler, http.MethodPost, ackPath, "ack-key-2")
	if secondRec.Code != http.StatusOK {
		t.Fatalf("second acknowledge status = %d body=%s", secondRec.Code, secondRec.Body.String())
	}
	var second TaskNotice
	if err := json.Unmarshal(secondRec.Body.Bytes(), &second); err != nil {
		t.Fatalf("decode second acknowledge body: %v", err)
	}
	if got := scalarCount(t, db, `SELECT count(*) FROM mutation_audit WHERE target_kind='task_notice' AND target=$1
 AND action='task_acknowledged' AND previous_state='pending' AND next_state='acknowledged'
 AND actor='principal-service' AND ip_address<>'' AND correlation_reference=$2`, strconv.FormatInt(notice.ID, 10), firstRec.Header().Get("X-Request-Id")); got != 1 {
		t.Fatalf("acknowledgement evidence count = %d", got)
	}
	if second.AcknowledgedAt == nil || !second.AcknowledgedAt.Equal(*first.AcknowledgedAt) {
		t.Fatalf("second acknowledgement timestamp = %v, want %v", second.AcknowledgedAt, first.AcknowledgedAt)
	}
}

func TestE1cTaskNoticeHandlerErrorsAndMethods(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, _, _ := newTestService(t, c)
	committed, err := svc.commitCase(t.Context(), refundCase("case-http-err", "retry-http-err"))
	if err != nil {
		t.Fatalf("CommitCase: %v", err)
	}
	noticeID := strconv.FormatInt(committed.Tasks[0].ID, 10)
	handler := handlerTestServer(t, svc, c)

	invalid := serveTaskRequest(t, handler, http.MethodGet, "/api/v1/task-notices/not-an-id", "")
	if invalid.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid id status = %d, want 422", invalid.Code)
	}
	missing := serveTaskRequest(t, handler, http.MethodPost,
		"/api/v1/task-notices/999999/acknowledge", "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing notice status = %d, want 404", missing.Code)
	}
	badMethod := serveTaskRequest(t, handler, http.MethodGet,
		"/api/v1/task-notices/"+noticeID+"/acknowledge", "")
	if badMethod.Code != http.StatusMethodNotAllowed || badMethod.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET acknowledge status = %d allow=%q, want 405 POST",
			badMethod.Code, badMethod.Header().Get("Allow"))
	}
	badGet := serveTaskRequest(t, handler, http.MethodPost, "/api/v1/task-notices/"+noticeID, "")
	if badGet.Code != http.StatusMethodNotAllowed || badGet.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST get status = %d allow=%q, want 405 GET",
			badGet.Code, badGet.Header().Get("Allow"))
	}
	notFound := serveTaskRequest(t, handler, http.MethodGet, "/api/v1/task-notices/1/unknown", "")
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("unknown path status = %d, want 404", notFound.Code)
	}
	var problem api.Problem
	if err := json.Unmarshal(invalid.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v", err)
	}
	if problem.Status != http.StatusUnprocessableEntity || problem.Detail != "invalid task notice request" {
		t.Fatalf("problem = %+v", problem)
	}
}

func TestE1cTaskNoticeHandlerWithoutStoreStillExposesRoutes(t *testing.T) {
	t.Parallel()
	handler := NewHandler(nil)
	anon := serveTaskRequest(t, handler, http.MethodGet, "/api/v1/task-notices/1", "")
	requireEqual(t, "anonymous read", anon.Code, http.StatusUnauthorized)
	catalog, ok := handler.(httproute.Cataloger)
	if !ok {
		t.Fatal("handler does not implement Cataloger")
	}
	routes := catalog.RouteCatalog()
	if len(routes) != 2 {
		t.Fatalf("routes = %+v, want 2", routes)
	}
	if routes[0].Path != "/api/v1/task-notices/{id}" ||
		routes[1].Path != "/api/v1/task-notices/{id}/acknowledge" {
		t.Fatalf("routes = %+v", routes)
	}
}

func serveTaskRequest(t *testing.T, handler http.Handler, method, path, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(""))
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestNoticeAccessAndEscalation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		role   auth.Role
		office auth.Office
		want   int
	}{
		{auth.RoleApplicant, "", http.StatusForbidden},
		{auth.RoleSupervisor, "A", http.StatusForbidden},
		{auth.RoleChecker, "B", http.StatusForbidden},
		{auth.RoleService, "A", http.StatusOK},
		{auth.RoleMaker, "A", http.StatusOK},
		{auth.RoleChecker, "A", http.StatusOK},
	} {
		name := string(tc.role) + string(tc.office)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, _, _ := newTestService(t, newStepClock(testInstant))
			committed, err := svc.commitCase(t.Context(), refundCase("case-"+name, "retry-"+name))
			requireNoError(t, "commit", err)
			notice := committed.Tasks[0]
			actor := auth.Principal{ID: domain.PrincipalID(name), Roles: []auth.Role{tc.role}, Office: tc.office, Offices: []auth.Office{"A"}}
			h := auth.Middleware(auth.NewStaticResolver(actor))(NewHandler(svc))
			path := "/api/v1/task-notices/" + strconv.FormatInt(notice.ID, 10)
			get := serveTaskRequest(t, h, http.MethodGet, path, "")
			ack := serveTaskRequest(t, h, http.MethodPost, path+"/acknowledge", "ack-"+name)
			if get.Code != tc.want || ack.Code != tc.want {
				t.Errorf("read %d, acknowledge %d, want %d", get.Code, ack.Code, tc.want)
			}
			_, err = svc.EscalateDue(t.Context(), notice.Deadline, name)
			requireNoError(t, "escalate", err)
			stored, err := svc.GetNotice(t.Context(), notice.ID)
			requireNoError(t, "read notice", err)
			if tc.want == http.StatusForbidden {
				requireTrue(t, "no acknowledgement", stored.AcknowledgedAt == nil)
				assertEscalatedNotice(t, stored, notice.Deadline)
			} else {
				requireTrue(t, "acknowledged", stored.AcknowledgedAt != nil)
				requireEqual(t, "escalation", stored.EscalationState, EscalationPending)
			}
		})
	}
}
