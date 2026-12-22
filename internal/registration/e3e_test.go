package registration

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

type e3eRecordingFiling struct {
	inner *LocalFilingSimulation
	mu    sync.Mutex
	calls []string
	seen  int
}

func (r *e3eRecordingFiling) PrepareReturns(ctx context.Context, query FilingQuery) ([]OutstandingReturn, error) {
	r.record("prepare")
	return r.inner.PrepareReturns(ctx, query)
}

func (r *e3eRecordingFiling) OutstandingReturns(ctx context.Context, query FilingQuery) ([]OutstandingReturn, error) {
	r.mu.Lock()
	r.calls = append(r.calls, "list")
	if prepared := len(r.inner.PreparedReturns()); prepared > r.seen {
		r.seen = prepared
	}
	r.mu.Unlock()
	return r.inner.OutstandingReturns(ctx, query)
}

func (r *e3eRecordingFiling) record(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *e3eRecordingFiling) snapshot() ([]string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...), r.seen
}

func e3eSubmitOwnerSuspension(t *testing.T, s *testServer, tin, reference, day string) TypeStatusRequest {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, typeStatusRequestsPath(tin, reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "temporary seasonal halt",
			map[string]any{"event_date": day}), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeTypeStatusRequest(t, rec)
}

func e3eOutboxNotice(t *testing.T, s *testServer, requestRef, kind, field string) string {
	t.Helper()
	return scalarString(t, s.store,
		`SELECT COALESCE(data->>$3, '') FROM domain_events_outbox WHERE subject = $1 AND event_type = $2`,
		"type-status-request:"+requestRef, outbox.EventType(kind), field)
}

func TestSubmissionPreparesMissingReturnOnceAndListsBothPrerequisites(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	recording := &e3eRecordingFiling{inner: sim}
	s := newTestServerWith(t, WithFilingSimulation(recording))
	app, vat := e3aActiveVAT(t, s, "000000601", "Nora", "North")
	today := fixedInstant.Format("2006-01-02")
	day := func(offset int) string { return fixedInstant.AddDate(0, 0, offset).Format("2006-01-02") }
	existing := e3aReturn("vat-2026-10", "2026-10-01", "2026-10-31", "2026-11-20")
	missing := e3aReturn("vat-2026-11", "2026-11-01", "2026-11-30", today)
	sim.SeedReturn(app.TaxpayerRef, "vat", existing)
	sim.SeedMissingReturn(app.TaxpayerRef, "vat", missing)

	statusReq := e3eSubmitOwnerSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)
	e3eAssertPreparedOnceAndListed(t, sim, recording, app.TaxpayerRef)
	e3eAssertOutstandingReturnsAndTimers(t, statusReq, day)
	e3eAssertOwnerAndPersistence(t, s, statusReq)
	e3eAssertRepeatedPreparationIsIdempotent(t, sim, app.TaxpayerRef, today)
}

func e3eAssertPreparedOnceAndListed(t *testing.T, sim *LocalFilingSimulation, recording *e3eRecordingFiling, taxpayerRef string) {
	t.Helper()
	prepared := sim.PreparedReturns()
	if len(prepared) != 1 || prepared[0].Obligation != "vat-2026-11" || prepared[0].PeriodEnd != "2026-11-30" {
		t.Fatalf("prepared returns = %+v, want only the missing November return", prepared)
	}
	calls, seen := recording.snapshot()
	if len(calls) != 2 || calls[0] != "prepare" || calls[1] != "list" {
		t.Fatalf("filing calls = %v, want [prepare list]", calls)
	}
	if seen != 1 {
		t.Fatalf("prepared returns visible when prerequisites listed = %d, want 1", seen)
	}
	if filed := sim.FiledReturns(taxpayerRef, "vat"); len(filed) != 0 {
		t.Fatalf("filed returns after suspension request = %+v, want none", filed)
	}
}

func e3eAssertOutstandingReturnsAndTimers(t *testing.T, statusReq TypeStatusRequest, day func(int) string) {
	t.Helper()
	if len(statusReq.OutstandingReturns) != 2 ||
		statusReq.OutstandingReturns[0].Obligation != "vat-2026-10" ||
		statusReq.OutstandingReturns[1].Obligation != "vat-2026-11" {
		t.Fatalf("acknowledged prerequisites = %+v, want both unfiled periods", statusReq.OutstandingReturns)
	}
	if statusReq.ReminderDueDate != day(7) || statusReq.CancelDueDate != day(15) {
		t.Fatalf("timer dates = reminder %q cancel %q, want %q and %q",
			statusReq.ReminderDueDate, statusReq.CancelDueDate, day(7), day(15))
	}
	if statusReq.AcknowledgedAt == nil || !statusReq.AcknowledgedAt.Equal(fixedInstant) ||
		statusReq.MonitorState != MonitorStateMonitoring {
		t.Fatalf("acknowledgement = %+v, want monitoring with day 7 reminder", statusReq)
	}
}

