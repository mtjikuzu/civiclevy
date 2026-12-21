package registration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func e3gRunDaily(t *testing.T, fx *e3bFixture, requestID string) DueWorkResult {
	t.Helper()
	result, err := fx.s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), requestID)
	if err != nil {
		t.Fatalf("daily run %s: %v", requestID, err)
	}
	return result
}

func e3gTaskCount(t *testing.T, fx *e3bFixture, destination, action string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM task_notice WHERE destination = $1 AND action = $2`,
		destination, action)
}

func e3gNoticeCount(t *testing.T, fx *e3bFixture, action, recipient string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'recipient' = $2`,
		outbox.EventType(action), recipient)
}

func e3gOutboxEventID(t *testing.T, fx *e3bFixture, action, recipient string) string {
	t.Helper()
	var eventID string
	if err := fx.s.store.QueryRow(t.Context(),
		`SELECT event_id FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'recipient' = $2
		 ORDER BY id LIMIT 1`, outbox.EventType(action), recipient,
	).Scan(&eventID); err != nil {
		t.Fatalf("load outbox event id for %s: %v", action, err)
	}
	return eventID
}

func restartedLocalDispatcher(t *testing.T, fx *e3bFixture, clk *mutableClock) *delivery.Dispatcher {
	t.Helper()
	receiver := delivery.NewLocalReceiver(fx.s.store, clk, delivery.WithReceiverName("local"))
	registry := delivery.NewRegistry()
	if err := registry.Register(delivery.Destination{
		ID:            "local",
		Subscriptions: []delivery.Subscription{{EventType: outbox.EventType("*")}},
		Grant:         auth.Principal{Fields: []string{"*"}},
		Sender:        delivery.NewReceiverSender(receiver),
	}); err != nil {
		t.Fatalf("register local delivery destination: %v", err)
	}
	return delivery.NewDispatcher(fx.s.store, clk, delivery.DefaultConfig(), registry)
}

// Given 1 unposted return, when 2 business days pass and the next daily run
// repeats, then the officer has 1 task and the processing manager has 1
// escalation.
func TestE3gGivenUnpostedReturnAfterTwoBusinessDaysOfficerAndManagerEscalations(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000801", "Nia", "North")
	clk := useMutableClock(t, fx.s)
	friday := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	clk.Set(friday)
	fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
		Obligation: "vat-2026-11", TaxType: "vat", UnpostedAt: friday,
	})
	c := e3bOpenCase(t, fx, "daily return escalation")

	e3gRunDaily(t, fx, "req-e3g-officer-first")
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationReturnOfficer, SuspensionTaskActionPostReturn); got != 1 {
		t.Fatalf("return officer tasks after first detection = %d, want 1", got)
	}
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationManager, SuspensionTaskActionReturnEscalation); got != 0 {
		t.Fatalf("manager escalation tasks before 2 business days = %d, want 0", got)
	}
	if got := e3gNoticeCount(t, fx, outbox.ActionSuspensionReturnOfficer, SuspensionRecipientReturnOfficer); got != 1 {
		t.Fatalf("return officer notices = %d, want 1", got)
	}

	// Friday + 2 business days crosses the weekend and lands on Tuesday.
	clk.Set(friday.AddDate(0, 0, 4).Add(time.Second))
	e3gRunDaily(t, fx, "req-e3g-manager-after-two-business-days")
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationReturnOfficer, SuspensionTaskActionPostReturn); got != 1 {
		t.Fatalf("return officer tasks after escalation run = %d, want 1", got)
	}
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationManager, SuspensionTaskActionReturnEscalation); got != 1 {
		t.Fatalf("processing manager escalation tasks = %d, want 1", got)
	}
	if got := e3gNoticeCount(t, fx, outbox.ActionSuspensionReturnEscalated, SuspensionRecipientProcessingManager); got != 1 {
		t.Fatalf("processing manager escalations = %d, want 1", got)
	}
	if got := e3bCaseState(t, fx, c.Reference); !IsPendingSuspensionCaseState(got) {
		t.Fatalf("case state = %q, want pending blocking state", got)
	}
}

