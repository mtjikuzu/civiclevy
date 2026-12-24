package registration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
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
	sim := newFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	app, vat := e3aActiveVAT(t, s, "000000501", "Nina", "North")
	today := fixedInstant.Format("2006-01-02")
	day := func(offset int) string { return fixedInstant.AddDate(0, 0, offset).Format("2006-01-02") }
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-10", "2026-10-01", "2026-10-31", "2026-11-20"))
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-11", "2026-11-01", "2026-11-30", today))

	statusReq := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)
	r3aAssertProposedRequestFields(t, statusReq, day(7), day(15))
	r3aAssertOwnerSeesOutstanding(t, s, app.Taxpayer.TIN, vat.Reference)
	r3aAssertPendingReservationAndNoNotices(t, s, app.Taxpayer.TIN, vat.Reference, statusReq.Reference, today)
}

func r3aAssertProposedRequestFields(t *testing.T, statusReq TypeStatusRequest, reminderDue, cancelDue string) {
	t.Helper()
	if len(statusReq.OutstandingReturns) != 2 {
		t.Fatalf("outstanding returns = %+v, want both periods", statusReq.OutstandingReturns)
	}
	if statusReq.OutstandingReturns[0].Obligation != "vat-2026-10" ||
		statusReq.OutstandingReturns[1].Obligation != "vat-2026-11" {
		t.Fatalf("outstanding periods = %+v, want ordered October then November", statusReq.OutstandingReturns)
	}
	if statusReq.ReminderDueDate != reminderDue || statusReq.CancelDueDate != cancelDue {
		t.Fatalf("timer dates = reminder %q cancel %q, want %q and %q",
			statusReq.ReminderDueDate, statusReq.CancelDueDate, reminderDue, cancelDue)
	}
	if statusReq.AcknowledgedAt == nil || !statusReq.AcknowledgedAt.Equal(fixedInstant) {
		t.Fatalf("acknowledged_at = %v, want %v", statusReq.AcknowledgedAt, fixedInstant)
	}
	if statusReq.MonitorState != MonitorStateMonitoring {
		t.Fatalf("monitor state = %q, want %q", statusReq.MonitorState, MonitorStateMonitoring)
	}
}

func r3aAssertOwnerSeesOutstanding(t *testing.T, s *testServer, tin, vatRef string) {
	t.Helper()
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vatRef); got != TypeRegistrationStateActive {
		t.Fatalf("registration type state after proposal = %q, want active", got)
	}

	list := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/tax-types", "", ""))
	var ownerSeen *TypeStatusRequest
	for i := range list {
		if list[i].Reference == vatRef && len(list[i].StatusRequests) == 1 {
			ownerSeen = &list[i].StatusRequests[0]
		}
	}
	if ownerSeen == nil || len(ownerSeen.OutstandingReturns) != 2 ||
		ownerSeen.OutstandingReturns[0].PeriodStart != "2026-10-01" ||
		ownerSeen.OutstandingReturns[1].PeriodEnd != "2026-11-30" {
		t.Fatalf("owner-visible request = %+v, want both outstanding periods", ownerSeen)
	}
}

