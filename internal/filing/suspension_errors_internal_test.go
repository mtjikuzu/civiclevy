package filing

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestF3bLifecycleFiltersAndRevisionDefaults(t *testing.T) {
	t.Parallel()
	periods := []ComparisonPeriod{{Start: "2026-11-01", End: "2026-12-01"}}
	if got := filterEndingAfter(periods, ""); len(got) != 1 || got[0] != periods[0] {
		t.Fatalf("filterEndingAfter empty day = %+v, want %+v", got, periods)
	}
	if got := obligationEventRevision(RegistrationView{}); got != 1 {
		t.Fatalf("obligationEventRevision zero view = %d, want 1", got)
	}
}

func TestF3bLifecycleQueryErrorsArePropagated(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	view := RegistrationView{
		RegistrationReference: "typereg-error", State: registrationStateActive,
		ParentState: registrationStateActive, ViewState: ViewReady, Revision: 2,
	}
	payload := inboxPayload{RegistrationReference: "typereg-error", TaxpayerReference: "taxpayer-error", EffectiveDate: "2026-08-10"}
	event := Event{ID: "evt-error", Type: EventTypeTypeRegistrationSuspended}
	err := st.WithTx(t.Context(), func(txCtx context.Context, tx pgx.Tx) error {
		ctx, cancel := context.WithCancel(txCtx)
		defer cancel()
		cancel()
		checks := []error{
			(&ViewProjector{}).applyLifecycle(ctx, tx, event, payload, true),
			func() error {
				_, err := lifecycleViews(ctx, tx, payload, false)
				return err
			}(),
			func() error {
				_, err := lifecycleViews(ctx, tx, payload, true)
				return err
			}(),
			func() error {
				_, err := updateLifecycleView(ctx, tx, view, lifecycleUpdate{
					event: event, payload: payload, suspend: true, now: now,
				})
				return err
			}(),
			cancelSuspendedObligations(ctx, tx, view, event.ID, lifecycleActor, "2026-08-10", now),
			restoreSuspendedObligations(ctx, tx, view, lifecycleAction{
				sourceEvent: event.ID, actor: lifecycleActor, day: "2026-11-05", now: now,
			}),
			cancelSuspendedObligation(ctx, tx, view, cancellableObligation{
				reference: "obligation-error", state: ObligationScheduled, revision: 1,
			}, event.ID, lifecycleActor, now),
			restoreSuspendedObligation(ctx, tx, view, restorableObligation{
				reference: "obligation-error", opensOn: "2026-11-01",
				effectiveDue: "2026-12-21", revision: 2,
			}, lifecycleAction{
				sourceEvent: event.ID, actor: lifecycleActor, day: "2026-11-05", now: now,
			}),
			appendMovedObligationHistory(ctx, tx, obligationHistoryMove{
				reference: "obligation-error", fromState: ObligationCancelled,
				toState: ObligationScheduled, cause: obligationCauseResumption,
				sourceEvent: event.ID, actor: lifecycleActor, now: now,
			}),
			publishObligationCancelled(ctx, tx, view, "obligation-error", event.ID, now),
			(&ViewProjector{}).resumeRegistration(ctx, tx, view, event.ID, lifecycleActor, "2026-11-05", now),
		}
		for i, err := range checks {
			if err == nil {
				t.Fatalf("canceled query %d returned nil error", i)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("run canceled lifecycle checks: %v", err)
	}
}
