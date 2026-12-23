package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

type e4iAccountingReceiver struct {
	mu        sync.Mutex
	inner     delivery.Receiver
	failCalls int
	calls     int
	eventIDs  []string
	keys      []string
}

func (r *e4iAccountingReceiver) Receive(ctx context.Context, destination string, event outbox.Event) error {
	r.mu.Lock()
	r.calls++
	call := r.calls
	failCalls := r.failCalls
	r.eventIDs = append(r.eventIDs, event.ID)
	if task, err := outbox.ReadTaskEvent(event); err == nil {
		r.keys = append(r.keys, task.IdempotencyKey)
	}
	r.mu.Unlock()
	if call <= failCalls {
		return errors.New("accounting temporarily unavailable")
	}
	return r.inner.Receive(ctx, destination, event)
}

func (r *e4iAccountingReceiver) snapshot() (int, []string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, append([]string(nil), r.eventIDs...), append([]string(nil), r.keys...)
}

func e4iDeliveryConfig() delivery.Config {
	return delivery.Config{
		MaxAttempts:   3,
		RetryBase:     30 * time.Second,
		RetryMax:      10 * time.Minute,
		LeaseDuration: 10 * time.Second,
		PollInterval:  5 * time.Millisecond,
	}
}

func e4iAccountingDispatcher(t *testing.T, fx *e4cFixture,
	receiver delivery.Receiver) *delivery.Dispatcher {
	t.Helper()
	registry := delivery.NewRegistry()
	err := registry.Register(delivery.Destination{
		ID: outbox.TaskDestinationAccounting,
		Subscriptions: []delivery.Subscription{{
			EventType:   outbox.RefundClearanceEventType,
			Destination: outbox.TaskDestinationAccounting,
		}},
		Grant:  auth.Principal{Fields: []string{"*"}},
		Sender: delivery.NewReceiverSender(receiver),
	})
	if err != nil {
		t.Fatalf("register accounting destination: %v", err)
	}
	return delivery.NewDispatcher(fx.s.store, fx.clock, e4iDeliveryConfig(), registry)
}

func e4iStoredEvent(t *testing.T, fx *e4cFixture, eventType, caseRef string) outbox.Event {
	t.Helper()
	var raw []byte
	if err := fx.s.store.QueryRow(t.Context(),
		`SELECT envelope FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'case_reference' = $2
		 ORDER BY id LIMIT 1`, eventType, caseRef,
	).Scan(&raw); err != nil {
		t.Fatalf("load %s event for case %s: %v", eventType, caseRef, err)
	}
	var event outbox.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode stored %s event: %v", eventType, err)
	}
	return event
}

func e4iAssertActive(t *testing.T, fx *e4cFixture) {
	t.Helper()
	if got := scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE tin = $1`,
		fx.app.Taxpayer.TIN); got != TaxpayerStatusActive {
		t.Fatalf("taxpayer status = %q, want active", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`,
		outbox.EventType(outbox.ActionDeregistrationNotice)); got != 0 {
		t.Fatalf("deregistration notices before settlement = %d, want 0", got)
	}
}

