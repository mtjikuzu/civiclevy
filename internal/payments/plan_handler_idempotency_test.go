package payments

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

func planKeyedRequest(t *testing.T, h http.Handler, actor auth.Principal, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, PlansPath, strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), actor))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(idempotency.HeaderKey, key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPlanRequestRepeatedWithOneIdempotencyKeyLeavesOnePlan(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	body := planCreateBody(10, true)
	first := planKeyedRequest(t, h, owner, "plan-key-one", body)
	replay := planKeyedRequest(t, h, owner, "plan-key-one", body)
	if first.Code != http.StatusCreated || replay.Code != http.StatusCreated ||
		first.Body.String() != replay.Body.String() {
		t.Fatalf("first = %d %s, replay = %d %s", first.Code, first.Body, replay.Code, replay.Body)
	}
	if count := planRowCount(t, f.st, "payments.plan"); count != 1 {
		t.Fatalf("plans after a replayed key = %d, want 1", count)
	}
	changed := planKeyedRequest(t, h, owner, "plan-key-one", planCreateBody(6, true))
	if changed.Code != http.StatusConflict {
		t.Fatalf("same key with other content = %d %s, want 409", changed.Code, changed.Body)
	}
	if count := planRowCount(t, f.st, "payments.plan"); count != 1 {
		t.Fatalf("plans after a conflicting key = %d, want 1", count)
	}
	fresh := planKeyedRequest(t, h, owner, "plan-key-two", body)
	if fresh.Code != http.StatusCreated || planRowCount(t, f.st, "payments.plan") != 2 {
		t.Fatalf("a new key = %d %s, want a second plan", fresh.Code, fresh.Body)
	}
}

func TestPlanRequestRechecksStaffRoleOnReplay(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	actor := planOfficer()
	body := planStaffRequestBody()
	first := planKeyedRequest(t, h, actor, "officer-plan", body)
	decodePlanResponse(t, first, http.StatusCreated)
	actor.Roles = []auth.Role{auth.RoleMaker}
	replay := planKeyedRequest(t, h, actor, "officer-plan", body)
	if replay.Code != http.StatusNotFound {
		t.Errorf("plan replay after losing Payments authority = %d, want 404", replay.Code)
	}
}

func planStaffRequestBody() string {
	return strings.TrimSuffix(planCreateBody(10, false), "}") +
		`,"acceptance_evidence_sha256":"` + strings.Repeat("a", 64) + `"}`
}