// Given 1 unpaid debit, when day 30 arrives after the payment notice, then
// Enforcement receives 1 task and suspension remains blocked.
func TestE3gGivenUnpaidDebitDay30EnforcementAndSuspensionBlocked(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000802", "Omar", "Oak")
	clk := useMutableClock(t, fx.s)
	noticeDay := fixedInstant
	fx.balances.SeedBalance(TaxTypeBalance{
		TaxType: "vat", Amount: "150.00", Kind: BalanceKindDebit,
		Unpaid: true, PaymentNoticeDate: noticeDay.Format("2006-01-02"),
	})
	c := e3bOpenCase(t, fx, "unpaid debit day 30")

	e3gRunDaily(t, fx, "req-e3g-debit-day-0")
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationEnforcement, SuspensionTaskActionEnforcement); got != 0 {
		t.Fatalf("enforcement tasks before day 30 = %d, want 0", got)
	}
	if got := e3gNoticeCount(t, fx, outbox.ActionSuspensionPaymentNotice, "principal-owner"); got != 1 {
		t.Fatalf("owner debit notices = %d, want 1", got)
	}

	clk.Set(noticeDay.AddDate(0, 0, 30))
	e3gRunDaily(t, fx, "req-e3g-debit-day-30")
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationEnforcement, SuspensionTaskActionEnforcement); got != 1 {
		t.Fatalf("enforcement tasks on day 30 = %d, want 1", got)
	}
	if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateBlocked {
		t.Fatalf("case state on day 30 = %q, want blocked", got)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("tax type state = %q, want active (suspension blocked)", got)
	}
	if err := fx.s.svc.AuthorizeTaxTypeOperation(t.Context(), fx.vat.Reference, TaxTypeOperationMaintenance); err == nil {
		t.Fatal("maintenance while suspension blocked = nil error, want SuspensionLockedError")
	} else {
		var locked *SuspensionLockedError
		if !errors.As(err, &locked) {
			t.Fatalf("maintenance error = %v, want SuspensionLockedError", err)
		}
	}
	_, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e3g-approve-day-30",
		c.Reference, SuspensionCaseDecisionRequest{})
	var blocked *SuspensionBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("approval on day 30 = %v, want SuspensionBlockedError", err)
	}

	e3gRunDaily(t, fx, "req-e3g-debit-day-30-repeat")
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationEnforcement, SuspensionTaskActionEnforcement); got != 1 {
		t.Fatalf("enforcement tasks after repeated day-30 run = %d, want 1", got)
	}
	if got := e3gNoticeCount(t, fx, outbox.ActionSuspensionPaymentNotice, "principal-owner"); got != 1 {
		t.Fatalf("owner debit notices after repeat = %d, want 1", got)
	}
}

func TestE3gDailyRunIdempotentTasksAndEscalations(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000803", "Pia", "Pine")
	clk := useMutableClock(t, fx.s)
	start := fixedInstant
	clk.Set(start)
	fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
		Obligation: "vat-2026-10", TaxType: "vat", UnpostedAt: start,
	})
	e3bOpenCase(t, fx, "idempotent escalation runs")

	for i := 0; i < 2; i++ {
		e3gRunDaily(t, fx, "req-e3g-repeat-day-0")
	}
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationReturnOfficer, SuspensionTaskActionPostReturn); got != 1 {
		t.Fatalf("officer tasks after repeated same-day runs = %d, want 1", got)
	}
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationManager, SuspensionTaskActionReturnEscalation); got != 0 {
		t.Fatalf("manager tasks same day before threshold = %d, want 0", got)
	}

	clk.Set(start.AddDate(0, 0, 2).Add(time.Second))
	for i := 0; i < 2; i++ {
		e3gRunDaily(t, fx, "req-e3g-repeat-after-threshold")
	}
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationReturnOfficer, SuspensionTaskActionPostReturn); got != 1 {
		t.Fatalf("officer tasks after escalation runs = %d, want 1", got)
	}
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationManager, SuspensionTaskActionReturnEscalation); got != 1 {
		t.Fatalf("manager tasks after repeated escalated runs = %d, want 1", got)
	}
	if got := e3gNoticeCount(t, fx, outbox.ActionSuspensionReturnEscalated, SuspensionRecipientProcessingManager); got != 1 {
		t.Fatalf("manager escalations after repeated runs = %d, want 1", got)
	}
	if got := e3gNoticeCount(t, fx, outbox.ActionSuspensionReturnOfficer, SuspensionRecipientReturnOfficer); got != 1 {
		t.Fatalf("officer notices after repeated runs = %d, want 1", got)
	}
}