func r4iAssertOwnerReturnNotice(t *testing.T, fx *e4cFixture, ownerNoticeType, caseRef string) outbox.Event {
	t.Helper()
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'recipient' = $2`,
		ownerNoticeType, "principal-owner"); got != 1 {
		t.Fatalf("owner return notices = %d, want 1", got)
	}
	ownerEvent := e4iStoredEvent(t, fx, ownerNoticeType, caseRef)
	expectedOwnerID := DeregistrationReturnOwnerNoticeEventID(caseRef, "vat-2026-06")
	if ownerEvent.ID != expectedOwnerID {
		t.Fatalf("owner notice event id = %q, want %q", ownerEvent.ID, expectedOwnerID)
	}
	if ownerEvent.Subject != "type-status-request:"+caseRef+":vat-2026-06" ||
		ownerEvent.Data.BasisReference != "vat-2026-06" ||
		ownerEvent.Data.RequestReference != caseRef ||
		ownerEvent.Data.RegistrationReference != fx.vat.Reference ||
		ownerEvent.Data.TaxType != "vat" ||
		len(ownerEvent.Data.OutstandingPeriods) != 1 ||
		ownerEvent.Data.OutstandingPeriods[0] != "vat-2026-06" {
		t.Fatalf("owner return notice event = %+v", ownerEvent)
	}
	return ownerEvent
}

func r4iAssertOfficerTaskAndGateLink(t *testing.T, fx *e4cFixture, caseRef, ownerEventID string) {
	t.Helper()
	officerTasks := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM task_notice WHERE destination = $1 AND action = $2`,
		DeregistrationTaskDestinationReturnOfficer, DeregistrationTaskActionPostReturn)
	if officerTasks != 1 {
		t.Fatalf("return officer tasks = %d, want 1", officerTasks)
	}
	expectedOfficerKey := SuspensionTaskIdempotencyKey(caseRef,
		"deregistration_return:vat:vat-2026-06",
		DeregistrationTaskDestinationReturnOfficer, DeregistrationTaskActionPostReturn)
	if got := scalarString(t, fx.s.store,
		`SELECT idempotency_key FROM task_notice WHERE destination = $1 AND action = $2`,
		DeregistrationTaskDestinationReturnOfficer, DeregistrationTaskActionPostReturn); got != expectedOfficerKey {
		t.Fatalf("officer task idempotency key = %q, want %q", got, expectedOfficerKey)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT case_ref FROM task_notice WHERE destination = $1 AND action = $2`,
		DeregistrationTaskDestinationReturnOfficer, DeregistrationTaskActionPostReturn); got != caseRef {
		t.Fatalf("officer task case = %q, want %q", got, caseRef)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT detail->'returns'->0->>'owner_notice_event_id'
		 FROM deregistration_clearance_gate
		 WHERE case_ref = $1 AND gate_kind = 'unposted_returns'`,
		caseRef); got != ownerEventID {
		t.Fatalf("returns gate owner notice link = %q, want %q", got, ownerEventID)
	}
}

