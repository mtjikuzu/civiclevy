package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	subjectPath  = "/api/v1/deliveries?subject=draft-one"
	recoveryPath = "/api/v1/deliveries/dead-letters/%d/requeue"
)

func deliveryRequest(t *testing.T, d *Dispatcher, role auth.Role, method, path string, status int) StatusView {
	t.Helper()
	ctx := api.WithRequestID(t.Context(), "request-one")
	if role != "" {
		ctx = auth.WithPrincipal(ctx, auth.Principal{ID: "operator", Roles: []auth.Role{role}, Office: "A", Offices: []auth.Office{"A"}})
	}
	req := httptest.NewRequestWithContext(ctx, method, path, nil)
	if method == http.MethodPost {
		req.Header.Set("Idempotency-Key", "recovery-one-"+path)
	}
	rec := httptest.NewRecorder()
	NewHandler(d).ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
	}
	var view StatusView
	if method == http.MethodGet && status == http.StatusOK {
		requireNoError(t, "decode", json.Unmarshal(rec.Body.Bytes(), &view))
		for _, key := range []string{"lease_token", "still unavailable", "payload"} {
			requireTrue(t, "internal field leaked", !strings.Contains(rec.Body.String(), key))
		}
	}
	return view
}

func failedApplication(t *testing.T, second, subscriber bool) (*Dispatcher, *eventRecorder, []string) {
	t.Helper()
	st := storetest.NewRegistryAdmin(t)
	tr := transition("draft-one", "application_submitted", "draft", "submitted")
	tr.Office = "A"
	ids := []string{commitEvent(t, st, tr).ID}
	if second {
		tr.Action, tr.PreviousState, tr.NextState = "application_approved", "submitted", "approved"
		ids = append(ids, commitEvent(t, st, tr).ID)
	}
	cfg := testConfig()
	cfg.MaxAttempts = 1
	recorder := &eventRecorder{}
	fail := true
	senders := map[string]Sender{"local": SenderFunc(func(_ context.Context, _ string, e outbox.Event) error {
		return sendUnlessFailing(e, fail, recorder)
	})}
	if subscriber {
		senders["other"] = SenderFunc(func(context.Context, string, outbox.Event) error { return nil })
	}
	d := NewDispatcher(st, newTestClock(testInstant), cfg, testRegistry(t, senders))
	pending := deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath, 200)
	requireEqual(t, "awaiting dispatch", pending.Status, "in_progress")
	_, err := d.DispatchDue(t.Context())
	requireNoError(t, "dispatch", err)
	fail = false
	return d, recorder, ids
}

func TestOperatorRequeuesFirstDeadLetterInOriginalOrderAndKeepsIDs(t *testing.T) {
	t.Parallel()
	d, recorder, ids := failedApplication(t, true, false)
	view := deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, subjectPath, 200)
	requireEqual(t, "ordered events", len(view.Deliveries), 2)
	path := fmt.Sprintf(recoveryPath, view.Deliveries[0].DeadLetter.ID)
	for range 2 {
		deliveryRequest(t, d, auth.RoleSupervisor, http.MethodPost, path, 200)
	}
	history, err := audit.ReadHistory(t.Context(), d.store, "draft-one")
	requireNoError(t, "history", err)
	requireEqual(t, "single history", len(history), 1)
	requireEqual(t, "actor", history[0].Actor, "operator")
	requireEqual(t, "event", history[0].Metadata["event_id"], any(ids[0]))
	_, err = d.DispatchDue(t.Context())
	requireNoError(t, "drain", err)
	assertOrderedIDs(t, "order", recorder.ids(), ids...)
	view = deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath, 200)
	requireEqual(t, "status", view.Status, "complete")
	requireTrue(t, "recovered", view.Deliveries[0].DeadLetter == nil)
	requireEqual(t, "retained attempts", len(view.Deliveries[0].Attempts), 2)
}

