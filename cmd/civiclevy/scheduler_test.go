package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

type recordingRunner struct {
	mu     sync.Mutex
	calls  []string
	called chan string
	result registration.DueWorkResult
	err    error
}

func (r *recordingRunner) RunScheduledDaily(_ context.Context, requestID string) (registration.DueWorkResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, requestID)
	r.mu.Unlock()
	if r.called != nil {
		select {
		case r.called <- requestID:
		default:
		}
	}
	return r.result, r.err
}

func (r *recordingRunner) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func schedulerTestPack(t *testing.T, now time.Time) *countrypack.Pack {
	t.Helper()
	c := clock.NewFixedClock(now)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return pack
}

func TestStartDailySchedulerRunsCatchUpOnStartup(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack := schedulerTestPack(t, now)
	runner := &recordingRunner{
		called: make(chan string, 2),
		result: registration.DueWorkResult{Date: "2026-12-15", CatchUp: true},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	startDailyScheduler(ctx, runner, pack, clock.NewFixedClock(now), slog.New(slog.DiscardHandler))

	select {
	case requestID := <-runner.called:
		if requestID != "startup-catch-up" {
			t.Fatalf("startup catch-up request id = %q", requestID)
		}
	case <-time.After(time.Second):
		t.Fatal("startup catch-up did not run")
	}
	cancel()
}

func TestStartDailySchedulerSkipsCatchUpWhenDisabled(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack := schedulerTestPack(t, now)
	pack.Scheduling.CatchUpOnStartup = false
	runner := &recordingRunner{called: make(chan string, 2)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	startDailyScheduler(ctx, runner, pack, clock.NewFixedClock(now), slog.New(slog.DiscardHandler))

	select {
	case requestID := <-runner.called:
		t.Fatalf("disabled catch-up unexpectedly ran %q", requestID)
	case <-time.After(100 * time.Millisecond):
	}
	if got := runner.callCount(); got != 0 {
		t.Fatalf("disabled catch-up calls = %d, want 0", got)
	}
	cancel()
}

func TestStartDailySchedulerRunsDailyTimer(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 0, 59, 59, 999000000, time.UTC)
	pack := schedulerTestPack(t, now)
	pack.Scheduling.CatchUpOnStartup = false
	runner := &recordingRunner{
		called: make(chan string, 2),
		result: registration.DueWorkResult{Date: "2026-12-15"},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	startDailyScheduler(ctx, runner, pack, clock.NewFixedClock(now), slog.New(slog.DiscardHandler))

	select {
	case requestID := <-runner.called:
		if requestID != "daily-run-2026-12-15" {
			t.Fatalf("daily timer request id = %q", requestID)
		}
	case <-time.After(time.Second):
		t.Fatal("daily timer did not run")
	}
	cancel()
}

func TestStartDailySchedulerRejectsInvalidDailyTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack := schedulerTestPack(t, now)
	pack.Scheduling.CatchUpOnStartup = false
	pack.Scheduling.DailyRunAt = "25:00"
	runner := &recordingRunner{called: make(chan string, 2)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	startDailyScheduler(ctx, runner, pack, clock.NewFixedClock(now), slog.New(slog.DiscardHandler))
	select {
	case requestID := <-runner.called:
		t.Fatalf("invalid schedule unexpectedly ran %q", requestID)
	case <-time.After(100 * time.Millisecond):
	}
	if got := runner.callCount(); got != 0 {
		t.Fatalf("invalid schedule calls = %d, want 0", got)
	}
	cancel()
}

func TestStartDailySchedulerIgnoresNilInputs(t *testing.T) {
	t.Parallel()
	startDailyScheduler(t.Context(), nil, nil, nil, slog.New(slog.DiscardHandler))
}

func TestLogDailyRunSuccessAndFailure(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.DiscardHandler)
	logDailyRun(t.Context(), logger, "test_success",
		registration.DueWorkResult{Date: "2026-12-15", ActivatedCount: 1, DormantCount: 2}, nil)
	logDailyRun(t.Context(), logger, "test_failure",
		registration.DueWorkResult{}, errors.New("boom"))
}
