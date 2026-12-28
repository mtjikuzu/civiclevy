package filing

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestF3dRestorationGuardsAndErrors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if err := (&ViewProjector{}).applyRestoration(t.Context(), nil, Event{},
		inboxPayload{EffectiveDate: "2026-09-20"}, false); err == nil {
		t.Fatal("applyRestoration without pack = nil error")
	}
	assertF3dDateErrors(t, pack)
	assertF3dOutcomeGuards(t)
	st := openF3cInternalFilingStore(t)
	assertF3dDatabaseErrors(t, st, pack, now)
}

func assertF3dDateErrors(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	if _, err := restorationDates(nil, "vat_monthly", "2026-09-01", "2026-10-01"); err == nil {
		t.Fatal("restorationDates without pack = nil error")
	}
	if _, err := restorationDates(pack, "missing_return", "2026-09-01", "2026-10-01"); err == nil {
		t.Fatal("restorationDates unknown return type = nil error")
	}
	if _, err := restorationDates(pack, "vat_monthly", "2026-10-01", "2026-09-01"); err == nil {
		t.Fatal("restorationDates reversed period = nil error")
	}
	dates, err := restorationDates(pack, "vat_monthly", "2026-09-01", "2026-10-01")
	if err != nil || dates.opensOn != "2026-10-01" || dates.statutoryDueDate != "2026-10-20" {
		t.Fatalf("restorationDates = %+v, %v", dates, err)
	}
}

func assertF3dOutcomeGuards(t *testing.T) {
	t.Helper()
	filed := restorationObligation{
		filedReturn: "return-1", state: ObligationScheduled, reviewFlag: "old",
	}
	state, flag := restoredPeriodOutcome(filed, "2026-10-01", "2026-10-20", "2026-09-20")
	if state != obligationStateFiled || flag != ReviewFlagFinalPeriodMismatch {
		t.Fatalf("filed outcome = %s/%s, want filed/%s",
			state, flag, ReviewFlagFinalPeriodMismatch)
	}
	open := restorationObligation{state: ObligationScheduled, reviewFlag: "old"}
	state, flag = restoredPeriodOutcome(open, "2026-10-01", "2026-10-20", "2026-10-15")
	if state != ObligationOpen || flag != "old" {
		t.Fatalf("live outcome = %s/%s, want open/old", state, flag)
	}
}

func assertF3dDatabaseErrors(t *testing.T, st interface {
	WithTx(context.Context, func(context.Context, pgx.Tx) error) error
}, pack *countrypack.Pack, now time.Time,
) {
	t.Helper()
	projector := &ViewProjector{pack: pack, clock: clock.NewFixedClock(now)}
	view := RegistrationView{RegistrationReference: "typereg-f3d-errors", Revision: 2}
	event := Event{ID: "evt-f3d-errors", Type: EventTypeTypeStatusRejected, Time: now}
	payload := inboxPayload{RegistrationReference: view.RegistrationReference,
		EffectiveDate: "2026-09-20"}
	clipped := restorationObligation{
		reference: "missing-f3d", returnType: "vat_monthly",
		periodStart:      "2026-09-01",
		effectiveDueDate: "2026-10-20", originalPeriodEnd: "2026-10-01",
		originalDueDate: "2026-10-20", state: ObligationScheduled, revision: 1,
	}
	action := restorationAction{
		sourceEvent: event.ID, actor: lifecycleActor, day: "2026-09-20", now: now,
	}
	err := st.WithTx(t.Context(), func(txCtx context.Context, tx pgx.Tx) error {
		ctx, cancel := context.WithCancel(txCtx)
		cancel()
		checks := []error{
			projector.applyRestoration(ctx, tx, event, payload, false),
			projector.restoreRegistrationObligations(ctx, tx, view, action),
			func() error {
				_, err := lockClippedObligations(ctx, tx, view.RegistrationReference)
				return err
			}(),
			func() error {
				_, err := lockCessationCancelledObligations(ctx, tx, view.RegistrationReference)
				return err
			}(),
			projector.restoreClippedObligation(ctx, tx, view, clipped, action),
			appendMovedObligationHistory(ctx, tx, obligationHistoryMove{
				reference: clipped.reference, fromState: ObligationScheduled,
				toState: ObligationScheduled, cause: obligationCauseRestoration,
				sourceEvent: event.ID, actor: lifecycleActor, now: now,
			}),
		}
		for i, err := range checks {
			if err == nil {
				t.Fatalf("canceled restoration query %d returned nil error", i)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("run canceled restoration checks: %v", err)
	}
	assertF3dConcurrentRestore(t, st, projector, view, clipped, action)
}

func assertF3dConcurrentRestore(t *testing.T, st interface {
	WithTx(context.Context, func(context.Context, pgx.Tx) error) error
}, projector *ViewProjector, view RegistrationView, clipped restorationObligation,
	action restorationAction,
) {
	t.Helper()
	unknown := clipped
	unknown.returnType = "missing_return"
	noDue := clipped
	noDue.originalDueDate = ""
	cases := []struct {
		name       string
		obligation restorationObligation
	}{
		{"missing obligation", clipped},
		{"unknown return type", unknown},
		{"missing saved due date", noDue},
	}
	for _, tc := range cases {
		err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return projector.restoreClippedObligation(ctx, tx, view, tc.obligation, action)
		})
		if err == nil {
			t.Fatalf("restoreClippedObligation %s returned nil error", tc.name)
		}
	}
}
