package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

type fakeDailyJob struct {
	name string
	run  func(context.Context, string) error
}

func (j fakeDailyJob) Name() string { return j.name }

func (j fakeDailyJob) RunDaily(ctx context.Context, requestID string) error {
	if j.run == nil {
		return nil
	}
	return j.run(ctx, requestID)
}

func TestBuildClearanceWiresServiceForHandlerAndScheduler(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	st := storetest.New(t)
	svc := wiring.BuildClearance(st, pack, c, slog.New(slog.DiscardHandler))
	if svc == nil {
		t.Fatal("BuildClearance returned nil")
	}
	var committed clearance.Case
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var commitErr error
		committed, commitErr = svc.CommitCaseTx(ctx, tx, clearance.CaseCommand{
			Reference: "case-wired", RetryKey: "retry-wired",
			Tasks: []clearance.TaskRequest{{Destination: clearance.DestinationAccounting, Action: clearance.ActionRefund}},
		})
		return commitErr
	})
	if err != nil {
		t.Fatalf("CommitCaseTx: %v", err)
	}
	handler := auth.Middleware(auth.NewSyntheticResolver(wiring.DemoPrincipals()))(clearance.NewHandler(svc))
	path := "/api/v1/task-notices/" + strconv.FormatInt(committed.Tasks[0].ID, 10) + "/acknowledge"
	for _, tc := range []struct {
		token string
		want  int
	}{
		{"", http.StatusUnauthorized},
		{"applicant-1", http.StatusForbidden},
		{"service", http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, http.NoBody)
		if tc.token != "" {
			req.Header.Set(auth.SyntheticPrincipalHeader, tc.token)
		}
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("acknowledge as %q status = %d, want %d body=%s", tc.token, rec.Code, tc.want, rec.Body.String())
		}
	}
	if job := (clearanceDailyJob{svc: nil}); job.RunDaily(t.Context(), "req") != nil {
		t.Fatal("nil clearance job returned error")
	}
	job := clearanceDailyJob{svc: svc}
	if job.Name() != "task_notice_escalation" {
		t.Fatalf("job name = %q", job.Name())
	}
	if err := job.RunDaily(t.Context(), "daily-wired"); err != nil {
		t.Fatalf("clearance job RunDaily: %v", err)
	}
}

func TestRunDailyJobsLogsSuccessFailureAndSkipsNil(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	called := 0
	jobs := []dailyJob{
		nil,
		fakeDailyJob{name: "ok", run: func(context.Context, string) error { called++; return nil }},
		fakeDailyJob{name: "bad", run: func(context.Context, string) error { return errors.New("boom") }},
	}
	runDailyJobs(t.Context(), logger, "test", "req-1", jobs)
	if called != 1 {
		t.Fatalf("job calls = %d, want 1", called)
	}
	got := logs.String()
	if !strings.Contains(got, "daily job completed") || !strings.Contains(got, "job=ok") ||
		!strings.Contains(got, "daily job failed") || !strings.Contains(got, "job=bad") {
		t.Fatalf("daily job logs = %q", got)
	}
}

func TestStartDailySchedulerRunsAdditionalDailyJobsOnCatchUp(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack := schedulerTestPack(t, now)
	runner := &recordingRunner{called: make(chan string, 2)}
	jobCalled := make(chan string, 2)
	job := fakeDailyJob{name: "extra", run: func(_ context.Context, requestID string) error {
		select {
		case jobCalled <- requestID:
		default:
		}
		return nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	startDailyScheduler(ctx, runner, pack, clock.NewFixedClock(now),
		slog.New(slog.DiscardHandler), job)
	select {
	case requestID := <-jobCalled:
		if requestID != "startup-catch-up" {
			t.Fatalf("additional job request id = %q", requestID)
		}
	case <-time.After(time.Second):
		t.Fatal("additional daily job did not run on catch-up")
	}
	cancel()
}

func TestRunWithDatabaseWiresTaskNoticeRoute(t *testing.T) {
	t.Parallel()
	dbURL := storetest.MigratedURL(t)
	l := listenLocal(t)
	getenv := func(key string) string {
		switch key {
		case "DATABASE_URL":
			return dbURL
		case "CIVICLEVY_SYNTHETIC_PRINCIPALS":
			return "enabled"
		default:
			return ""
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, nil, l)
	}()
	waitForStatus(t, "http://"+l.Addr().String()+"/readyz", http.StatusOK)
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+l.Addr().String()+"/api/v1/task-notices/1", http.NoBody)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set(auth.SyntheticPrincipalHeader, "service")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request task notice route: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown task notice status = %d, want 404", resp.StatusCode)
	}
	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("runWithListener = %v, want nil", err)
	}
}
