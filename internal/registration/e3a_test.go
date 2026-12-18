package registration

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func e3aReturn(obligation, start, end, due string) OutstandingReturn {
	return OutstandingReturn{Obligation: obligation, PeriodStart: start, PeriodEnd: end, DueDate: due}
}

func e3aOutboxNoticeCount(t *testing.T, s *testServer, requestRef, kind string) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM domain_events_outbox WHERE subject = $1 AND event_type = $2`,
		"type-status-request:"+requestRef, outbox.EventType(kind))
}

func e3aRunDaily(t *testing.T, svc *Service, requestID string) DueWorkResult {
	t.Helper()
	result, err := svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), requestID)
	if err != nil {
		t.Fatalf("daily run %s: %v", requestID, err)
	}
	return result
}

func e3aProposeSuspension(t *testing.T, s *testServer, tin, registrationRef, proposedDate string) TypeStatusRequest {
	t.Helper()
	extra := map[string]any{}
	if proposedDate != "" {
		extra["event_date"] = proposedDate
	}
	rec := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, registrationRef),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "seasonal suspension with open returns", extra), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeTypeStatusRequest(t, rec)
}

func e3aActiveVAT(t *testing.T, s *testServer, number, given, family string) (Application, TypeRegistration) {
	t.Helper()
	app := approveBusiness(t, s, number, given, family, "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, app.Taxpayer.TIN, today, "vat")
	return app, active["vat"]
}

func TestE3aCase1OutstandingReturnsShownAndDay7ReminderScheduled(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	app, vat := e3aActiveVAT(t, s, "000000501", "Nina", "North")
	today := fixedInstant.Format("2006-01-02")
	day := func(offset int) string { return fixedInstant.AddDate(0, 0, offset).Format("2006-01-02") }
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-10", "2026-10-01", "2026-10-31", "2026-11-20"))
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-11", "2026-11-01", "2026-11-30", today))

	statusReq := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)
	if len(statusReq.OutstandingReturns) != 2 {
		t.Fatalf("outstanding returns = %+v, want both periods", statusReq.OutstandingReturns)
	}
	if statusReq.OutstandingReturns[0].Obligation != "vat-2026-10" ||
		statusReq.OutstandingReturns[1].Obligation != "vat-2026-11" {
		t.Fatalf("outstanding periods = %+v, want ordered October then November", statusReq.OutstandingReturns)
	}
	if statusReq.ReminderDueDate != day(7) || statusReq.CancelDueDate != day(15) {
		t.Fatalf("timer dates = reminder %q cancel %q, want %q and %q",
			statusReq.ReminderDueDate, statusReq.CancelDueDate, day(7), day(15))
	}
	if statusReq.AcknowledgedAt == nil || !statusReq.AcknowledgedAt.Equal(fixedInstant) {
		t.Fatalf("acknowledged_at = %v, want %v", statusReq.AcknowledgedAt, fixedInstant)
	}
	if statusReq.MonitorState != MonitorStateMonitoring {
		t.Fatalf("monitor state = %q, want %q", statusReq.MonitorState, MonitorStateMonitoring)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("registration type state after proposal = %q, want active", got)
	}

	list := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+app.Taxpayer.TIN+"/tax-types", "", ""))
	var ownerSeen *TypeStatusRequest
	for i := range list {
		if list[i].Reference == vat.Reference && len(list[i].StatusRequests) == 1 {
			ownerSeen = &list[i].StatusRequests[0]
		}
	}
	if ownerSeen == nil || len(ownerSeen.OutstandingReturns) != 2 ||
		ownerSeen.OutstandingReturns[0].PeriodStart != "2026-10-01" ||
		ownerSeen.OutstandingReturns[1].PeriodEnd != "2026-11-30" {
		t.Fatalf("owner-visible request = %+v, want both outstanding periods", ownerSeen)
	}

	// The pending request holds the existing one-pending reservation on the target.
	conflict := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(app.Taxpayer.TIN, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "concurrent suspension", map[string]any{"event_date": today}), "")
	assertStatus(t, conflict, http.StatusConflict)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_status_request WHERE registration = $1 AND decision_state = 'pending'`,
		vat.Reference); got != 1 {
		t.Fatalf("pending reservations on target = %d, want 1", got)
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder) +
		e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionCancelled); got != 0 {
		t.Fatalf("notices before timers = %d, want 0", got)
	}
}