func r3aAssertPendingReservationAndNoNotices(t *testing.T, s *testServer, tin, vatRef, requestRef, today string) {
	t.Helper()
	// The pending request holds the existing one-pending reservation on the target.
	conflict := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, vatRef),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "concurrent suspension", map[string]any{"event_date": today}), "")
	assertStatus(t, conflict, http.StatusConflict)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_status_request WHERE registration = $1 AND decision_state = 'pending'`,
		vatRef); got != 1 {
		t.Fatalf("pending reservations on target = %d, want 1", got)
	}
	if got := e3aOutboxNoticeCount(t, s, requestRef, outbox.ActionSuspensionReminder) +
		e3aOutboxNoticeCount(t, s, requestRef, outbox.ActionSuspensionCancelled); got != 0 {
		t.Fatalf("notices before timers = %d, want 0", got)
	}
}

func TestE3aCase2DailyRunsDay7And15SendOneReminderAndOneCancellation(t *testing.T) {
	t.Parallel()
	sim := newFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000502", "Omar", "Oak")
	today := fixedInstant.Format("2006-01-02")
	day := func(offset int) time.Time { return fixedInstant.AddDate(0, 0, offset) }
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-11", "2026-11-01", "2026-11-30", today))

	statusReq := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)

	e3aAssertEarlyDailyRunsEmitNoNotices(t, s, clk, day(6), statusReq.Reference)
	e3aAssertDay7DailyRunsEmitOneReminder(t, s, clk, day(7), statusReq.Reference)
	e3aAssertDay15DailyRunsEmitOneCancellation(t, s, clk, day(15), statusReq.Reference, vat.Reference)
	e3aAssertFreshSuspensionAfterCancellation(t, s, app.Taxpayer.TIN, vat.Reference, day(15), statusReq.Reference)
}

// e3aAssertEarlyDailyRunsEmitNoNotices covers repeated runs before day 7 not
// emitting a reminder.
func e3aAssertEarlyDailyRunsEmitNoNotices(t *testing.T, s *testServer, clk *mutableClock, at time.Time, requestRef string) {
	t.Helper()
	clk.Set(at)
	for i := 0; i < 3; i++ {
		result := e3aRunDaily(t, s.svc, fmt.Sprintf("req-e3a-early-%d", i))
		if result.SuspensionRemindersSent != 0 || result.SuspensionCancellations != 0 {
			t.Fatalf("early daily run %d = %+v, want no suspension notices", i, result)
		}
	}
	if got := e3aOutboxNoticeCount(t, s, requestRef, outbox.ActionSuspensionReminder); got != 0 {
		t.Fatalf("early reminder notices = %d, want 0", got)
	}
}

// e3aAssertDay7DailyRunsEmitOneReminder covers repeated runs on day 7 emitting
// exactly one reminder.
func e3aAssertDay7DailyRunsEmitOneReminder(t *testing.T, s *testServer, clk *mutableClock, at time.Time, requestRef string) {
	t.Helper()
	clk.Set(at)
	for i := 0; i < 3; i++ {
		result := e3aRunDaily(t, s.svc, fmt.Sprintf("req-e3a-day7-%d", i))
		if i == 0 && result.SuspensionRemindersSent != 1 {
			t.Fatalf("first day 7 result = %+v, want 1 reminder", result)
		}
		if i > 0 && result.SuspensionRemindersSent != 0 {
			t.Fatalf("repeat day 7 result %d = %+v, want no reminder", i, result)
		}
	}
	if got := e3aOutboxNoticeCount(t, s, requestRef, outbox.ActionSuspensionReminder); got != 1 {
		t.Fatalf("day 7 reminder notices = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT monitor_state FROM type_registration_status_request WHERE reference = $1`, requestRef); got != MonitorStateReminded {
		t.Fatalf("monitor state after day 7 = %q, want reminded", got)
	}
	if got := scalarString(t, s.store,
		`SELECT COALESCE(to_char(reminder_sent_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), '') FROM type_registration_status_request WHERE reference = $1`,
		requestRef); got != at.In(time.UTC).Format(time.RFC3339) {
		t.Fatalf("reminder sent at = %q, want %s", got, at.In(time.UTC).Format(time.RFC3339))
	}
}