func e3eAssertOwnerAndPersistence(t *testing.T, s *testServer, statusReq TypeStatusRequest) {
	t.Helper()
	if statusReq.Owner != "principal-owner" || statusReq.Maker != "principal-owner" {
		t.Fatalf("requester owner = %q maker = %q, want principal-owner", statusReq.Owner, statusReq.Maker)
	}
	if got := scalarString(t, s.store,
		`SELECT owner FROM type_registration_status_request WHERE reference = $1`, statusReq.Reference); got != "principal-owner" {
		t.Fatalf("persisted owner = %q, want principal-owner", got)
	}
}

func e3eAssertRepeatedPreparationIsIdempotent(t *testing.T, sim *LocalFilingSimulation, taxpayerRef, today string) {
	t.Helper()
	again, err := sim.PrepareReturns(t.Context(), FilingQuery{
		Taxpayer: taxpayerRef, TaxType: "vat", Through: today,
	})
	if err != nil || len(again) != 0 {
		t.Fatalf("repeated preparation = %+v, %v; want empty nil error", again, err)
	}
	if len(sim.PreparedReturns()) != 1 {
		t.Fatalf("prepared returns after repeat = %d, want 1", len(sim.PreparedReturns()))
	}
}

func TestDay15CancelsOnlyForUnfiledPrerequisiteAndNotifiesOnce(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000602", "Omar", "Oak")
	today := fixedInstant.Format("2006-01-02")
	prerequisite := e3aReturn("vat-2026-10", "2026-10-01", "2026-10-31", "2026-11-20")
	later := e3aReturn("vat-2026-11", "2026-11-01", "2026-11-30", today)
	sim.SeedReturn(app.TaxpayerRef, "vat", prerequisite)
	statusReq := e3eSubmitOwnerSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)
	if len(statusReq.OutstandingReturns) != 1 || statusReq.OutstandingReturns[0].Obligation != "vat-2026-10" {
		t.Fatalf("captured prerequisites = %+v, want only vat-2026-10", statusReq.OutstandingReturns)
	}

	// The later period is outside the captured prerequisite set even though its
	// due date falls within the requested halt date.
	sim.SeedReturn(app.TaxpayerRef, "vat", later)
	clk.Set(fixedInstant.AddDate(0, 0, 15))
	result := e3aRunDaily(t, s.svc, "req-e3e-day15")
	if result.SuspensionCancellations != 1 {
		t.Fatalf("day 15 result = %+v, want one cancellation", result)
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionCancelled); got != 1 {
		t.Fatalf("cancellation notices = %d, want 1", got)
	}
	periods := e3eOutboxNotice(t, s, statusReq.Reference, outbox.ActionSuspensionCancelled, "outstanding_periods")
	if periods != "[\"vat-2026-10:2026-10-01/2026-10-31\"]" {
		t.Fatalf("cancellation outstanding periods = %s, want only the captured prerequisite", periods)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state || ':' || monitor_state || ':' || decision_reason
		 FROM type_registration_status_request WHERE reference = $1`, statusReq.Reference); got != TypeStatusRequestCancelled+":"+MonitorStateCancelled+":"+suspensionCancellationReason {
		t.Fatalf("cancelled request state = %q, want cancelled with cancellation reason", got)
	}
	current, err := sim.OutstandingReturns(t.Context(), FilingQuery{
		Taxpayer: app.TaxpayerRef, TaxType: "vat", Through: today,
	})
	if err != nil || len(current) != 2 {
		t.Fatalf("current unfiled returns = %+v, %v; want prerequisite and later period", current, err)
	}

	cancelledAt := scalarString(t, s.store,
		`SELECT COALESCE(to_char(cancellation_sent_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS'), '')
		 FROM type_registration_status_request WHERE reference = $1`, statusReq.Reference)
	again := e3aRunDaily(t, s.svc, "req-e3e-day15-repeat")
	if again.SuspensionCancellations != 0 {
		t.Fatalf("repeated day 15 result = %+v, want no cancellation", again)
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionCancelled); got != 1 {
		t.Fatalf("cancellation notices after repeat = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		vat.Reference, ActionTypeStatusCancelled); got != 1 {
		t.Fatalf("cancellation history rows after repeat = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_decision WHERE target = $1 AND action = $2`,
		vat.Reference, DecisionStatusCancelled); got != 1 {
		t.Fatalf("cancellation decision rows after repeat = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT COALESCE(to_char(cancellation_sent_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS'), '')
		 FROM type_registration_status_request WHERE reference = $1`, statusReq.Reference); got != cancelledAt {
		t.Fatalf("cancellation timestamp changed on repeat = %q, want %q", got, cancelledAt)
	}
}

func TestE3eDay7ReminderIdempotentForOwnerRequest(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000603", "Pia", "Pine")
	today := fixedInstant.Format("2006-01-02")
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-10", "2026-10-01", "2026-10-31", today))
	statusReq := e3eSubmitOwnerSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-11", "2026-11-01", "2026-11-30", today))

	clk.Set(fixedInstant.AddDate(0, 0, 7))
	for i := 0; i < 3; i++ {
		result := e3aRunDaily(t, s.svc, "req-e3e-day7-repeat")
		if i == 0 && result.SuspensionRemindersSent != 1 {
			t.Fatalf("first day 7 result = %+v, want one reminder", result)
		}
		if i > 0 && result.SuspensionRemindersSent != 0 {
			t.Fatalf("repeat day 7 result = %+v, want no reminder", result)
		}
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder); got != 1 {
		t.Fatalf("day 7 reminder notices = %d, want 1", got)
	}
	periods := e3eOutboxNotice(t, s, statusReq.Reference, outbox.ActionSuspensionReminder, "outstanding_periods")
	if periods != "[\"vat-2026-10:2026-10-01/2026-10-31\"]" {
		t.Fatalf("reminder outstanding periods = %s, want only the captured prerequisite", periods)
	}
}

func TestE3eAllPrerequisitesFiledIgnoresLaterPeriodAndDoesNotCancel(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000604", "Quin", "Quest")
	today := fixedInstant.Format("2006-01-02")
	prerequisite := e3aReturn("vat-2026-10", "2026-10-01", "2026-10-31", today)
	sim.SeedReturn(app.TaxpayerRef, "vat", prerequisite)
	statusReq := e3eSubmitOwnerSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-11", "2026-11-01", "2026-11-30", today))
	sim.MarkFiled(app.TaxpayerRef, "vat", "vat-2026-10")

	clk.Set(fixedInstant.AddDate(0, 0, 15))
	for i := 0; i < 2; i++ {
		result := e3aRunDaily(t, s.svc, "req-e3e-satisfied")
		if result.SuspensionCancellations != 0 {
			t.Fatalf("satisfied day 15 result = %+v, want no cancellation", result)
		}
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionCancelled); got != 0 {
		t.Fatalf("cancellation notices with only later period unfiled = %d, want 0", got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state || ':' || monitor_state FROM type_registration_status_request WHERE reference = $1`,
		statusReq.Reference); got != TypeStatusRequestPending+":"+MonitorStateSatisfied {
		t.Fatalf("satisfied request state = %q, want pending:satisfied", got)
	}
}

func TestE3eRepeatedOwnerSubmissionPreparesOnceAndRejectsPendingDuplicate(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000605", "Raki", "River")
	today := fixedInstant.Format("2006-01-02")
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-10", "2026-10-01", "2026-10-31", "2026-11-20"))
	sim.SeedMissingReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-11", "2026-11-01", "2026-11-30", today))
	first := e3eSubmitOwnerSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)
	if len(sim.PreparedReturns()) != 1 || len(first.OutstandingReturns) != 2 {
		t.Fatalf("first submission prepared=%d prerequisites=%d, want 1 and 2",
			len(sim.PreparedReturns()), len(first.OutstandingReturns))
	}

	repeat := s.request(t, tokenOwner, http.MethodPost, typeStatusRequestsPath(app.Taxpayer.TIN, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "duplicate",
			map[string]any{"event_date": today}), "")
	assertStatus(t, repeat, http.StatusConflict)
	if len(sim.PreparedReturns()) != 1 {
		t.Fatalf("prepared returns after pending duplicate = %d, want 1", len(sim.PreparedReturns()))
	}

	clk.Set(fixedInstant.AddDate(0, 0, 15))
	e3aRunDaily(t, s.svc, "req-e3e-cancel-for-resubmit")
	fresh := e3eSubmitOwnerSuspension(t, s, app.Taxpayer.TIN, vat.Reference, suspensionToday(clk.Now()))
	if fresh.Reference == first.Reference || len(fresh.OutstandingReturns) != 2 {
		t.Fatalf("fresh submission = %+v, want new request with both prerequisites", fresh)
	}
	if len(sim.PreparedReturns()) != 1 {
		t.Fatalf("prepared returns after fresh submission = %d, want 1", len(sim.PreparedReturns()))
	}
}

func TestE3eFilingPreparationBoundariesAndErrorBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var nilSvc Service
	if err := nilSvc.prepareMissingReturns(ctx, "tax", "tin", "vat", "2026-12-15"); err != nil {
		t.Fatalf("nil filing preparation error = %v, want nil", err)
	}
	failingSvc := &Service{filing: e3aFailingFiling{err: errors.New("filing unavailable")}}
	if err := failingSvc.prepareMissingReturns(ctx, "tax", "tin", "vat", "2026-12-15"); err == nil {
		t.Fatal("failing filing preparation = nil error, want error")
	}

	sim := NewLocalFilingSimulation()
	if _, err := sim.PrepareReturns(ctx, FilingQuery{Through: "bad-day"}); err == nil {
		t.Fatal("prepare invalid through date = nil error, want error")
	}
	sim.SeedMissingReturn("bad", "vat", e3aReturn("bad", "", "", "bad-day"))
	if _, err := sim.PrepareReturns(ctx, FilingQuery{Taxpayer: "bad", TaxType: "vat", Through: "2026-12-15"}); err == nil {
		t.Fatal("prepare invalid missing due date = nil error, want error")
	}

	existing := OutstandingReturn{PeriodStart: "2026-10-01", PeriodEnd: "2026-10-31", DueDate: "2026-11-20"}
	sim.SeedReturn("tax", "vat", existing)
	sim.SeedMissingReturn("tax", "vat", existing)
	onBoundary := e3aReturn("m-on", "2026-11-01", "2026-11-30", "2026-12-15")
	afterBoundary := e3aReturn("m-after", "2026-12-01", "2026-12-31", "2026-12-16")
	sim.SeedMissingReturn("tax", "vat", onBoundary)
	sim.SeedMissingReturn("tax", "vat", afterBoundary)
	prepared, err := sim.PrepareReturns(ctx, FilingQuery{Taxpayer: "tax", TaxType: "vat", Through: "2026-12-15"})
	if err != nil || len(prepared) != 1 || prepared[0].Obligation != "m-on" {
		t.Fatalf("boundary preparation = %+v, %v; want only m-on", prepared, err)
	}
	again, err := sim.PrepareReturns(ctx, FilingQuery{Taxpayer: "tax", TaxType: "vat", Through: "2026-12-15"})
	if err != nil || len(again) != 0 || len(sim.PreparedReturns()) != 1 {
		t.Fatalf("repeated boundary preparation = %+v, %v prepared=%d", again, err, len(sim.PreparedReturns()))
	}
	nextDay, err := sim.PrepareReturns(ctx, FilingQuery{Taxpayer: "tax", TaxType: "vat", Through: "2026-12-16"})
	if err != nil || len(nextDay) != 1 || nextDay[0].Obligation != "m-after" {
		t.Fatalf("next day preparation = %+v, %v; want m-after", nextDay, err)
	}
	sim.MarkFiled("tax", "vat", "m-on")
	if filed := sim.FiledReturns("tax", "vat"); len(filed) != 1 || filed[0].Obligation != "m-on" {
		t.Fatalf("filed returns = %+v, want m-on", filed)
	}
	if remaining := unfiledPrerequisites([]OutstandingReturn{onBoundary}, []OutstandingReturn{afterBoundary}); len(remaining) != 0 {
		t.Fatalf("unfiled prerequisites with only later period = %+v, want empty", remaining)
	}
	if remaining := unfiledPrerequisites([]OutstandingReturn{existing}, []OutstandingReturn{existing}); len(remaining) != 1 {
		t.Fatalf("unfiled prerequisite with fallback period identity = %+v, want one", remaining)
	}
}

func TestE3ePreparationFailureDoesNotPersistRequest(t *testing.T) {
	t.Parallel()
	s := newTestServerWith(t, WithFilingSimulation(e3aFailingFiling{err: errors.New("filing down")}))
	app, vat := e3aActiveVAT(t, s, "000000606", "Sami", "Stone")
	rec := s.request(t, tokenOwner, http.MethodPost, typeStatusRequestsPath(app.Taxpayer.TIN, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "failed preparation",
			map[string]any{"event_date": fixedInstant.Format("2006-01-02")}), "")
	assertStatus(t, rec, http.StatusInternalServerError)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_status_request WHERE registration = $1`, vat.Reference); got != 0 {
		t.Fatalf("persisted status requests after preparation failure = %d, want 0", got)
	}
}
