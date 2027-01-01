package delivery

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestIdlePollAndReplaySkipExistingDeliveries(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	sender := &delayRecorder{online: true}
	registry := testRegistry(t, map[string]Sender{"local": sender})
	d := NewDispatcher(st, newTestClock(testInstant), testConfig(), registry)
	old := commitEvent(t, st, transition("old", "application_submitted", "draft", "submitted"))
	checkPoll(t.Context(), t, d, 1)
	// A conflict-suppressed insert still fires this trigger and spends an identity.
	createFailTriggerWhen(t, st, "event_delivery", "INSERT", "reject_duplicate", "NEW.destination='local' AND NEW.subject='old'")
	checkPoll(t.Context(), t, d, 0)
	replay := &delayRecorder{online: true}
	registerDestination(t, registry, Destination{ID: "new", Subscriptions: []Subscription{{EventType: old.Type}, {Action: old.Data.Action}}, Grant: allowedGrant(), Sender: replay})
	checkPoll(t.Context(), t, d, 1)
	assertOrderedIDs(t, "replay", eventIDs(replay.snapshot()), old.ID)
	checkPoll(t.Context(), t, NewDispatcher(st, d.clock, testConfig(), registry), 0)
	assertOrderedIDs(t, "original", eventIDs(sender.snapshot()), old.ID)
}

func checkPoll(ctx context.Context, t *testing.T, d *Dispatcher, want int) {
	t.Helper()
	result, err := d.DispatchDue(ctx)
	requireNoError(t, "dispatch", err)
	requireEqual(t, "acknowledgements", result.Acknowledged, want)
}

func TestLateCommitBehindDeliveredEvent(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	sender := &delayRecorder{online: true}
	d := NewDispatcher(st, newTestClock(testInstant), testConfig(), testRegistry(t, map[string]Sender{"local": sender}))
	var first, second outbox.Event
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		first, err = outbox.AppendTransition(ctx, tx, transition("late", "application_submitted", "draft", "submitted"))
		if err != nil {
			return err
		}
		second, err = outbox.AppendTransition(ctx, st, transition("early", "application_submitted", "draft", "submitted"))
		if err != nil {
			return err
		}
		checkPoll(ctx, t, d, 1)
		checkPoll(ctx, t, d, 0)
		return nil
	})
	requireNoError(t, "commit", err)
	checkPoll(t.Context(), t, d, 1)
	checkPoll(t.Context(), t, d, 0)
	assertOrderedIDs(t, "once each", eventIDs(sender.snapshot()), second.ID, first.ID)
}

func TestLockedSourceAllowsSuccessivePollsAndHooks(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	createSecondSourceTables(t, st)
	first := commitEvent(t, st, transition("initial", "application_submitted", "draft", "submitted"))
	sender := &delayRecorder{online: true}
	d := NewDispatcher(st, newTestClock(testInstant), testConfig(), testRegistry(t, map[string]Sender{"local": sender}), WithSource(RegistrySource()), WithSource(secondSource()))
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE secondary.second_outbox IN ACCESS EXCLUSIVE MODE"); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		hooks, acks := 0, 0
		d.RunObserved(ctx, func(r Result, err error) {
			if err != nil {
				t.Errorf("observed poll: %v", err)
				cancel()
			}
			acks += r.Acknowledged
			if acks == 2 {
				cancel()
			}
		}, func(ctx context.Context) error {
			hooks++
			if hooks == 1 {
				_, err := outbox.AppendTransition(ctx, st, transition("next", "application_submitted", "draft", "submitted"))
				return err
			}
			return nil
		})
		requireTrue(t, "two hooks while locked", hooks >= 2)
		requireEqual(t, "healthy acknowledgements", acks, 2)
		requireEqual(t, "first event", sender.snapshot()[0].ID, first.ID)
		return nil
	})
	requireNoError(t, "unlock", err)
	checkPoll(t.Context(), t, d, 0)
}

func TestDeliveryPagesKeepWholeSubjectStatus(t *testing.T) {
	t.Parallel()
	d, _, ids := failedApplication(t, true, true)
	first := deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, subjectPath+"&limit=1", 200)
	requireEqual(t, "page size", len(first.Deliveries), 1)
	requireEqual(t, "first event", first.Deliveries[0].EventID, ids[0])
	requireEqual(t, "all streams", first.Status, "partial")
	requireEqual(t, "total", first.Total, 4)
	requireTrue(t, "next offset", first.NextOffset != nil && *first.NextOffset == 1)
	requireEqual(t, "off-page pending", first.Counts[StatePending], 1)
	requireEqual(t, "off-page acknowledged", first.Counts[StateAcknowledged], 2)
	requireEqual(t, "dead letters", first.Counts[StateDeadLettered], 1)
	requireTrue(t, "failure detail", first.Deliveries[0].DeadLetter != nil)
	filtered := deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, subjectPath+"&destination=other&offset=2", 200)
	requireEqual(t, "filtered total", filtered.Total, 2)
	requireEqual(t, "filtered acknowledged", filtered.Counts[StateAcknowledged], 2)
	requireEqual(t, "filtered status", filtered.Status, "partial")
	requireEqual(t, "beyond last page", len(filtered.Deliveries), 0)
	last := deliveryRequest(t, d, auth.RoleAuditor, http.MethodGet, subjectPath+"&limit=1&offset=3", 200)
	requireTrue(t, "last page", last.NextOffset == nil && len(last.Deliveries) == 1)
	requireEqual(t, "last event", last.Deliveries[0].EventID, ids[1])
	requireEqual(t, "last subscriber", last.Deliveries[0].Destination, "other")
	requireEqual(t, "off-page dead letter", last.Status, "partial")
	for _, q := range []string{"limit=0", "limit=201", "limit=x", "offset=-1", "offset=x", "offset=1&offset=2", "limit="} {
		deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, subjectPath+"&"+q, 422)
	}
}