func TestE3gReturnUnderTwoBusinessDaysAndWeekendNotEscalated(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000804", "Quinn", "Quest")
	clk := useMutableClock(t, fx.s)
	friday := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	clk.Set(friday)
	fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
		Obligation: "vat-2026-09", TaxType: "vat", UnpostedAt: friday,
	})
	e3bOpenCase(t, fx, "weekend business-day boundary")
	e3gRunDaily(t, fx, "req-e3g-friday")

	for _, at := range []time.Time{
		friday.AddDate(0, 0, 2), // Sunday: 2 calendar days, 0 business days
		friday.AddDate(0, 0, 3), // Monday: 1 business day
		friday.AddDate(0, 0, 4), // Tuesday noon: exactly 2 business days
	} {
		clk.Set(at)
		e3gRunDaily(t, fx, "req-e3g-under-threshold")
		if got := e3gTaskCount(t, fx, SuspensionTaskDestinationManager, SuspensionTaskActionReturnEscalation); got != 0 {
			t.Fatalf("manager tasks at %s = %d, want 0", at.Format(time.RFC3339), got)
		}
		if got := e3gNoticeCount(t, fx, outbox.ActionSuspensionReturnEscalated, SuspensionRecipientProcessingManager); got != 0 {
			t.Fatalf("manager notices at %s = %d, want 0", at.Format(time.RFC3339), got)
		}
	}

	clk.Set(friday.AddDate(0, 0, 4).Add(time.Second))
	e3gRunDaily(t, fx, "req-e3g-beyond-threshold")
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationManager, SuspensionTaskActionReturnEscalation); got != 1 {
		t.Fatalf("manager tasks after 2 business days = %d, want 1", got)
	}
}

func TestE3gAlreadyPostedReturnNoOfficerTaskOrEscalation(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000805", "Rami", "River")
	clk := useMutableClock(t, fx.s)
	fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
		Obligation: "vat-2026-08", TaxType: "vat",
		UnpostedAt: fixedInstant.AddDate(0, 0, -10),
	})
	fx.filing.MarkPosted(fx.app.TaxpayerRef, "vat", "vat-2026-08")
	c := e3bOpenCase(t, fx, "already posted return")

	clk.Set(fixedInstant)
	e3gRunDaily(t, fx, "req-e3g-posted")
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationReturnOfficer, SuspensionTaskActionPostReturn); got != 0 {
		t.Fatalf("officer tasks for posted return = %d, want 0", got)
	}
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationManager, SuspensionTaskActionReturnEscalation); got != 0 {
		t.Fatalf("manager tasks for posted return = %d, want 0", got)
	}
	if got := e3gNoticeCount(t, fx, outbox.ActionSuspensionReturnOfficer, SuspensionRecipientReturnOfficer); got != 0 {
		t.Fatalf("officer notices for posted return = %d, want 0", got)
	}
	if got := e3gNoticeCount(t, fx, outbox.ActionSuspensionReturnEscalated, SuspensionRecipientProcessingManager); got != 0 {
		t.Fatalf("manager escalations for posted return = %d, want 0", got)
	}
	if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateCleared {
		t.Fatalf("case state with posted return = %q, want cleared", got)
	}
}

