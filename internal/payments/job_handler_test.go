package payments

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func paymentJobResponse(ctx context.Context, t *testing.T, handler http.Handler, method, path string,
	role auth.Role, status int,
) string {
	t.Helper()
	ctx = api.WithRequestID(ctx, "payment-job-read")
	if role != "" {
		ctx = auth.WithPrincipal(ctx, auth.Principal{
			ID: "reader", Roles: []auth.Role{role}, Office: "A",
		})
	}
	req := httptest.NewRequestWithContext(ctx, method, path, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("%s %s = %d %s, want %d", method, path, rec.Code, rec.Body, status)
	}
	if status >= 400 && rec.Header().Get("Content-Type") != api.ProblemMediaType {
		t.Fatalf("%s %s problem content type = %q", method, path, rec.Header().Get("Content-Type"))
	}
	return rec.Body.String()
}

func TestPaymentJobReadIsScopedAndAudited(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, _ := jobTestStore(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	run := startJobRun(ctx, t, newJobWorker(t, st, now), now)
	handler := NewJobHandler(st, clock.NewFixedClock(now))
	path := JobsPath + "/" + strconv.FormatInt(run.ID, 10)
	paymentJobResponse(ctx, t, handler, http.MethodGet, path, "", http.StatusUnauthorized)
	body := paymentJobResponse(ctx, t, handler, http.MethodGet, path, auth.RoleApplicant, http.StatusForbidden)
	if !strings.Contains(body, "role_missing") {
		t.Fatalf("forbidden body = %s", body)
	}
	for _, role := range []auth.Role{RolePaymentsOfficer, RoleRefundOperator} {
		body := paymentJobResponse(ctx, t, handler, http.MethodGet, path, role, http.StatusOK)
		var got JobRun
		if err := json.Unmarshal([]byte(body), &got); err != nil || got.ID != run.ID ||
			got.Kind != testJobKind || got.State != jobStateClaimed || !got.Cutoff.Equal(run.Cutoff) {
			t.Fatalf("read run = %s, %v", body, err)
		}
	}
	var denied, success int
	err := st.QueryRow(ctx, `SELECT count(*) FILTER (WHERE outcome='denied'),
		count(*) FILTER (WHERE outcome='success') FROM core.audit_record
		WHERE actor=$1 AND request_id=$2 AND target_kind=$3`,
		"reader", "payment-job-read", paymentJobTargetKind).Scan(&denied, &success)
	if err != nil || denied != 1 || success != 2 {
		t.Fatalf("audit denied=%d success=%d err=%v", denied, success, err)
	}
}

func TestPaymentJobReadRejectsInvalidRequestsAndMissingStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, _ := jobTestStore(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	handler := NewJobHandler(st, clock.NewFixedClock(now))
	paymentJobResponse(ctx, t, handler, http.MethodPost, JobsPath+"/1", RolePaymentsOfficer, http.StatusMethodNotAllowed)
	for _, path := range []string{JobsPath + "/999", JobsPath + "/0", JobsPath + "/abc",
		JobsPath + "/1/extra", JobsPath} {
		paymentJobResponse(ctx, t, handler, http.MethodGet, path, RolePaymentsOfficer, http.StatusNotFound)
	}
	unavailable := NewJobHandler(nil, clock.NewFixedClock(now))
	paymentJobResponse(ctx, t, unavailable, http.MethodGet, JobsPath+"/1", RolePaymentsOfficer, http.StatusServiceUnavailable)
}
