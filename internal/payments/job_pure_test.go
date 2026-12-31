package payments

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestJobRunTransitionsAcceptValidStates(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct{ name, from, to string }{
		{"claimed to running", jobStateClaimed, jobStateRunning},
		{"running to stopped", jobStateRunning, jobStateStopped},
		{"running to finished", jobStateRunning, jobStateFinished},
		{"stopped to running", jobStateStopped, jobStateRunning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run, err := (JobRun{State: tc.from, Revision: 3}).transition(tc.to, at)
			if err != nil {
				t.Fatalf("transition: %v", err)
			}
			assertTransitionedRun(t, run, tc.to, at)
		})
	}
}

func assertTransitionedRun(t *testing.T, run JobRun, to string, at time.Time) {
	t.Helper()
	if run.State != to || run.Revision != 4 {
		t.Fatalf("transition result = %+v", run)
	}
	if to == jobStateFinished {
		if run.FinishedAt == nil || !run.FinishedAt.Equal(at) {
			t.Fatalf("finished_at = %v, want %v", run.FinishedAt, at)
		}
		return
	}
	if run.FinishedAt != nil {
		t.Fatalf("finished_at = %v for state %s", run.FinishedAt, run.State)
	}
}

func TestJobRunTransitionsRejectInvalidStates(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct{ name, from, to string }{
		{"claimed to finished", jobStateClaimed, jobStateFinished},
		{"stopped to finished", jobStateStopped, jobStateFinished},
		{"finished to running", jobStateFinished, jobStateRunning},
		{"running to claimed", jobStateRunning, jobStateClaimed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := (JobRun{State: tc.from, Revision: 3}).transition(tc.to, at)
			fields, ok := api.ConflictFields(err)
			if !ok || fields[0].Reason != string(domain.ReasonInvalidState) {
				t.Fatalf("transition error = %v, want invalid_state conflict", err)
			}
		})
	}
}

func TestRegisteredPaymentsJobsAndTriggers(t *testing.T) {
	t.Parallel()
	registrations := Registrations()
	if len(registrations) != 20 {
		t.Fatalf("registrations = %+v, want 20", registrations)
	}
	assertRegistration(t, registrations[0], JobSurgeWatch, TriggerHourly, "")
	assertRegistration(t, registrations[1], JobRefundHoldResolution, TriggerHourly, "")
	assertRegistration(t, registrations[2], JobBankLineMatching, TriggerEvent, BankStatementLoadedEventType)
	assertRegistration(t, registrations[3], JobReportBuild, TriggerDaily, "")
	assertRegistration(t, registrations[4], JobInstructionAnswerAlert, TriggerDaily, "")
	assertRegistration(t, registrations[5], JobPayoutAccountCooling, TriggerDaily, "")
	assertRegistration(t, registrations[6], JobTouristExpiry, TriggerDaily, "")
	assertRegistration(t, registrations[7], JobRefundClock, TriggerDaily, "")
	assertRegistration(t, registrations[8], JobLiabilityBackfill, TriggerDaily, "")
	assertRegistration(t, registrations[9], JobBulkTouristClaims, TriggerDaily, "")
	assertRegistration(t, registrations[10], JobAssessmentRefunds, TriggerDaily, "")
	assertRegistration(t, registrations[11], JobRefundRiskScoring, TriggerDaily, "")
	assertRegistration(t, registrations[12], JobOrderExpiry, TriggerDaily, "")
	assertRegistration(t, registrations[13], JobPlanWatch, TriggerDaily, "")
	assertRegistration(t, registrations[14], JobBankLineMatching, TriggerDaily, "")
	assertRegistration(t, registrations[15], JobEnrichmentTimeout, TriggerHourly, "")
	assertRegistration(t, registrations[16], JobProviderSettlementWatch, TriggerDaily, "")
	assertRegistration(t, registrations[17], JobLedgerParity, TriggerDaily, "")
	assertRegistration(t, registrations[18], JobPayoutHandoff, TriggerHourly, "")
	assertRegistration(t, registrations[19], JobClosureRefundReadback, TriggerDaily, "")
	if got := HourlyJobKinds(); len(got) != 4 || got[0] != JobSurgeWatch ||
		got[1] != JobRefundHoldResolution || got[2] != JobEnrichmentTimeout ||
		got[3] != JobPayoutHandoff {
		t.Fatalf("hourly kinds = %v", got)
	}
	daily := []string{JobReportBuild, JobInstructionAnswerAlert, JobPayoutAccountCooling,
		JobTouristExpiry, JobRefundClock, JobLiabilityBackfill, JobBulkTouristClaims,
		JobAssessmentRefunds, JobRefundRiskScoring, JobOrderExpiry, JobPlanWatch, JobBankLineMatching,
		JobProviderSettlementWatch, JobLedgerParity, JobClosureRefundReadback}
	if got := DailyJobKinds(); !slices.Equal(got, daily) {
		t.Fatalf("daily kinds = %v, want %v", got, daily)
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
	if err := (&JobService{worker: &JobWorker{}}).RunHourly(ctx, JobEnrichmentTimeout, at); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("enrichment timeout without pack = %v, want unavailable", err)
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