// e3aAssertDay15DailyRunsEmitOneCancellation covers repeated runs on day 15
// emitting exactly one cancellation and closing the request while leaving the
// registration type Active.
func e3aAssertDay15DailyRunsEmitOneCancellation(t *testing.T, s *testServer, clk *mutableClock, at time.Time, requestRef, registrationRef string) {
	t.Helper()
	clk.Set(at)
	for i := 0; i < 3; i++ {
		result := e3aRunDaily(t, s.svc, fmt.Sprintf("req-e3a-day15-%d", i))
		if i == 0 && result.SuspensionCancellations != 1 {
			t.Fatalf("first day 15 result = %+v, want 1 cancellation", result)
		}
		if i > 0 && result.SuspensionCancellations != 0 {
			t.Fatalf("repeat day 15 result %d = %+v, want no cancellation", i, result)
		}
	}
	if got := e3aOutboxNoticeCount(t, s, requestRef, outbox.ActionSuspensionReminder); got != 1 {
		t.Fatalf("total reminder notices = %d, want 1", got)
	}
	if got := e3aOutboxNoticeCount(t, s, requestRef, outbox.ActionSuspensionCancelled); got != 1 {
		t.Fatalf("total cancellation notices = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`, requestRef); got != TypeStatusRequestCancelled {
		t.Fatalf("request decision state after day 15 = %q, want cancelled", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, registrationRef); got != TypeRegistrationStateActive {
		t.Fatalf("registration type state after cancellation = %q, want active", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, registrationRef, ActionTypeRegistrationSuspended); got != 0 {
		t.Fatalf("suspension history rows after cancellation = %d, want 0", got)
	}
}

// e3aAssertFreshSuspensionAfterCancellation checks that closing the request
// releases the pending reservation so a fresh request can be made against the
// still-active type.
func e3aAssertFreshSuspensionAfterCancellation(t *testing.T, s *testServer, tin, registrationRef string, at time.Time, previousRequestRef string) {
	t.Helper()
	fresh := e3aProposeSuspension(t, s, tin, registrationRef, at.Format("2006-01-02"))
	if fresh.Reference == previousRequestRef || fresh.DecisionState != TypeStatusRequestPending {
		t.Fatalf("fresh suspension request after cancellation = %+v", fresh)
	}
}

func TestE3aDueDateBoundaryIsInclusiveThroughProposedDate(t *testing.T) {
	t.Parallel()
	sim := newFilingSimulation()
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
	sim := newFilingSimulation()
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
	sim := newFilingSimulation()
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
	sim := newFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000506", "Sami", "Stone")
	today := fixedInstant.Format("2006-01-02")
	day := func(offset int) time.Time { return fixedInstant.AddDate(0, 0, offset) }
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-concurrent", "2026-11-01", "2026-11-30", today))
	statusReq := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)

	second := NewService(s.store, s.pack, s.dupSvc, testAllocator{svc: s.tinSvc}, s.writer, clk,
		WithFilingSimulation(sim), WithSuspensionFilingPort(newSuspensionFilingAdapter()))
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

type e3aFailingFiling struct {
	err error
}

func (f e3aFailingFiling) PrepareReturns(context.Context, FilingQuery) ([]OutstandingReturn, error) {
	return nil, f.err
}

func (f e3aFailingFiling) OutstandingReturns(context.Context, FilingQuery) ([]OutstandingReturn, error) {
	return nil, f.err
}

type e3aScanner struct {
	returns []byte
}

func (s e3aScanner) Scan(dest ...any) error {
	for i := range dest {
		value := reflect.ValueOf(dest[i])
		if !value.IsValid() || value.Kind() != reflect.Pointer {
			continue
		}
		if i == 13 {
			if target, ok := dest[i].(*[]byte); ok {
				*target = append([]byte(nil), s.returns...)
				continue
			}
		}
		value.Elem().Set(reflect.Zero(value.Type().Elem()))
	}
	return nil
}

func TestE3aFilingSimulationBoundarySortingAndErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sim := newFilingSimulation()
	sim.SeedReturn("tax", "vat", e3aReturn("z", "2026-11-01", "2026-11-30", "2026-12-10"))
	sim.SeedReturn("tax", "vat", e3aReturn("a", "2026-11-01", "2026-11-30", "2026-12-10"))
	sim.SeedReturn("tax", "vat", e3aReturn("b", "2026-10-01", "2026-10-31", "2026-12-10"))
	sim.SeedReturn("tax", "vat", e3aReturn("c", "2026-10-01", "2026-10-20", "2026-12-10"))
	sim.SeedReturn("tax", "vat", e3aReturn("d", "2026-10-01", "2026-10-20", "2026-12-11"))

	items, err := sim.OutstandingReturns(ctx, FilingQuery{Taxpayer: "tax", TaxType: "vat", Through: "2026-12-10"})
	if err != nil {
		t.Fatalf("OutstandingReturns: %v", err)
	}
	wantOrder := []string{"c", "b", "a", "z"}
	if len(items) != len(wantOrder) {
		t.Fatalf("outstanding items = %+v, want %v", items, wantOrder)
	}
	for i, obligation := range wantOrder {
		if items[i].Obligation != obligation {
			t.Fatalf("ordered obligations = %+v, want %v", items, wantOrder)
		}
	}
	sim.MarkFiled("tax", "vat", "a")
	items, err = sim.OutstandingReturns(ctx, FilingQuery{Taxpayer: "tax", TaxType: "vat", Through: "2026-12-10"})
	if err != nil || len(items) != 3 {
		t.Fatalf("filed return still outstanding: %+v, %v", items, err)
	}
	r3aAssertFilingSimulationErrorEdges(t, sim)
}

func r3aAssertFilingSimulationErrorEdges(t *testing.T, sim FilingSimulationFixture) {
	t.Helper()
	ctx := t.Context()
	if _, err := sim.OutstandingReturns(ctx, FilingQuery{Taxpayer: "tax", TaxType: "vat", Through: "bad-day"}); err == nil {
		t.Fatal("invalid through date = nil error, want error")
	}
	sim.SeedReturn("bad", "vat", e3aReturn("bad", "2026-11-01", "2026-11-30", "bad-day"))
	if _, err := sim.OutstandingReturns(ctx, FilingQuery{Taxpayer: "bad", TaxType: "vat", Through: "2026-12-10"}); err == nil {
		t.Fatal("invalid return due date = nil error, want error")
	}
	if _, err := filterOutstandingThrough([]OutstandingReturn{e3aReturn("bad", "", "", "bad-day")}, "2026-12-10"); err == nil {
		t.Fatal("filter invalid due date = nil error, want error")
	}
	if trimmed := trimOutstandingReturns(nil); trimmed == nil || len(trimmed) != 0 {
		t.Fatalf("trim nil returns = %#v, want empty non-nil", trimmed)
	}
	if labels := outstandingPeriodLabels([]OutstandingReturn{{PeriodStart: "a", PeriodEnd: "b"}}); len(labels) != 1 || labels[0] != "a/b" {
		t.Fatalf("period labels without obligation = %v, want [a/b]", labels)
	}
	emptySvc := &Service{}
	if got, err := emptySvc.loadOutstandingReturns(ctx, "tax", "tin", "vat", "2026-12-10"); err != nil || len(got) != 0 {
		t.Fatalf("load with nil filing = %+v, %v; want empty nil error", got, err)
	}
	failingSvc := &Service{filing: e3aFailingFiling{err: errors.New("filing down")}}
	if _, err := failingSvc.loadOutstandingReturns(ctx, "tax", "tin", "vat", "2026-12-10"); err == nil {
		t.Fatal("load with failing filing = nil error, want error")
	}
}

func TestE3aMonitorFallbackHelpersAndStoreEdges(t *testing.T) {
	t.Parallel()
	e3aAssertTimerDefaults(t)
	e3aAssertDateHelpers(t)
	e3aAssertScanOutstandingReturns(t)
	e3aAssertMonitorStoreEdges(t)
}

func e3aAssertTimerDefaults(t *testing.T) {
	t.Helper()
	var svc Service
	if svc.suspensionReminderDays() != 7 || svc.suspensionCancelDays() != 15 {
		t.Fatalf("nil pack timer defaults = %d/%d, want 7/15", svc.suspensionReminderDays(), svc.suspensionCancelDays())
	}
	svc.pack = &countrypack.Pack{}
	if svc.suspensionReminderDays() != 7 || svc.suspensionCancelDays() != 15 {
		t.Fatalf("zero pack timer defaults = %d/%d, want 7/15", svc.suspensionReminderDays(), svc.suspensionCancelDays())
	}
	svc.pack = &countrypack.Pack{Scheduling: countrypack.Scheduling{SuspensionReminderDays: 3, SuspensionCancelDays: 9}}
	if svc.suspensionReminderDays() != 3 || svc.suspensionCancelDays() != 9 {
		t.Fatalf("configured timer days = %d/%d, want 3/9", svc.suspensionReminderDays(), svc.suspensionCancelDays())
	}
}

func e3aAssertDateHelpers(t *testing.T) {
	t.Helper()
	if _, err := addCalendarDays("bad-day", 7); err == nil {
		t.Fatal("bad calendar day = nil error, want error")
	}
	if got := suspensionProposedDate(TypeStatusRequest{EventDate: "2026-12-15"}, "2026-12-20"); got != "2026-12-15" {
		t.Fatalf("proposed date from event date = %q", got)
	}
	if got := suspensionProposedDate(TypeStatusRequest{EventDate: "bad", CreatedAt: fixedInstant}, "2026-12-20"); got != "2026-12-15" {
		t.Fatalf("proposed date from created at = %q", got)
	}
	if got := suspensionProposedDate(TypeStatusRequest{EventDate: "bad"}, "2026-12-20"); got != "2026-12-20" {
		t.Fatalf("proposed date fallback = %q", got)
	}
}

func e3aAssertScanOutstandingReturns(t *testing.T) {
	t.Helper()
	if _, err := scanTypeStatusRequest(e3aScanner{returns: []byte("{")}); err == nil {
		t.Fatal("scan invalid outstanding returns = nil error, want error")
	}
	scanned, err := scanTypeStatusRequest(e3aScanner{returns: []byte("null")})
	if err != nil || scanned.OutstandingReturns == nil || len(scanned.OutstandingReturns) != 0 {
		t.Fatalf("scan null outstanding returns = %+v, %v; want empty non-nil", scanned.OutstandingReturns, err)
	}
}

func e3aAssertMonitorStoreEdges(t *testing.T) {
	t.Helper()
	s := newTestServer(t)
	ctx := t.Context()
	if _, err := loadDueSuspensionMonitorRows(ctx, s.store, "bad-day"); err == nil {
		t.Fatal("load due monitor rows bad day = nil error, want error")
	}
	e3aAssertBadStatusRequestDatesRejected(t, s)
	e3aAssertMonitorBadDayRejected(t, s)
	s.store.Close()
	e3aAssertMonitorClosedStoreErrors(t, s)
}

func e3aAssertBadStatusRequestDatesRejected(t *testing.T, s *testServer) {
	t.Helper()
	ctx := t.Context()
	base := TypeStatusRequest{
		Reference: "status-bad-dates", Registration: "missing", TargetRevision: 1,
		PreviousState: TypeRegistrationStateActive, ProposedState: TypeStatusProposalSuspended,
		Reason: "reason", Maker: "maker", DecisionState: TypeStatusRequestPending,
		CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
	}
	badReminder := base
	badReminder.ReminderDueDate = "bad-day"
	if err := insertTypeStatusRequest(ctx, s.store, badReminder); err == nil {
		t.Fatal("insert bad reminder date = nil error, want error")
	}
	badCancel := base
	badCancel.CancelDueDate = "bad-day"
	if err := insertTypeStatusRequest(ctx, s.store, badCancel); err == nil {
		t.Fatal("insert bad cancel date = nil error, want error")
	}
}

func e3aAssertMonitorBadDayRejected(t *testing.T, s *testServer) {
	t.Helper()
	ctx := t.Context()
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, _, _, err := loadSuspensionMonitorTarget(ctx, tx, &TypeStatusRequest{Registration: "missing"}); err != nil {
			return err
		}
		if err := s.svc.monitorSuspensionRequestTx(ctx, tx,
			suspensionMonitorInput{actor: ScheduledServicePrincipal(), requestID: "req-missing", day: "2026-12-15", now: fixedInstant, result: &DueWorkResult{}},
			&TypeStatusRequest{Registration: "missing"}); err != nil {
			return err
		}
		return s.svc.monitorSuspensionRequestsTx(ctx, tx, ScheduledServicePrincipal(), "req-bad-day",
			"bad-day", fixedInstant, &DueWorkResult{})
	})
	if err == nil {
		t.Fatal("monitor with bad day = nil error, want error")
	}
}

