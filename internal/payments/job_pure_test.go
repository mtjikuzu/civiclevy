package payments

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestJobRunTransitions(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		from    string
		to      string
		wantErr bool
	}{
		{"claimed to running", jobStateClaimed, jobStateRunning, false},
		{"running to stopped", jobStateRunning, jobStateStopped, false},
		{"running to finished", jobStateRunning, jobStateFinished, false},
		{"stopped to running", jobStateStopped, jobStateRunning, false},
		{"claimed to finished", jobStateClaimed, jobStateFinished, true},
		{"stopped to finished", jobStateStopped, jobStateFinished, true},
		{"finished to running", jobStateFinished, jobStateRunning, true},
		{"running to claimed", jobStateRunning, jobStateClaimed, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run, err := (JobRun{State: tc.from, Revision: 3}).transition(tc.to, at)
			if tc.wantErr {
				fields, ok := api.ConflictFields(err)
				if !ok || fields[0].Reason != string(domain.ReasonInvalidState) {
					t.Fatalf("transition error = %v, want invalid_state conflict", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("transition: %v", err)
			}
			if run.State != tc.to || run.Revision != 4 {
				t.Fatalf("transition result = %+v", run)
			}
			if (tc.to == jobStateFinished) != (run.FinishedAt != nil) ||
				run.FinishedAt != nil && !run.FinishedAt.Equal(at) {
				t.Fatalf("finished_at = %v for state %s", run.FinishedAt, run.State)
			}
		})
	}
}

func TestRegisteredPaymentsJobsAndTriggers(t *testing.T) {
	t.Parallel()
	registrations := Registrations()
	if len(registrations) != 3 {
		t.Fatalf("registrations = %+v, want 3", registrations)
	}
	assertRegistration(t, registrations[0], JobSurgeWatch, TriggerHourly, "")
	assertRegistration(t, registrations[1], JobRefundHoldResolution, TriggerHourly, "")
	assertRegistration(t, registrations[2], JobBankLineMatching, TriggerEvent, BankStatementLoadedEventType)
	if got := HourlyJobKinds(); len(got) != 2 || got[0] != JobSurgeWatch || got[1] != JobRefundHoldResolution {
		t.Fatalf("hourly kinds = %v", got)
	}
	if !isHourlyKind(JobSurgeWatch) || isHourlyKind(JobBankLineMatching) {
		t.Fatal("hourly kind classification is wrong")
	}
	if kind, ok := eventJobKind(BankStatementLoadedEventType); !ok || kind != JobBankLineMatching {
		t.Fatalf("event job = %q, %t", kind, ok)
	}
	if _, ok := eventJobKind("other"); ok {
		t.Fatal("unknown event mapped to a job")
	}
}

func assertRegistration(t *testing.T, got JobRegistration, kind string, trigger JobTrigger, eventType string) {
	t.Helper()
	if got.Kind != kind || got.Trigger != trigger || got.EventType != eventType {
		t.Fatalf("registration = %+v, want %s/%s/%q", got, kind, trigger, eventType)
	}
}

func TestJobServiceRejectsBadTriggersWithoutWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if err := (&JobService{}).RunHourly(ctx, JobSurgeWatch, at); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("hourly without worker = %v", err)
	}
	if err := (&JobService{}).RunHourly(ctx, "other", at); err == nil {
		t.Fatal("unknown hourly kind accepted")
	}
	if err := (&JobService{}).RunEvent(ctx, BankStatementLoadedEventType, at); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("event without worker = %v", err)
	}
	if err := (&JobService{}).RunEvent(ctx, "other", at); err == nil {
		t.Fatal("unknown event accepted")
	}
	var service *JobService
	if err := service.RunEvent(ctx, BankStatementLoadedEventType, at); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service event = %v", err)
	}
}

func TestNewJobWorkerRequiresDatabaseAndClock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if _, err := NewJobWorker(ctx, nil, clock.NewFixedClock(at)); err == nil {
		t.Fatal("worker without database accepted")
	}
	if _, err := NewJobWorker(ctx, &Store{}, nil); err == nil {
		t.Fatal("worker without clock accepted")
	}
}