func TestApplicationPartialListsAcknowledgedAndDeadLetteredSubscribers(t *testing.T) {
	t.Parallel()
	d, _, _ := failedApplication(t, false, true)
	view := deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath, 200)
	requireEqual(t, "status", view.Status, "partial")
	requireEqual(t, "subscribers", len(view.Deliveries), 2)
	requireEqual(t, "dead", view.Deliveries[0].Destination, "local")
	requireEqual(t, "attempt", view.Deliveries[0].Attempts[0].Outcome, OutcomeFailed)
	requireEqual(t, "other", view.Deliveries[1].Destination, "other")
	requireEqual(t, "ack", view.Deliveries[1].State, StateAcknowledged)
	filtered := deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath+"&destination=other", 200)
	requireEqual(t, "filtered", len(filtered.Deliveries), 1)
	requireEqual(t, "whole application", filtered.Status, "partial")
}

func TestReaderCannotRecoverAndDeadLetterRemainsUnresolved(t *testing.T) {
	t.Parallel()
	d, _, _ := failedApplication(t, false, false)
	view := deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath, 200)
	requireEqual(t, "status", view.Status, "failed")
	path := fmt.Sprintf(recoveryPath, view.Deliveries[0].DeadLetter.ID)
	deliveryRequest(t, d, auth.RoleAuditor, http.MethodPost, path, 403)
	letters, err := d.ListDeadLetters(t.Context(), "local")
	requireNoError(t, "dead letters", err)
	requireEqual(t, "unresolved", len(letters), 1)
	deliveryRequest(t, d, auth.RoleApplicant, http.MethodGet, subjectPath, 403)
	deliveryRequest(t, d, "", http.MethodGet, subjectPath, 401)
	deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, path, 405)
	deliveryRequest(t, d, auth.RoleSupervisor, http.MethodPost, subjectPath, 405)
	deliveryRequest(t, d, auth.RoleSupervisor, http.MethodPost, fmt.Sprintf(recoveryPath, 0), 422)
	deliveryRequest(t, d, auth.RoleSupervisor, http.MethodPost, fmt.Sprintf(recoveryPath, 987), 404)
	deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, "/api/v1/deliveries", 422)
}

func TestRecoveryIsOfficeScopedAndHistoryFailureRollsBack(t *testing.T) {
	t.Parallel()
	d, _, _ := failedApplication(t, false, false)
	view := deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, Path+"?destination=local", 200)
	requireEqual(t, "one destination", len(view.Deliveries), 1)
	id := view.Deliveries[0].DeadLetter.ID
	p := auth.Principal{ID: "other", Roles: []auth.Role{auth.RoleSupervisor}, Office: "B", Offices: []auth.Office{"B"}}
	other, err := d.status(t.Context(), p, "read-other", "draft-one", "", page{limit: 100})
	requireNoError(t, "read", err)
	requireEqual(t, "other office", len(other.Deliveries), 0)
	err = d.recoverLetter(t.Context(), p, "recover-other", parseLetterHandle(view.Deliveries[0].DeadLetter.Handle))
	requireTrue(t, "letter hidden", errors.Is(err, domain.ErrNotFound))
	createFailTriggerWhen(t, d.store, "history_record", "INSERT", "reject_recovery", "NEW.action = 'delivery_requeued'")
	deliveryRequest(t, d, auth.RoleSupervisor, http.MethodPost, fmt.Sprintf(recoveryPath, id), 500)
	unchanged := deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, subjectPath, 200)
	requireEqual(t, "rollback", unchanged.Deliveries[0].DeadLetter.ID, id)
	requireEqual(t, "delivery", unchanged.Deliveries[0].State, StateDeadLettered)
}

func TestRecoveryRejectsUnknownAndAmbiguousSources(t *testing.T) {
	t.Parallel()
	d, _, events := failedApplication(t, false, false)
	for _, handle := range []string{"accounting:0", "registry:1:2", ":1", "other:+1", "1:1", "registry:9223372036854775808"} {
		deliveryRequest(t, d, auth.RoleSupervisor, http.MethodPost, Path+"/dead-letters/"+handle+"/requeue", 422)
	}
	deliveryRequest(t, d, auth.RoleSupervisor, http.MethodPost, Path+"/dead-letters/unregistered:1/requeue", 404)
	alias := RegistrySource()
	alias.Name = "alias"
	d.addSource(alias)
	found, err := d.RequeueDeadLetter(t.Context(), "local", events[0])
	requireTrue(t, "ambiguous trusted recovery", !found && err != nil)
	view := deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, subjectPath, 200)
	requireEqual(t, "unresolved", view.Status, "failed")
}