func e3aAssertMonitorClosedStoreErrors(t *testing.T, s *testServer) {
	t.Helper()
	ctx := t.Context()
	if _, err := loadDueSuspensionMonitorRows(ctx, s.store, "2026-12-15"); err == nil {
		t.Fatal("load due monitor rows on closed store = nil error, want error")
	}
	if _, err := markStatusRequestReminded(ctx, s.store, "missing", fixedInstant); err == nil {
		t.Fatal("mark reminded on closed store = nil error, want error")
	}
	if err := closeStatusRequestMonitorSatisfied(ctx, s.store, "missing", fixedInstant); err == nil {
		t.Fatal("close satisfied on closed store = nil error, want error")
	}
	if _, err := cancelStatusRequestMonitor(ctx, s.store, "missing", "actor", "reason", fixedInstant); err == nil {
		t.Fatal("cancel monitor on closed store = nil error, want error")
	}
}

func TestE3aSuspensionFilingFailurePropagates(t *testing.T) {
	t.Parallel()
	today := fixedInstant.Format("2006-01-02")
	failing := e3aFailingFiling{err: errors.New("filing unavailable")}
	s := newTestServerWith(t, WithFilingSimulation(failing))
	app, vat := e3aActiveVAT(t, s, "000000507", "Tami", "Tower")
	rec := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(app.Taxpayer.TIN, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "filing outage", map[string]any{"event_date": today}), "")
	assertStatus(t, rec, http.StatusInternalServerError)

	sim := newFilingSimulation()
	s2 := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s2)
	app2, vat2 := e3aActiveVAT(t, s2, "000000508", "Umi", "Union")
	sim.SeedReturn(app2.TaxpayerRef, "vat", e3aReturn("vat-outage", "2026-11-01", "2026-11-30", today))
	statusReq := e3aProposeSuspension(t, s2, app2.Taxpayer.TIN, vat2.Reference, today)
	s2.svc.filing = failing
	clk.Set(fixedInstant.AddDate(0, 0, 7))
	if _, err := s2.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), "req-e3a-filing-outage"); err == nil {
		t.Fatal("daily run with filing outage = nil error, want error")
	}
	if got := e3aOutboxNoticeCount(t, s2, statusReq.Reference, outbox.ActionSuspensionReminder); got != 0 {
		t.Fatalf("reminder notices after filing outage = %d, want 0", got)
	}
}