func TestE3gPaidDebitPastDay30NoEnforcementTask(t *testing.T) {
	t.Parallel()
	t.Run("paid from start", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000806", "Sami", "Stone")
		clk := useMutableClock(t, fx.s)
		clk.Set(fixedInstant)
		fx.balances.SeedBalance(TaxTypeBalance{
			TaxType: "vat", Amount: "90.00", Kind: BalanceKindDebit,
			Unpaid: false, PaymentNoticeDate: fixedInstant.AddDate(0, 0, -30).Format("2006-01-02"),
		})
		c := e3bOpenCase(t, fx, "paid debit past day 30")
		e3gRunDaily(t, fx, "req-e3g-paid-debit")
		if got := e3gTaskCount(t, fx, SuspensionTaskDestinationEnforcement, SuspensionTaskActionEnforcement); got != 0 {
			t.Fatalf("enforcement tasks for paid debit = %d, want 0", got)
		}
		if got := e3gNoticeCount(t, fx, outbox.ActionSuspensionPaymentNotice, "principal-owner"); got != 0 {
			t.Fatalf("owner debit notices for paid debit = %d, want 0", got)
		}
		if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateCleared {
			t.Fatalf("case state for paid debit = %q, want cleared", got)
		}
	})
	t.Run("settled after day 30", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000807", "Tara", "Tango")
		clk := useMutableClock(t, fx.s)
		notice := fixedInstant
		fx.balances.SeedBalance(TaxTypeBalance{
			TaxType: "vat", Amount: "90.00", Kind: BalanceKindDebit,
			Unpaid: true, PaymentNoticeDate: notice.Format("2006-01-02"),
		})
		e3bOpenCase(t, fx, "debit settled after day 30")
		clk.Set(notice.AddDate(0, 0, 30))
		e3gRunDaily(t, fx, "req-e3g-settle-day-30")
		if got := e3gTaskCount(t, fx, SuspensionTaskDestinationEnforcement, SuspensionTaskActionEnforcement); got != 1 {
			t.Fatalf("enforcement tasks on day 30 = %d, want 1", got)
		}
		fx.balances.SeedBalance(TaxTypeBalance{
			TaxType: "vat", Amount: "90.00", Kind: BalanceKindDebit,
			Unpaid: false, PaymentNoticeDate: notice.Format("2006-01-02"),
		})
		clk.Set(notice.AddDate(0, 0, 31))
		e3gRunDaily(t, fx, "req-e3g-settled-day-31")
		if got := e3gTaskCount(t, fx, SuspensionTaskDestinationEnforcement, SuspensionTaskActionEnforcement); got != 1 {
			t.Fatalf("enforcement tasks after settlement = %d, want 1", got)
		}
	})
}

func TestE3gPendingAuditAndEnforcementCasesRecheckedOnDailyRun(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000810", "Wade", "Whiskey")
	clk := useMutableClock(t, fx.s)
	clk.Set(fixedInstant)
	fx.open.SeedOpenCase(OpenCase{
		Reference: "audit-7001", TaxType: "vat", Kind: "audit", State: "open",
	})
	fx.open.SeedOpenCase(OpenCase{
		Reference: "enforcement-7002", TaxType: "vat", Kind: "enforcement", State: "open",
	})
	c := e3bOpenCase(t, fx, "pending audit and enforcement cases")

	e3gRunDaily(t, fx, "req-e3g-open-cases-blocked")
	if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateBlocked {
		t.Fatalf("case state with open cases = %q, want blocked", got)
	}
	stored := e3cCaseReviewFlag(t, fx, c.Reference)
	check := e3bFindCheck(t, stored.Checks, SuspensionCheckOpenCases)
	if check.Outcome != SuspensionCheckFailed {
		t.Fatalf("open cases check = %+v, want failed", check)
	}

	fx.open.CloseOpenCase("vat", "audit-7001")
	fx.open.CloseOpenCase("vat", "enforcement-7002")
	e3gRunDaily(t, fx, "req-e3g-open-cases-closed")
	if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateCleared {
		t.Fatalf("case state after open cases closed = %q, want cleared", got)
	}
}

