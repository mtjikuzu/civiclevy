package registration

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestE14uDraftCannotDeregister(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	d := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	before := lifecycleCounts(t, s)[1]
	for _, step := range []struct {
		target string
		status int
	}{
		{d.Reference, http.StatusConflict},
		{"invalid", http.StatusUnprocessableEntity},
	} {
		rec := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(step.target), proposeTerminalBody(t, 1, TaxpayerStatusDeregistered, "closure", "EVIDENCE01", fixedInstant.Format(isoDateLayout)), "")
		assertStatus(t, rec, step.status)
		requireEqual(t, "draft state", scalarString(t, s.store, "SELECT state FROM party_application WHERE reference=$1", d.Reference), StateDraft)
		requireEqual(t, "outbox", lifecycleCounts(t, s)[1], before)
	}
}

type lifecycleRoute struct{ kind, subject, action, from, to string }

func TestE14uCommittedLifecycleChangesRouteOnceAndRollbackRoutesNone(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000906", "Sami", "Stone")
	s, app := fx.s, fx.app
	deliverCredential(t, s, ActionCompleted, app.Reference)
	profile := individualWith("000000906", "Sami", "Stone")
	profile["annual_turnover"] = "500000.00"
	amendment := createAmendment(t, s, withAddress(profile, "2 Open Road"))
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, withdrawPath(amendment.Reference), actionBody(t, 1, "withdraw correction"), ""), http.StatusOK)
	c := e3bOpenCase(t, fx, "check balances")
	suspendParent(t, s, app.Taxpayer.TIN, "pending investigation")
	routes := []lifecycleRoute{
		{audit.TargetKindApplication, app.Reference, ActionCompleted, StateApproved, StateCompleted},
		{audit.TargetKindApplication, amendment.Reference, ActionWithdrawn, StateDraft, StateCancelled},
		{audit.TargetKindTypeRegistration, fx.vat.Reference, ActionTypeRegistrationActivated, TypeRegistrationStateApproved, TypeRegistrationStateActive},
		{audit.TargetKindTaxpayer, app.TaxpayerRef, ActionTaxpayerSuspended, TaxpayerStatusActive, TaxpayerStatusSuspended},
		{"clearance-case", c.Reference, "clearance_opened", clearancePending, SuspensionCaseStateOpened},
		{"credential", "credentials:" + app.TaxpayerRef, "credential_issued", "pending", "valid"},
	}
	assertLifecycleRoutes(t, s, routes)
}

func TestE14uTransferHandoverRoutesByCase(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	ref := fx.transfer.Reference
	if _, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "handover"); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(ref), "", "accept"), http.StatusOK)
	assertLifecycleRoutes(t, fx.s, []lifecycleRoute{
		{transferTarget, ref, ActionTransferCaseOpened, "unassigned", TransferStatePending},
		{transferTarget, ref, ActionTransferHandedOver, TransferStatePending, TransferStateTransferred},
		{transferTarget, ref, ActionTransferAccepted, TransferStateTransferred, TransferStateAccepted},
	})
}