func TestE3aSuspensionMonitorFailuresRollbackAndRetry(t *testing.T) {
	t.Parallel()
	sim := newFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000509", "Vito", "Vine")
	today := fixedInstant.Format("2006-01-02")
	day := func(offset int) time.Time { return fixedInstant.AddDate(0, 0, offset) }
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-retry", "2026-11-01", "2026-11-30", today))
	statusReq := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)

	execR7bSQL(t, s, `CREATE FUNCTION fail_e3a_reminder_outbox() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.event_type = 'io.civiclevy.registry.suspension_reminder' THEN RAISE EXCEPTION 'forced reminder outbox failure'; END IF;
		RETURN NEW;
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_e3a_reminder_outbox BEFORE INSERT ON domain_events_outbox
		FOR EACH ROW EXECUTE FUNCTION fail_e3a_reminder_outbox()`)
	clk.Set(day(7))
	if _, err := s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), "req-e3a-reminder-outbox-fail"); err == nil {
		t.Fatal("daily run with failing reminder outbox = nil error, want error")
	}
	dropTrigger(t, s, "fail_e3a_reminder_outbox", "domain_events_outbox")
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder); got != 0 {
		t.Fatalf("reminder notices after failed outbox = %d, want 0", got)
	}

	withTriggerFailure(t, s, "fail_e3a_reminder_history", "history_record", ActionTypeStatusReminderSent, func() {
		if _, err := s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), "req-e3a-reminder-history-fail"); err == nil {
			t.Fatal("daily run with failing reminder history = nil error, want error")
		}
	})
	e3aRunDaily(t, s.svc, "req-e3a-reminder-retry")
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionReminder); got != 1 {
		t.Fatalf("reminder notices after retry = %d, want 1", got)
	}

	clk.Set(day(15))
	execR7bSQL(t, s, `CREATE FUNCTION fail_e3a_cancel_outbox() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.event_type = 'io.civiclevy.registry.suspension_request_cancelled' THEN RAISE EXCEPTION 'forced cancel outbox failure'; END IF;
		RETURN NEW;
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_e3a_cancel_outbox BEFORE INSERT ON domain_events_outbox
		FOR EACH ROW EXECUTE FUNCTION fail_e3a_cancel_outbox()`)
	if _, err := s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), "req-e3a-cancel-outbox-fail"); err == nil {
		t.Fatal("daily run with failing cancel outbox = nil error, want error")
	}
	dropTrigger(t, s, "fail_e3a_cancel_outbox", "domain_events_outbox")

	withTriggerFailure(t, s, "fail_e3a_cancel_history", "history_record", ActionTypeStatusCancelled, func() {
		if _, err := s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), "req-e3a-cancel-history-fail"); err == nil {
			t.Fatal("daily run with failing cancel history = nil error, want error")
		}
	})
	withTriggerFailure(t, s, "fail_e3a_cancel_decision", "type_registration_decision", DecisionStatusCancelled, func() {
		if _, err := s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), "req-e3a-cancel-decision-fail"); err == nil {
			t.Fatal("daily run with failing cancel decision = nil error, want error")
		}
	})
	if got := scalarString(t, s.store, `SELECT decision_state FROM type_registration_status_request WHERE reference = $1`, statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("request state after failed cancellations = %q, want pending", got)
	}
	e3aRunDaily(t, s.svc, "req-e3a-cancel-retry")
	if got := e3aOutboxNoticeCount(t, s, statusReq.Reference, outbox.ActionSuspensionCancelled); got != 1 {
		t.Fatalf("cancellation notices after retry = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("registration type state after retried cancellation = %q, want active", got)
	}
}