func TestE3aCase2DailyRunsDay7And15SendOneReminderAndOneCancellation(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000502", "Omar", "Oak")
	today := fixedInstant.Format("2006-01-02")
	day := func(offset int) time.Time { return fixedInstant.AddDate(0, 0, offset) }
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-11", "2026-11-01", "2026-11-30", today))

	statusReq := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)

	// Repeated runs before day 7 do not emit a reminder.
	clk.Set(day(6))
	for i := 0; i < 3; i++ {
		result := e3aRunDaily(t, s.svc, fmt.Sprintf("req-e3a-early-%d", i))
		if result.SuspensionRemindersSent != 0 || result.SuspensionCancellations != 0 {
			t.Fatalf("early daily run %d = %+v, want no suspension notices", i, result)
		}
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder); got != 0 {
		t.Fatalf("early reminder notices = %d, want 0", got)
	}

	// Repeated runs on day 7 emit exactly one reminder.
	clk.Set(day(7))
	for i := 0; i < 3; i++ {
		result := e3aRunDaily(t, s.svc, fmt.Sprintf("req-e3a-day7-%d", i))
		if i == 0 && result.SuspensionRemindersSent != 1 {
			t.Fatalf("first day 7 result = %+v, want 1 reminder", result)
		}
		if i > 0 && result.SuspensionRemindersSent != 0 {
			t.Fatalf("repeat day 7 result %d = %+v, want no reminder", i, result)
		}
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder); got != 1 {
		t.Fatalf("day 7 reminder notices = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT monitor_state FROM type_registration_status_request WHERE reference = $1`, statusReq.Reference); got != MonitorStateReminded {
		t.Fatalf("monitor state after day 7 = %q, want reminded", got)
	}
	if got := scalarString(t, s.store,
		`SELECT COALESCE(to_char(reminder_sent_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), '') FROM type_registration_status_request WHERE reference = $1`,
		statusReq.Reference); got != day(7).UTC().Format(time.RFC3339) {
		t.Fatalf("reminder sent at = %q, want %s", got, day(7).UTC().Format(time.RFC3339))
	}

	// Repeated runs on day 15 emit exactly one cancellation and close the
	// request while leaving the registration type Active.
	clk.Set(day(15))
	for i := 0; i < 3; i++ {
		result := e3aRunDaily(t, s.svc, fmt.Sprintf("req-e3a-day15-%d", i))
		if i == 0 && result.SuspensionCancellations != 1 {
			t.Fatalf("first day 15 result = %+v, want 1 cancellation", result)
		}
		if i > 0 && result.SuspensionCancellations != 0 {
			t.Fatalf("repeat day 15 result %d = %+v, want no cancellation", i, result)
		}
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder); got != 1 {
		t.Fatalf("total reminder notices = %d, want 1", got)
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionCancelled); got != 1 {
		t.Fatalf("total cancellation notices = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`, statusReq.Reference); got != TypeStatusRequestCancelled {
		t.Fatalf("request decision state after day 15 = %q, want cancelled", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("registration type state after cancellation = %q, want active", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, vat.Reference, ActionTypeRegistrationSuspended); got != 0 {
		t.Fatalf("suspension history rows after cancellation = %d, want 0", got)
	}

	// Closing the request releases the pending reservation so a fresh request
	// can be made against the still-active type.
	fresh := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, day(15).Format("2006-01-02"))
	if fresh.Reference == statusReq.Reference || fresh.DecisionState != TypeStatusRequestPending {
		t.Fatalf("fresh suspension request after cancellation = %+v", fresh)
	}
}

func TestE3aDueDateBoundaryIsInclusiveThroughProposedDate(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	app, vat := e3aActiveVAT(t, s, "000000503", "Pia", "Pine")
	today := fixedInstant.Format("2006-01-02")
	nextDay := fixedInstant.AddDate(0, 0, 1).Format("2006-01-02")
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("due-on-boundary", "2026-11-01", "2026-11-30", today))
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("due-after-boundary", "2026-12-01", "2026-12-31", nextDay))

	statusReq := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)
	if len(statusReq.OutstandingReturns) != 1 || statusReq.OutstandingReturns[0].Obligation != "due-on-boundary" {
		t.Fatalf("through-date boundary returns = %+v, want only the return due on %s", statusReq.OutstandingReturns, today)
	}
	if statusReq.OutstandingReturns[0].DueDate != today {
		t.Fatalf("included due date = %q, want %q", statusReq.OutstandingReturns[0].DueDate, today)
	}
}