func TestSubjectRollupSeparatesIndependentSourceQueues(t *testing.T) {
	t.Parallel()
	rows := []View{
		{source: "registry", Destination: "local", State: StateDeadLettered},
		{source: "registry", Destination: "local", State: StatePending},
		{source: "filing", Destination: "local", State: StateAcknowledged},
	}
	p := statusPage{StatusView: StatusView{Counts: map[string]int{}}, streams: map[string]string{}}
	for _, row := range rows {
		p.record(row.source, row.Destination, row.State)
	}
	requireEqual(t, "separate source streams", rollup(p.streams), "partial")
}

func TestSeparateSourceWithoutAssignmentStaysHidden(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	source := secondSource()
	source.Store = storetest.NewRegistryAdmin(t)
	d := NewDispatcher(st, newTestClock(testInstant), testConfig(), nil, WithSource(source))
	// An unavailable lookup must not look like an empty result.
	deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath, 500)
	createSecondSourceTables(t, source.Store)
	commitSecondEvent(t, source.Store, secondEnvelope{ID: "unknown-office", Subject: "draft-one", Type: "notice",
		SpecVersion: "1.0", Source: source.CloudEventsSource, Time: testInstant, Sequence: 1, Revision: 1, Data: json.RawMessage(`{}`)})
	registerDestination(t, d.registry, Destination{ID: "second", Subscriptions: []Subscription{{Source: source.Name}},
		Grant: auth.Principal{Fields: []string{"*"}}, EventSender: EventSenderFunc(func(context.Context, string, Event) error { return nil })})
	view := deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath, 200)
	requireEqual(t, "hidden", len(view.Deliveries), 0)
}

func TestSourceWithoutScopeCannotGrantAccessFromPayload(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	createSecondSourceTables(t, st)
	source := secondSource()
	commitSecondEvent(t, st, secondEnvelope{ID: "untrusted-office", Subject: "draft-one", Type: "notice",
		SpecVersion: "1.0", Source: source.CloudEventsSource, Time: testInstant, Sequence: 1, Revision: 1, Data: json.RawMessage(`{"office":"A"}`)})
	d := NewDispatcher(st, newTestClock(testInstant), testConfig(), nil, WithSource(source))
	registerDestination(t, d.registry, Destination{ID: "second", Subscriptions: []Subscription{{Source: source.Name}}})
	view := deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath, 200)
	requireEqual(t, "hidden", len(view.Deliveries), 0)
}

func TestDeliveryStatusWithholdsResultsOnAuditFailure(t *testing.T) {
	t.Parallel()
	d, _, _ := failedApplication(t, false, false)
	createFailTrigger(t, d.store, "audit_record", "INSERT", "reject_status_audit")
	deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath, http.StatusInternalServerError)
}

func TestDeliveryScopeCannotImportFromAnotherDatabase(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	source := RegistrySource()
	source.Store = storetest.NewRegistryAdmin(t)
	d := NewDispatcher(st, newTestClock(testInstant), testConfig(), nil, WithSource(source))
	deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath, http.StatusInternalServerError)
}

func TestDeliveryScopeAcrossPoolsUsesCommittedLetter(t *testing.T) {
	t.Parallel()
	original, _, events := failedApplication(t, false, false)
	source := RegistrySource()
	pool, err := original.store.WorkerPool(t.Context(), 1)
	requireNoError(t, "open independent source pool", err)
	source.Store = pool
	d := NewDispatcher(original.store, original.clock, original.cfg, original.registry, WithSource(source))
	view := deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, subjectPath, http.StatusOK)
	requireEqual(t, "letter count", len(view.Deliveries), 1)
	requireEqual(t, "event", view.Deliveries[0].EventID, events[0])
	letter := view.Deliveries[0].DeadLetter
	requireTrue(t, "unresolved", letter != nil)
	deliveryRequest(t, d, auth.RoleSupervisor, http.MethodPost, fmt.Sprintf(recoveryPath, letter.ID), http.StatusOK)
	after := deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, subjectPath, http.StatusOK)
	requireEqual(t, "requeued", after.Deliveries[0].State, StatePending)
}