func r4iAssertRerunsKeepSingleNoticeAndTask(t *testing.T, fx *e4cFixture, ownerNoticeType, caseRef, ownerEventID string) {
	t.Helper()
	for i := 0; i < 2; i++ {
		e4cRunDaily(t, fx, "req-e4i-scope1-rerun")
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'recipient' = $2`,
		ownerNoticeType, "principal-owner"); got != 1 {
		t.Fatalf("owner return notices after reruns = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM task_notice WHERE destination = $1 AND action = $2`,
		DeregistrationTaskDestinationReturnOfficer, DeregistrationTaskActionPostReturn); got != 1 {
		t.Fatalf("return officer tasks after reruns = %d, want 1", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT event_id FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'case_reference' = $2`,
		ownerNoticeType, caseRef); got != ownerEventID {
		t.Fatalf("owner notice id after reruns = %q, want %q", got, ownerEventID)
	}
}

// Given 1 unfiled final return, when clearance runs twice, then the owner
// receives exactly 1 notice and the return officer gets exactly 1 linked task.
func TestE4iCase1GivenUnfiledFinalReturnWhenClearanceRunsTwiceOwnerAndOfficerOnce(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000991", "Ara", "Ash")
	fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
		Obligation: "vat-2026-06", TaxType: "vat",
	})
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4I-1")

	ownerNoticeType := outbox.EventType(outbox.ActionDeregistrationReturnNotice)
	ownerEvent := r4iAssertOwnerReturnNotice(t, fx, ownerNoticeType, statusReq.Reference)
	r4iAssertOfficerTaskAndGateLink(t, fx, statusReq.Reference, ownerEvent.ID)
	r4iAssertRerunsKeepSingleNoticeAndTask(t, fx, ownerNoticeType, statusReq.Reference, ownerEvent.ID)

	gates := e4cClearance(t, fx, statusReq.Reference)
	if !gates.ClosureBlocked || gates.State != DeregistrationClearanceStateBlocked {
		t.Fatalf("clearance with unfiled final return = %+v, want blocked", gates)
	}
	returnsGate := e4cGate(t, gates, SuspensionCheckUnpostedReturns)
	if returnsGate.Outcome != SuspensionCheckFailed ||
		returnsGate.Reason != DeregistrationReasonUnfiledReturn {
		t.Fatalf("returns gate = %+v, want unfiled return failure", returnsGate)
	}
	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, statusReq.Reference))
	e4iAssertActive(t, fx)
}

// Given 1 net credit and no open cases or returns, when Accounting is
// unavailable, the dispatcher retries the refund clearance task under the same
// key until Accounting acknowledges it. Acknowledgement alone does not clear
// the balance gate; once Accounting posts its settlement through the route, the
// next daily recheck clears it and the checker's approval closes the taxpayer.
func TestE4iCase2GivenNetCreditAccountingUnavailableThenAcknowledgesSameKeyAndClosureWaits(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000992", "Bram", "Brook")
	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("50.00"))
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4I-2")

	event := e4iStoredEvent(t, fx, outbox.RefundClearanceEventType, statusReq.Reference)
	expectedKey := RefundClearanceIdempotencyKey(statusReq.Reference, "vat")
	e4iAssertRefundClearanceEvent(t, event, expectedKey, statusReq.Reference)

	e4iAssertRefundStateRequested(t, fx, statusReq.Reference)

	receiver := e4iAccountingReceiverWithFailure(t, fx)
	dispatcher := e4iAccountingDispatcher(t, fx, receiver)
	e4iAssertFirstDispatchFails(t, dispatcher, receiver, event, expectedKey)
	e4iAssertPendingRefundReplay(t, fx, statusReq.Reference)

	fx.clock.Set(fx.clock.Now().Add(31 * time.Second))
	e4iAssertSecondDispatchAcknowledges(t, dispatcher, receiver, event, expectedKey)

	e4cRunDaily(t, fx, "req-e4i-2-acked")
	e4iAssertRefundStateRequested(t, fx, statusReq.Reference)
	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, statusReq.Reference),
		SuspensionCheckBalances+":"+DeregistrationReasonCreditRefundPending)
	r4cAssertGate(t, e4cClearance(t, fx, statusReq.Reference), SuspensionCheckBalances, SuspensionCheckFailed, DeregistrationReasonCreditRefundPending)
	settled := e4cSettle(t, fx, tokenService, fx.vat.Reference, statusReq.Reference,
		event.Data.TaskPayload.RefundReference, "accounting-settled")
	assertStatus(t, settled, http.StatusOK)
	e4cRunDaily(t, fx, "req-e4i-2-settled")
	e4iAssertSettledRefundAndApproval(t, fx, statusReq.Reference, expectedKey)
	requireEqual(t, "Accounting deliveries", len(e4iReceiverIDs(receiver)), 2)
}

func e4iReceiverIDs(r *e4iAccountingReceiver) []string {
	_, ids, _ := r.snapshot()
	return ids
}

func e4iAssertRefundClearanceEvent(t *testing.T, event outbox.Event, expectedKey, caseRef string) {
	t.Helper()
	if event.Data.IdempotencyKey != expectedKey ||
		event.ID != outbox.TaskEventID(expectedKey) {
		t.Fatalf("refund clearance event key/id = %q/%q, want %q/%q",
			event.Data.IdempotencyKey, event.ID, expectedKey, outbox.TaskEventID(expectedKey))
	}
	if event.Data.Destination != DeregistrationTaskDestinationAccounting ||
		event.Data.TaskPayload == nil ||
		event.Data.TaskPayload.RefundReference != caseRef+"-refund-vat" ||
		event.Data.TaskPayload.TaxType != "vat" ||
		event.Data.TaskPayload.CaseReference != caseRef {
		t.Fatalf("refund clearance event payload = %+v", event.Data)
	}
}

func e4iAssertRefundStateRequested(t *testing.T, fx *e4cFixture, caseRef string) {
	t.Helper()
	if got := scalarString(t, fx.s.store,
		`SELECT state FROM deregistration_refund_request WHERE case_ref = $1 AND tax_type = 'vat'`,
		caseRef); got != DeregistrationRefundStateRequested {
		t.Fatalf("refund state before settlement = %q, want requested", got)
	}
}

// e4iAccountingReceiverWithFailure fails the first delivery, then hands the
// task to the local task router the shipped binary registers for Accounting.
func e4iAccountingReceiverWithFailure(t *testing.T, fx *e4cFixture) *e4iAccountingReceiver {
	t.Helper()
	router, err := clearance.NewLocalTaskRouter(fx.s.store, fx.clock)
	if err != nil {
		t.Fatalf("local task router: %v", err)
	}
	return &e4iAccountingReceiver{inner: router, failCalls: 1}
}

func e4iAssertFirstDispatchFails(t *testing.T, dispatcher *delivery.Dispatcher,
	receiver *e4iAccountingReceiver, event outbox.Event, expectedKey string) {
	t.Helper()
	first, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("first DispatchDue: %v", err)
	}
	if first.Failed != 1 || first.Acknowledged != 0 {
		t.Fatalf("first dispatch = %+v, want 1 failed", first)
	}
	record, found, err := dispatcher.Delivery(t.Context(),
		outbox.TaskDestinationAccounting, event.ID)
	if err != nil || !found || record.State != delivery.StatePending || record.Attempts != 1 {
		t.Fatalf("delivery after Accounting failure = %+v found=%v err=%v", record, found, err)
	}
	calls, eventIDs, keys := receiver.snapshot()
	if calls != 1 || len(eventIDs) != 1 || eventIDs[0] != event.ID || keys[0] != expectedKey {
		t.Fatalf("receiver after failure calls=%d ids=%v keys=%v", calls, eventIDs, keys)
	}
}

func e4iAssertPendingRefundReplay(t *testing.T, fx *e4cFixture, caseRef string) {
	t.Helper()
	// A daily recheck while the refund is unsettled must replay the same key
	// without creating a second event or task, and closure must stay blocked.
	e4cRunDaily(t, fx, "req-e4i-2-pending")
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`,
		outbox.RefundClearanceEventType); got != 1 {
		t.Fatalf("refund clearance events while pending = %d, want 1", got)
	}
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationAccounting,
		DeregistrationTaskActionRefund); got != 1 {
		t.Fatalf("refund tasks while pending = %d, want 1", got)
	}
	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, caseRef))
	e4iAssertActive(t, fx)
}