func TestE3aRepeatedRunsBeforeDay7AndOnDay15AreIdempotent(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000504", "Quin", "Quest")
	today := fixedInstant.Format("2006-01-02")
	day := func(offset int) time.Time { return fixedInstant.AddDate(0, 0, offset) }
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-open", "2026-11-01", "2026-11-30", today))
	statusReq := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)

	for i := 0; i < 4; i++ {
		e3aRunDaily(t, s.svc, fmt.Sprintf("req-e3a-early-repeat-%d", i))
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder); got != 0 {
		t.Fatalf("pre-day-7 reminder count = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_status_request WHERE reference = $1 AND reminder_sent_at IS NULL`,
		statusReq.Reference); got != 1 {
		t.Fatalf("pre-day-7 unsent reminder rows = %d, want 1", got)
	}

	clk.Set(day(7))
	e3aRunDaily(t, s.svc, "req-e3a-day7-idempotent")
	clk.Set(day(15))
	for i := 0; i < 4; i++ {
		e3aRunDaily(t, s.svc, fmt.Sprintf("req-e3a-day15-repeat-%d", i))
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder); got != 1 {
		t.Fatalf("reminder count after day 15 repeats = %d, want 1", got)
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionCancelled); got != 1 {
		t.Fatalf("day 15 repeat cancellation count = %d, want 1", got)
	}
}

func TestE3aAllReturnsSatisfiedBeforeDay15ClosesMonitorWithoutCancellation(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000505", "Rami", "River")
	today := fixedInstant.Format("2006-01-02")
	day := func(offset int) time.Time { return fixedInstant.AddDate(0, 0, offset) }
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-filed-late", "2026-11-01", "2026-11-30", today))
	statusReq := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)

	clk.Set(day(7))
	e3aRunDaily(t, s.svc, "req-e3a-satisfied-day7")
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder); got != 1 {
		t.Fatalf("day 7 reminder count = %d, want 1", got)
	}
	sim.MarkFiled(app.TaxpayerRef, "vat", "vat-filed-late")

	clk.Set(day(15))
	for i := 0; i < 3; i++ {
		result := e3aRunDaily(t, s.svc, fmt.Sprintf("req-e3a-satisfied-day15-%d", i))
		if result.SuspensionCancellations != 0 {
			t.Fatalf("satisfied day 15 result = %+v, want no cancellation", result)
		}
	}
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionCancelled); got != 0 {
		t.Fatalf("satisfied cancellation notices = %d, want 0", got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state || ':' || monitor_state FROM type_registration_status_request WHERE reference = $1`,
		statusReq.Reference); got != TypeStatusRequestPending+":"+MonitorStateSatisfied {
		t.Fatalf("satisfied request state = %q, want pending:satisfied", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_status_request WHERE reference = $1 AND monitor_closed_at IS NOT NULL`,
		statusReq.Reference); got != 1 {
		t.Fatalf("closed satisfied monitor rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("registration type state = %q, want active", got)
	}
}

func TestE3aConcurrentDailyRunsDoNotDuplicateNotifications(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000506", "Sami", "Stone")
	today := fixedInstant.Format("2006-01-02")
	day := func(offset int) time.Time { return fixedInstant.AddDate(0, 0, offset) }
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-concurrent", "2026-11-01", "2026-11-30", today))
	statusReq := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)

	second := NewService(s.store, s.pack, s.dupSvc, testAllocator{svc: s.tinSvc}, s.writer, clk,
		WithFilingSimulation(sim))
	runConcurrent := func(dayOffset int, tag string) {
		clk.Set(day(dayOffset))
		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for i, svc := range []*Service{s.svc, second} {
			wg.Add(1)
			go func(index int, svc *Service) {
				defer wg.Done()
				<-start
				_, err := svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(),
					fmt.Sprintf("req-e3a-concurrent-%s-%d", tag, index))
				errs <- err
			}(i, svc)
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent day %s run error = %v", tag, err)
			}
		}
	}

	runConcurrent(7, "day7")
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder); got != 1 {
		t.Fatalf("concurrent day 7 reminder notices = %d, want 1", got)
	}
	runConcurrent(15, "day15")
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionCancelled); got != 1 {
		t.Fatalf("concurrent day 15 cancellation notices = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("registration type state after concurrent cancellation = %q, want active", got)
	}
}
