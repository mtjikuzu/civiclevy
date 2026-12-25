package filing

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func TestF3eClosureGuardsAndDatabaseErrors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	st := openF3cInternalFilingStore(t)
	projector := &ViewProjector{clock: clock.NewFixedClock(now)}
	view := RegistrationView{
		RegistrationReference: "typereg-f3e-errors", ParentState: "active",
		State: "active", EffectiveEnd: "", Revision: 2,
	}
	event := Event{ID: "evt-f3e-errors", Type: EventTypeTypeRegistrationClosed, Time: now}
	payload := inboxPayload{RegistrationReference: view.RegistrationReference,
		EffectiveDate: "2026-09-30"}
	err := st.WithTx(t.Context(), func(txCtx context.Context, tx pgx.Tx) error {
		ctx, cancel := context.WithCancel(txCtx)
		cancel()
		checks := []error{
			projector.applyClosure(ctx, tx, event, payload, false),
			func() error {
				_, err := closeRegistrationView(ctx, tx, view, event, payload, now, false)
				return err
			}(),
			finalizeClosureCancellations(ctx, tx, view.RegistrationReference),
			func() error {
				_, err := lockObligationsAfterDay(ctx, tx, view.RegistrationReference, payload.EffectiveDate)
				return err
			}(),
			cancelAfterClosure(ctx, tx, view, lifecycleAction{
				sourceEvent: event.ID, actor: lifecycleActor,
				day: payload.EffectiveDate, now: now,
			}),
		}
		for i, err := range checks {
			if err == nil {
				t.Fatalf("canceled closure query %d returned nil error", i)
			}
		}
		// With no matching views or obligations these calls are clean no-ops.
		clean := &ViewProjector{clock: clock.NewFixedClock(now)}
		if err := clean.applyClosure(txCtx, tx, event, payload, false); err != nil {
			return err
		}
		if err := finalizeClosureCancellations(txCtx, tx, "missing-f3e"); err != nil {
			return err
		}
		obligations, err := lockObligationsAfterDay(txCtx, tx, "missing-f3e", "2026-09-30")
		if err != nil || len(obligations) != 0 {
			t.Fatalf("lock missing closure obligations = %v, %v", obligations, err)
		}
		updated, err := closeRegistrationView(txCtx, tx, view, event, payload, now, false)
		if err != nil || updated.State != registrationStateClosed ||
			updated.EffectiveEnd != "2026-09-30" || updated.Revision != view.Revision+1 {
			t.Fatalf("closeRegistrationView = %+v, %v", updated, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("run closure database checks: %v", err)
	}
}

func TestF3eCloseRegistrationViewKeepsTerminalState(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	st := openF3cInternalFilingStore(t)
	event := Event{ID: "evt-f3e-repeat", Type: EventTypeTaxpayerDeregistered, Time: now}
	payload := inboxPayload{TaxpayerReference: "taxpayer-f3e", EffectiveDate: "2026-09-30",
		NextState: "deregistered"}
	view := RegistrationView{
		RegistrationReference: "typereg-f3e-view", ParentState: "deregistered",
		State: registrationStateClosed, EffectiveEnd: "2026-09-30", Revision: 3,
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		updated, err := closeRegistrationView(ctx, tx, view, event, payload, now, true)
		if err != nil {
			return err
		}
		if updated != view {
			t.Fatalf("already closed view changed = %+v, want %+v", updated, view)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("close already closed view: %v", err)
	}
}
