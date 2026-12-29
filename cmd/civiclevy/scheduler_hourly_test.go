package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

type manualClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *manualClock) Advance(delay time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(delay)
}

type recordingHourlyJob struct {
	mu      sync.Mutex
	windows []time.Time
	called  chan time.Time
	err     error
}

func (j *recordingHourlyJob) Name() string { return "recording_hourly" }

func (j *recordingHourlyJob) RunHourly(_ context.Context, window time.Time) error {
	j.mu.Lock()
	j.windows = append(j.windows, window)
	j.mu.Unlock()
	if j.called != nil {
		j.called <- window
	}
	return j.err
}

func (j *recordingHourlyJob) windowCount() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.windows)
}

func TestNextHourlyRunUsesTheNextUTCHourBoundary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		now  time.Time
		want time.Time
	}{
		{time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 15, 12, 0, 1, 0, time.UTC), time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 15, 12, 59, 59, 999000000, time.UTC), time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 15, 23, 30, 0, 0, time.UTC), time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 15, 14, 15, 0, 0, time.FixedZone("plus2", 2*3600)), time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)},
	}
	for _, tc := range cases {
		if got := NextHourlyRun(tc.now); !got.Equal(tc.want) {
			t.Errorf("NextHourlyRun(%v) = %v, want %v", tc.now, got, tc.want)
		}
	}
}

func TestHourlySchedulerRunsTwiceAcrossTwoInjectedHours(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := &manualClock{at: start}
	job := &recordingHourlyJob{called: make(chan time.Time, 2)}
	waits := make(chan time.Duration, 2)
	resume := make(chan struct{})
	wait := func(ctx context.Context, delay time.Duration) bool {
		select {
		case waits <- delay:
		case <-ctx.Done():
			return false
		}
		select {
		case <-resume:
			c.Advance(delay)
			return true
		case <-ctx.Done():
			return false
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runHourly(ctx, c, wait, slog.New(slog.DiscardHandler), []hourlyJob{job})
	}()
	for hour := 1; hour <= 2; hour++ {
		select {
		case delay := <-waits:
			if delay != time.Hour {
				t.Fatalf("wait delay = %v, want 1h", delay)
			}
		case <-time.After(time.Second):
			t.Fatalf("scheduler did not ask for hour %d", hour)
		}
		resume <- struct{}{}
		select {
		case got := <-job.called:
			want := start.Add(time.Duration(hour) * time.Hour)
			if !got.Equal(want) {
				t.Fatalf("run %d window = %v, want %v", hour, got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("hourly job did not run on hour %d", hour)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("hourly scheduler did not stop")
	}
	if got := job.windowCount(); got != 2 {
		t.Fatalf("hourly job ran %d times, want 2", got)
	}
}

func TestHourlyJobLoggingAndRegistration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	window := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	jobs := []hourlyJob{
		nil,
		hourlyJobFunc{name: "ok", run: func(context.Context, time.Time) error { return nil }},
		hourlyJobFunc{name: "bad", run: func(context.Context, time.Time) error { return errors.New("boom") }},
	}
	runHourlyJobs(ctx, logger, window, jobs)
	output := logs.String()
	if !strings.Contains(output, "hourly job completed") || !strings.Contains(output, "job=ok") ||
		!strings.Contains(output, "hourly job failed") || !strings.Contains(output, "job=bad") {
		t.Fatalf("hourly logs = %q", output)
	}
	if err := (hourlyJobFunc{name: "empty"}).RunHourly(ctx, window); err != nil {
		t.Fatalf("empty hourly job = %v", err)
	}
	registered := paymentsHourlyJobs(&payments.JobService{})
	kinds := payments.HourlyJobKinds()
	if len(registered) != len(kinds) {
		t.Fatalf("registered hourly jobs = %d, want %d", len(registered), len(kinds))
	}
	for i, job := range registered {
		if job.Name() != kinds[i] {
			t.Fatalf("registered hourly job %d = %q, want %q", i, job.Name(), kinds[i])
		}
	}
	if err := registered[0].RunHourly(ctx, window); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unwired hourly job = %v, want unavailable", err)
	}
	if got := paymentsHourlyJobs(nil); got != nil {
		t.Fatalf("nil service hourly jobs = %v", got)
	}
	if !waitTimer(ctx, 0) {
		t.Fatal("zero waitTimer did not fire")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if waitTimer(canceled, time.Hour) {
		t.Fatal("canceled waitTimer fired")
	}
	startHourlyScheduler(ctx, nil, logger)
	startHourlyScheduler(ctx, clock.NewFixedClock(window), logger)
	runHourly(ctx, nil, nil, logger, nil)
	runHourly(ctx, clock.NewFixedClock(window), func(context.Context, time.Duration) bool { return false },
		logger, registered)
}