func TestE3gDurableDeliverySurvivesRestart(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000808", "Uma", "Union")
	clk := useMutableClock(t, fx.s)
	start := fixedInstant
	clk.Set(start)
	fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
		Obligation: "vat-2026-07", TaxType: "vat", UnpostedAt: start,
	})
	e3bOpenCase(t, fx, "durable escalation delivery")
	e3gRunDaily(t, fx, "req-e3g-durable-day-0")
	clk.Set(start.AddDate(0, 0, 2).Add(time.Second))
	e3gRunDaily(t, fx, "req-e3g-durable-day-2")

	eventID := e3gOutboxEventID(t, fx, outbox.ActionSuspensionReturnEscalated, SuspensionRecipientProcessingManager)
	dispatcher := restartedLocalDispatcher(t, fx, clk)
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue after restart: %v", err)
	}
	if result.Acknowledged == 0 {
		t.Fatalf("delivered events = %d, want at least 1", result.Acknowledged)
	}
	record, found, err := dispatcher.Delivery(t.Context(), "local", eventID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("durable escalation delivery = %+v found=%v err=%v", record, found, err)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM receiver_applied_change WHERE receiver = 'local' AND event_id = $1`,
		eventID); got != 1 {
		t.Fatalf("receiver applied changes = %d, want 1", got)
	}
}

func TestE3gEnforcementTaskEventDeliveredDurablyAfterRestart(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000809", "Vito", "Vine")
	clk := useMutableClock(t, fx.s)
	notice := fixedInstant
	clk.Set(notice)
	fx.balances.SeedBalance(TaxTypeBalance{
		TaxType: "vat", Amount: "120.00", Kind: BalanceKindDebit,
		Unpaid: true, PaymentNoticeDate: notice.Format("2006-01-02"),
	})
	e3bOpenCase(t, fx, "durable enforcement task")
	clk.Set(notice.AddDate(0, 0, 30))
	e3gRunDaily(t, fx, "req-e3g-durable-enforcement")

	var delivered []outbox.Event
	receiver := delivery.NewLocalReceiver(fx.s.store, clk, delivery.WithReceiverName("local"))
	registry := delivery.NewRegistry()
	if err := registry.Register(delivery.Destination{
		ID:            "local",
		Subscriptions: []delivery.Subscription{{EventType: outbox.EventType("*")}},
		Grant:         auth.Principal{Fields: []string{"*"}},
		Sender:        delivery.NewReceiverSender(receiver),
	}); err != nil {
		t.Fatalf("register local destination: %v", err)
	}
	if err := registry.Register(delivery.Destination{
		ID:            outbox.TaskDestinationEnforcement,
		Subscriptions: []delivery.Subscription{{EventType: outbox.TaskEventType, Destination: outbox.TaskDestinationEnforcement}},
		Grant:         auth.Principal{Fields: []string{"*"}},
		Sender: delivery.SenderFunc(func(_ context.Context, _ string, event outbox.Event) error {
			delivered = append(delivered, event)
			return nil
		}),
	}); err != nil {
		t.Fatalf("register enforcement destination: %v", err)
	}
	dispatcher := delivery.NewDispatcher(fx.s.store, clk, delivery.DefaultConfig(), registry)
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if len(delivered) != 1 {
		t.Fatalf("delivered enforcement task events = %d, want 1", len(delivered))
	}
	task, err := outbox.ReadTaskEvent(delivered[0])
	if err != nil {
		t.Fatalf("read delivered task event: %v", err)
	}
	if task.Destination != outbox.TaskDestinationEnforcement || task.Payload.Action != SuspensionTaskActionEnforcement {
		t.Fatalf("delivered task = %+v, want enforcement task", task)
	}
	record, found, err := dispatcher.Delivery(t.Context(), outbox.TaskDestinationEnforcement, delivered[0].ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("enforcement task delivery = %+v found=%v err=%v", record, found, err)
	}
}