// A completed slow pass must not consume the next opportunity to poll.
func TestCompletedSourceAlsoPollsForNewWork(t *testing.T) {
	t.Parallel()
	done := make(chan struct{})
	close(done)
	poll := sourcePoll{done: done, result: Result{Acknowledged: 2}}
	result, err := poll.collect(t.Context(), "registry", func() (Result, error) {
		return Result{Acknowledged: 1}, nil
	})
	requireNoError(t, "collect", err)
	requireEqual(t, "previous and current", result.Acknowledged, 3)
}

func TestDeliveryPageSpansSourcesAndExcludesOtherOffices(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	createSecondSourceTables(t, st)
	tr := transition("a", "application_submitted", "draft", "submitted")
	tr.Office = "A"
	commitEvent(t, st, tr)
	tr.Subject, tr.Office = "b", "B"
	commitEvent(t, st, tr)
	commitSecondEvent(t, st, secondEnvelope{ID: "pending-second", Type: "notice", Subject: "c", Time: testInstant, Data: json.RawMessage(`{"office":"A"}`)})
	// The synthetic source owns its direct office assignment.
	second := secondSource()
	second.OfficeScope = func(ctx context.Context, tx pgx.Tx, _ store.DBTX, filter ScopeFilter) ([]string, error) {
		rows, err := tx.Query(ctx, `SELECT event_id FROM secondary.second_outbox
			WHERE data->>'office'=$1 AND ($2='' OR subject=$2) AND ($3='' OR event_id=$3)`,
			filter.Office, filter.Subject, filter.EventID)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	d := NewDispatcher(st, newTestClock(testInstant), testConfig(), testRegistry(t, map[string]Sender{"local": nil}), WithSource(RegistrySource()), WithSource(second))
	view := deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, Path+"?destination=local&offset=1&limit=1", 200)
	requireEqual(t, "visible only", view.Total, 2)
	requireEqual(t, "pending across sources", view.Counts[StatePending], 2)
	requireTrue(t, "last page", view.NextOffset == nil && len(view.Deliveries) == 1)
	requireEqual(t, "second source", view.Deliveries[0].EventID, "pending-second")
	requireEqual(t, "unmaterialized", view.Deliveries[0].State, StatePending)
}

func TestReplayAcrossBatchesRollsBackFailedMaterialization(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	ctx := t.Context()
	tr := transition("seed", "application_submitted", "draft", "submitted")
	tr.Office = "A"
	commitEvent(t, st, tr)
	_, err := st.Exec(ctx, `INSERT INTO domain_events_outbox
 (event_id,specversion,event_type,source,subject,revision,sequence,event_time,data,envelope)
 SELECT 'copy-'||i,specversion,event_type,source,'copy-'||i,revision,sequence,event_time,data,
        envelope||jsonb_build_object('id','copy-'||i,'subject','copy-'||i)
 FROM domain_events_outbox CROSS JOIN generate_series(1,$1::int) i ORDER BY i`, outboxBatch)
	requireNoError(t, "seed history", err)
	d := NewDispatcher(st, newTestClock(testInstant), testConfig(), testRegistry(t, map[string]Sender{"local": nil}))
	createFailTriggerWhen(t, st, "event_delivery", "INSERT", "reject_batch", "NEW.outbox_id=(SELECT max(id) FROM domain_events_outbox)")
	requireTrue(t, "fail final batch", d.materialize(ctx, testInstant) != nil)
	requireEqual(t, "no partial replay", scalarCount(t, st, "SELECT count(*) FROM event_delivery"), 0)
	_, err = st.Exec(ctx, "DROP TRIGGER reject_batch ON event_delivery")
	requireNoError(t, "enable final batch", err)
	requireNoError(t, "replay", d.materialize(ctx, testInstant))
	requireEqual(t, "all rows", scalarCount(t, st, "SELECT count(*) FROM event_delivery"), outboxBatch+1)
	view := deliveryRequest(t, d, auth.RoleSupervisor, http.MethodGet, Path+"?destination=local", 200)
	requireEqual(t, "default page", len(view.Deliveries), 100)
	requireEqual(t, "complete count", view.Total, outboxBatch+1)
}