func e4iAssertSecondDispatchAcknowledges(t *testing.T, dispatcher *delivery.Dispatcher,
	receiver *e4iAccountingReceiver, event outbox.Event, expectedKey string) {
	t.Helper()
	second, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("second DispatchDue: %v", err)
	}
	if second.Acknowledged != 1 || second.Failed != 0 {
		t.Fatalf("second dispatch = %+v, want acknowledged", second)
	}
	record, found, err := dispatcher.Delivery(t.Context(),
		outbox.TaskDestinationAccounting, event.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged || record.Attempts != 2 {
		t.Fatalf("delivery after Accounting ack = %+v found=%v err=%v", record, found, err)
	}
	calls, eventIDs, keys := receiver.snapshot()
	if calls != 2 || len(eventIDs) != 2 || eventIDs[0] != event.ID || eventIDs[1] != event.ID ||
		keys[0] != expectedKey || keys[1] != expectedKey {
		t.Fatalf("retry did not reuse the same key/id: calls=%d ids=%v keys=%v", calls, eventIDs, keys)
	}
}

func e4iAssertSettledRefundAndApproval(t *testing.T, fx *e4cFixture, caseRef, expectedKey string) {
	t.Helper()
	if got := scalarString(t, fx.s.store,
		`SELECT state || ':' || (confirmed_at IS NOT NULL)
	 FROM deregistration_refund_request WHERE case_ref = $1 AND tax_type = 'vat'`,
		caseRef); got != DeregistrationRefundStateConfirmed+":true" {
		t.Fatalf("refund state after scoped acknowledgement = %q, want confirmed", got)
	}
	gates := e4cClearance(t, fx, caseRef)
	if gates.ClosureBlocked || gates.State != DeregistrationClearanceStateCleared {
		t.Fatalf("clearance after settlement = %+v, want cleared", gates)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`,
		outbox.RefundClearanceEventType); got != 1 {
		t.Fatalf("refund clearance events after settlement = %d, want 1", got)
	}
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationAccounting,
		DeregistrationTaskActionRefund); got != 1 {
		t.Fatalf("refund tasks after settlement = %d, want 1", got)
	}
	r4cAssertApprovedDeregistered(t, fx, caseRef, "refund settled")
	requireRows(t, fx.s, "formal closure notices", 1,
		`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`,
		outbox.EventType(outbox.ActionDeregistrationNotice))
	if got := scalarString(t, fx.s.store,
		`SELECT data->>'idempotency_key' FROM domain_events_outbox WHERE event_type = $1`,
		outbox.RefundClearanceEventType); got != expectedKey {
		t.Fatalf("refund clearance idempotency key = %q, want %q", got, expectedKey)
	}
}

// The settlement route is scoped to the refund clearance subject: a
// settlement for another case or tax type cannot confirm this refund.
func TestE4iScopedRefundAcknowledgementCannotConfirmAnotherSubject(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000993", "Cora", "Cove")
	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("75.00"))
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4I-3")

	refund := deregistrationRefundReference(statusReq.Reference, "vat")
	reg := fx.vat.Reference
	assertStatus(t, e4cSettle(t, fx, "", reg, statusReq.Reference, refund, ""), http.StatusUnauthorized)
	for i, tc := range []struct{ name, caseRef, refundRef string }{
		{"another case", "other-case", refund},
		{"another tax type", statusReq.Reference, deregistrationRefundReference(statusReq.Reference, "income_tax")},
	} {
		e4cAssertSettlementRefused(t, fx, e4cSettle(t, fx, tokenService, reg, tc.caseRef, tc.refundRef, ""),
			http.StatusNotFound, "principal-service", refusalReasonNotFound, int64(i+1))
	}
	e4cAssertSettlementRefused(t, fx, e4cSettle(t, fx, tokenService, reg, statusReq.Reference, " ", ""),
		http.StatusUnprocessableEntity, "principal-service", refusalReasonValidationFailed, 1)
	e4iAssertRefundStateRequested(t, fx, statusReq.Reference)
	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, statusReq.Reference),
		SuspensionCheckBalances+":"+DeregistrationReasonCreditRefundPending)
	e4iAssertActive(t, fx)

	first := e4cSettle(t, fx, tokenService, reg, statusReq.Reference, refund, "")
	assertStatus(t, first, http.StatusOK)
	explicit := e4cDecodeRefund(t, first)
	if explicit.State != DeregistrationRefundStateConfirmed || explicit.ConfirmedAt == nil {
		t.Fatalf("scoped settlement = %+v", explicit)
	}
	again := e4cSettle(t, fx, tokenService, reg, statusReq.Reference, refund, "")
	assertStatus(t, again, http.StatusOK)
	if repeat := e4cDecodeRefund(t, again); repeat.State != DeregistrationRefundStateConfirmed ||
		repeat.ConfirmedAt == nil || !repeat.ConfirmedAt.Equal(*explicit.ConfirmedAt) {
		t.Fatalf("idempotent scoped settlement = %+v", repeat)
	}
	requireRows(t, fx.s, "refund confirmation evidence", 1, `SELECT count(*) FROM mutation_audit WHERE target=$1 AND action='refund_confirmed'
 AND previous_state='requested' AND next_state='confirmed' AND correlation_reference=$2`,
		explicit.Reference, first.Header().Get("X-Request-Id"))
	e4cRunDaily(t, fx, "req-e4i-3-daily")
	gates := e4cClearance(t, fx, statusReq.Reference)
	if gates.ClosureBlocked || gates.State != DeregistrationClearanceStateCleared {
		t.Fatalf("clearance after scoped settlement = %+v, want cleared", gates)
	}
	r4cAssertApprovedDeregistered(t, fx, statusReq.Reference, "scoped acknowledgement")
}

// The registry confirms only a refund that matches the refund clearance task
// it sent: a refund row with no task, or whose task names another refund, is
// not found, and the real refund still settles.
func TestE4iRefundClearanceEventAcknowledgementIsScoped(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000994", "Dax", "Dell")
	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("90.00"))
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4I-4")
	stored := e4iStoredEvent(t, fx, outbox.RefundClearanceEventType, statusReq.Reference)
	reg := fx.vat.Reference

	// A refund row for which the registry never sent a task.
	untasked := e4iSeedRefundRow(t, fx, statusReq.Reference, "paye")
	// A refund row whose task, under the key its subject derives, names another refund.
	mismatched := e4iSeedRefundRow(t, fx, statusReq.Reference, "income_tax")
	task := outbox.TaskEvent{
		SchemaVersion:  outbox.TaskEventSchemaVersion,
		EventType:      outbox.RefundClearanceEventType,
		TaskID:         1,
		Destination:    outbox.TaskDestinationAccounting,
		IdempotencyKey: RefundClearanceIdempotencyKey(statusReq.Reference, "income_tax"),
		OrderingKey:    "case:" + statusReq.Reference,
		Payload: outbox.TaskPayload{
			CaseReference: statusReq.Reference, Action: DeregistrationTaskActionRefund,
			Deadline: stored.Time.Add(time.Hour), TaxType: "income_tax", Registration: reg,
			RefundReference: "another-refund",
		},
		Time: stored.Time,
	}
	if err := fx.s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := outbox.AppendTaskEvent(ctx, tx, task)
		return err
	}); err != nil {
		t.Fatalf("append mismatched task event: %v", err)
	}
	for i, refund := range []string{untasked, mismatched} {
		e4cAssertSettlementRefused(t, fx, e4cSettle(t, fx, tokenService, reg, statusReq.Reference, refund, ""),
			http.StatusNotFound, "principal-service", refusalReasonNotFound, int64(i+1))
	}
	requireRows(t, fx.s, "unconfirmed refunds", 3,
		`SELECT count(*) FROM deregistration_refund_request WHERE case_ref = $1 AND state = 'requested'`, statusReq.Reference)
	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, statusReq.Reference))

	settled := e4cSettle(t, fx, tokenService, reg, statusReq.Reference, stored.Data.TaskPayload.RefundReference, "")
	assertStatus(t, settled, http.StatusOK)
	if confirmed := e4cDecodeRefund(t, settled); confirmed.State != DeregistrationRefundStateConfirmed ||
		confirmed.Reference != statusReq.Reference+"-refund-vat" {
		t.Fatalf("task-matched settlement = %+v", confirmed)
	}
	requireRows(t, fx.s, "confirmed refunds", 1,
		`SELECT count(*) FROM deregistration_refund_request WHERE case_ref = $1 AND state = 'confirmed'`, statusReq.Reference)
}

func e4iSeedRefundRow(t *testing.T, fx *e4cFixture, caseRef, taxType string) string {
	t.Helper()
	reference := deregistrationRefundReference(caseRef, taxType)
	if _, err := fx.s.store.Exec(t.Context(), `INSERT INTO deregistration_refund_request
		(reference, case_ref, taxpayer, tax_type, amount, currency, state, created_at, updated_at, registration)
		VALUES ($1, $2, $3, $4, '10.00', 'example', 'requested', $5, $5, $6)`,
		reference, caseRef, fx.app.TaxpayerRef, taxType, fx.clock.Now(), fx.vat.Reference); err != nil {
		t.Fatalf("seed refund row %s: %v", reference, err)
	}
	return reference
}

// Actual-balance and open-case notices are committed through the transactional
// outbox and delivered by the dispatcher rather than sent directly.
func TestE4iBalanceAndOpenCaseNoticesDeliveredThroughTransactionalDispatcher(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000995", "Elin", "Ever")
	fx.open.SeedOpenCase(OpenCase{
		Reference: "audit-e4i-1", TaxType: "vat", Kind: "audit", State: "open",
	})
	seedBalance(t, fx.s, fx.vat.Reference, unpaidDebit("200.00", "2026-06-18"))
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4I-5")

	delivered := make(map[string][]outbox.Event)
	var deliveredMu sync.Mutex
	record := func(destination string) delivery.Sender {
		return delivery.SenderFunc(func(_ context.Context, _ string, event outbox.Event) error {
			deliveredMu.Lock()
			delivered[destination] = append(delivered[destination], event)
			deliveredMu.Unlock()
			return nil
		})
	}
	registry := e4iNoticeRegistry(t, record)
	dispatcher := delivery.NewDispatcher(fx.s.store, fx.clock, e4iDeliveryConfig(), registry)

	e4iAssertFirstDelivery(t, fx, statusReq, dispatcher, delivered)
	e4iAssertRerunsDoNotDuplicate(t, fx)
}

func e4iNoticeRegistry(t *testing.T, record func(string) delivery.Sender) *delivery.Registry {
	t.Helper()
	registry := delivery.NewRegistry()
	grant := auth.Principal{Fields: []string{"*"}}
	for _, item := range []struct {
		destination  string
		subscription delivery.Subscription
	}{
		{DeregistrationTaskDestinationAudit, delivery.Subscription{
			EventType: outbox.TaskEventType, Destination: DeregistrationTaskDestinationAudit,
		}},
		{DeregistrationTaskDestinationCollection, delivery.Subscription{
			EventType: outbox.TaskEventType, Destination: DeregistrationTaskDestinationCollection,
		}},
		{"owner-notices", delivery.Subscription{
			EventType: outbox.EventType(outbox.ActionDeregistrationStatement),
		}},
		{"owner-notices-payment", delivery.Subscription{
			EventType: outbox.EventType(outbox.ActionDeregistrationPaymentNotice),
		}},
	} {
		if err := registry.Register(delivery.Destination{
			ID: item.destination, Subscriptions: []delivery.Subscription{item.subscription},
			Grant: grant, Sender: record(item.destination),
		}); err != nil {
			t.Fatalf("register %s: %v", item.destination, err)
		}
	}
	return registry
}

func e4iAssertFirstDelivery(t *testing.T, fx *e4cFixture, statusReq TaxpayerStatusRequest,
	dispatcher *delivery.Dispatcher, delivered map[string][]outbox.Event) {
	t.Helper()
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.Acknowledged != 3 || result.Failed != 0 {
		t.Fatalf("dispatch result = %+v, want 3 acknowledged", result)
	}

	auditEvents := delivered[DeregistrationTaskDestinationAudit]
	if len(auditEvents) != 1 {
		t.Fatalf("audit task deliveries = %d, want 1", len(auditEvents))
	}
	auditTask, err := outbox.ReadTaskEvent(auditEvents[0])
	if err != nil {
		t.Fatalf("read audit task event: %v", err)
	}
	if auditTask.Destination != DeregistrationTaskDestinationAudit ||
		auditTask.Payload.Action != DeregistrationTaskActionOpenCase ||
		auditTask.Payload.CaseReference != statusReq.Reference {
		t.Fatalf("audit task event = %+v", auditTask)
	}
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationCollection,
		DeregistrationTaskActionCollection); got != 1 {
		t.Fatalf("collection tasks = %d, want 1", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT case_ref FROM task_notice WHERE destination = $1 AND action = $2`,
		DeregistrationTaskDestinationCollection, DeregistrationTaskActionCollection); got != statusReq.Reference {
		t.Fatalf("collection task case = %q, want %q", got, statusReq.Reference)
	}
	if got := len(delivered["owner-notices"]); got != 1 {
		t.Fatalf("statement notice deliveries = %d, want 1", got)
	}
	if got := len(delivered["owner-notices-payment"]); got != 1 {
		t.Fatalf("payment notice deliveries = %d, want 1", got)
	}
	recordDelivery, found, err := dispatcher.Delivery(t.Context(),
		DeregistrationTaskDestinationAudit, auditEvents[0].ID)
	if err != nil || !found || recordDelivery.State != delivery.StateAcknowledged {
		t.Fatalf("audit delivery = %+v found=%v err=%v", recordDelivery, found, err)
	}
}

func e4iAssertRerunsDoNotDuplicate(t *testing.T, fx *e4cFixture) {
	t.Helper()
	for i := 0; i < 2; i++ {
		e4cRunDaily(t, fx, "req-e4i-5-rerun")
	}
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationAudit,
		DeregistrationTaskActionOpenCase); got != 1 {
		t.Fatalf("audit tasks after reruns = %d, want 1", got)
	}
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationCollection,
		DeregistrationTaskActionCollection); got != 1 {
		t.Fatalf("collection tasks after reruns = %d, want 1", got)
	}
	if got := e4cOutboxNoticeCount(t, fx, outbox.ActionDeregistrationStatement); got != 1 {
		t.Fatalf("statement notices after reruns = %d, want 1", got)
	}
	if got := e4cOutboxNoticeCount(t, fx, outbox.ActionDeregistrationPaymentNotice); got != 1 {
		t.Fatalf("payment notices after reruns = %d, want 1", got)
	}
}