func assertLifecycleRoutes(t *testing.T, s *testServer, routes []lifecycleRoute) {
	t.Helper()
	registry := delivery.NewRegistry()
	registered := map[string]bool{}
	receiver := delivery.NewLocalReceiver(s.store, s.clock)
	for _, r := range routes {
		if registered[r.action] {
			continue
		}
		registered[r.action] = true
		assertLifecycleRollback(t, s, r)
		err := registry.Register(delivery.Destination{
			ID:            r.action,
			Subscriptions: []delivery.Subscription{{TargetKind: r.kind, EventType: outbox.EventType(r.action)}},
			Grant:         auth.Principal{Fields: []string{"*"}},
			Sender:        delivery.NewReceiverSender(receiver),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	dispatcher := delivery.NewDispatcher(s.store, s.clock, e4iDeliveryConfig(), registry)
	for _, want := range []int{len(routes), 0} {
		result, err := dispatcher.DispatchDue(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		requireEqual(t, "acknowledgements", result.Acknowledged, want)
		for _, r := range routes {
			event := e9aEvent(t, s, r.action, r.subject)
			requireEqual(t, r.action, event.SpecVersion, outbox.SpecVersion)
			requireEqual(t, r.action, event.Data.TargetKind, r.kind)
			requireEqual(t, r.action, event.Data.PreviousState, r.from)
			requireEqual(t, r.action, event.Data.NextState, r.to)
			requireTrue(t, "revision", event.Data.Revision > 0)
			requireEqual(t, "delivered before replay", scalarInt(t, s.store, "SELECT count(*) FROM receiver_applied_change WHERE receiver=$1 AND event_id=$2", r.action, event.ID), int64(1))
			if err := receiver.Receive(t.Context(), r.action, event); err != nil {
				t.Fatal(err)
			}
			requireEqual(t, r.action, scalarInt(t, s.store, "SELECT count(*) FROM receiver_applied_change WHERE receiver=$1 AND event_id=$2 AND subject=$3 AND event_type=$4", r.action, event.ID, r.subject, outbox.EventType(r.action)), int64(1))
		}
	}
}

func assertLifecycleRollback(t *testing.T, s *testServer, r lifecycleRoute) {
	t.Helper()
	before := lifecycleCounts(t, s)
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := s.svc.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
			Target: r.subject, TargetKind: r.kind, TargetRevision: 99, Action: r.action,
			PreviousState: r.from, NextState: r.to, Actor: "principal-checker-a", Office: "A",
			Channel: channelStaff, Outcome: outcomeSuccess, Purpose: purposeDecision, CorrelationReference: "rollback",
		}); err != nil {
			return err
		}
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	requireEqual(t, r.action, lifecycleCounts(t, s), before)
}

// Application and maintenance share the application state machine. Exercise
// every declared edge through the same transactional writer as the journeys.
func TestE14uTransitionInventoryRoutes(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	var routes []lifecycleRoute
	for _, machine := range []struct {
		prefix, kind string
		edges        map[string]map[string]Event
	}{
		{"draft-", audit.TargetKindApplication, transitionTable},
		{"typereg-", audit.TargetKindTypeRegistration, typeRegistrationTransitions},
		{"taxpayer-", audit.TargetKindTaxpayer, taxpayerStatusTransitions},
	} {
		for from, edges := range machine.edges {
			for to, event := range edges {
				routes = append(routes, lifecycleRoute{machine.kind, machine.prefix + from + "-" + to, event.Action, from, to})
			}
		}
	}
	routes = append(routes, lifecycleRoute{successionPurpose, "succession-example", "succession_approved", successionPending, StateApproved})
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		for _, r := range routes {
			if err := s.svc.writeHistory(ctx, tx, historyInput{
				target: r.subject, revision: 1, action: r.action, previous: r.from, next: r.to, changed: []string{fieldState},
				actor: "principal-checker-a", office: "A", purpose: purposeDecision, channel: channelStaff, requestID: "inventory",
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertLifecycleRoutes(t, s, routes)
}

func TestE14uTransitionGuards(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		transition       func(string, string) (Event, bool)
		from, to, action string
	}{
		{Transition, StateDraft, TaxpayerStatusDeregistered, ""},
		{Transition, StateDraft, StateCompleted, ""},
		{Transition, StateReturned, StateDraft, ActionRevision},
		{Transition, StateApproved, StateCompleted, ActionCompleted},
		{TypeRegistrationTransition, TypeRegistrationStatePending, TypeRegistrationStateActive, ""},
		{TypeRegistrationTransition, TypeRegistrationStateApproved, TypeRegistrationStateActive, ActionTypeRegistrationActivated},
		{TypeRegistrationTransition, TypeRegistrationStateClosed, TypeRegistrationStateActive, ""},
		{TaxpayerStatusTransition, StateDraft, TaxpayerStatusDeregistered, ""},
		{TaxpayerStatusTransition, TaxpayerStatusActive, TaxpayerStatusMerged, actionTakenOver},
		{TaxpayerStatusTransition, TaxpayerStatusMerged, TaxpayerStatusActive, ""},
	} {
		event, ok := row.transition(row.from, row.to)
		requireEqual(t, row.from+" to "+row.to, ok, row.action != "")
		requireEqual(t, "action", event.Action, row.action)
	}
}
