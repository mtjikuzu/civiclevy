package filing

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func openF3cInternalFilingStore(t *testing.T) *store.Store {
	t.Helper()
	base := storetest.MigratedURL(t)
	ctx := t.Context()
	registry, err := store.New(ctx, base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	t.Cleanup(registry.Close)
	if err := registry.Init(ctx); err != nil {
		t.Fatalf("apply registry migrations: %v", err)
	}
	st, err := store.New(ctx, base,
		store.WithSchema(Schema),
		store.WithRuntimeRole(RuntimeRole),
		store.WithVersionTable(VersionTable),
		store.WithMigrations(Migrations()),
		store.WithFilingSchemaBootstrap(),
	)
	if err != nil {
		t.Fatalf("open filing store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(ctx); err != nil {
		t.Fatalf("apply filing migrations: %v", err)
	}
	return st
}

func TestF3cCessationGuardsAndErrors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	pack, err := countrypack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if err := (&ViewProjector{}).applyCessation(t.Context(), nil,
		Event{}, inboxPayload{EffectiveDate: "2026-09-18"}, false); err == nil {
		t.Fatal("applyCessation without pack = nil error")
	}
	assertF3cCessationDateErrors(t, pack, now)
	st := openF3cInternalFilingStore(t)
	assertF3cCessationDatabaseErrors(t, st, pack, now)
	assertF3cCessationGuards(t, st, now)
}

func assertF3cCessationDateErrors(t *testing.T, pack *countrypack.Pack, now time.Time) {
	t.Helper()
	badZone := *pack
	badZone.Timezone = "not/a/real-zone"
	if _, _, err := (&ViewProjector{pack: &badZone, clock: clock.NewFixedClock(now)}).
		cessationDates(Event{Time: now}, "2026-09-18"); err == nil {
		t.Fatal("cessationDates with unusable zone = nil error")
	}
	projector := &ViewProjector{pack: pack, clock: clock.NewFixedClock(now)}
	if _, _, err := projector.cessationDates(Event{Time: now}, "not-a-day"); err == nil {
		t.Fatal("cessationDates with invalid cessation day = nil error")
	}
	fallback := *pack
	fallback.Filing.FinalReturn.DueIntervalDays = 0
	closing, due, err := (&ViewProjector{pack: &fallback, clock: clock.NewFixedClock(now)}).
		cessationDates(Event{}, "2026-09-18")
	if err != nil || closing != "2026-09-19" || due != "2026-09-30" {
		t.Fatalf("cessationDates fallback = %q/%q/%v, want 2026-09-19/2026-09-30", closing, due, err)
	}
}

func assertF3cCessationDatabaseErrors(t *testing.T, st interface {
	WithTx(context.Context, func(context.Context, pgx.Tx) error) error
}, pack *countrypack.Pack, now time.Time,
) {
	t.Helper()
	projector := &ViewProjector{pack: pack, clock: clock.NewFixedClock(now)}
	view := RegistrationView{RegistrationReference: "typereg-f3c-errors", Revision: 2}
	event := Event{ID: "evt-f3c-errors", Type: EventTypeTypeStatusProposed, Time: now}
	payload := inboxPayload{RegistrationReference: view.RegistrationReference,
		EffectiveDate: "2026-09-18"}
	err := st.WithTx(t.Context(), func(txCtx context.Context, tx pgx.Tx) error {
		ctx, cancel := context.WithCancel(txCtx)
		cancel()
		final := cessationObligation{reference: "obligation-error", periodStart: "2026-09-01",
			periodEnd: "2026-10-01", state: ObligationScheduled, revision: 1}
		effect := cessationEffect{
			sourceEvent: event.ID, actor: lifecycleActor,
			closingDay: "2026-09-19", dueDate: "2026-10-20", now: now,
		}
		checks := []error{
			projector.applyCessation(ctx, tx, event, payload, false),
			clipRegistrationObligations(ctx, tx, view, payload.EffectiveDate, effect),
			func() error {
				_, _, err := lockCessationObligation(ctx, tx, view.RegistrationReference, "2026-09-18")
				return err
			}(),
			lockLaterObligationsCall(ctx, tx, view.RegistrationReference),
			cancelLaterObligations(ctx, tx, view, final.periodStart, effect),
			flagFinalPeriodMismatch(ctx, tx, final, now),
			clipFinalObligation(ctx, tx, view, final, effect),
			cancelCessationObligation(ctx, tx, view, cancellableObligation{
				reference: final.reference, state: ObligationScheduled, revision: 1,
			}, effect),
			appendMovedObligationHistory(ctx, tx, obligationHistoryMove{
				reference: final.reference, fromState: ObligationScheduled,
				toState: ObligationScheduled, cause: obligationCauseFinalPeriod,
				sourceEvent: event.ID, actor: lifecycleActor, now: now,
			}),
		}
		for i, err := range checks {
			if err == nil {
				t.Fatalf("canceled cessation query %d returned nil error", i)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("run canceled cessation checks: %v", err)
	}
}

func lockLaterObligationsCall(ctx context.Context, tx pgx.Tx, registration string) error {
	_, err := lockLaterObligations(ctx, tx, registration, "2026-09-01")
	return err
}

func assertF3cCessationGuards(t *testing.T, st interface {
	WithTx(context.Context, func(context.Context, pgx.Tx) error) error
}, now time.Time,
) {
	t.Helper()
	view := RegistrationView{RegistrationReference: "typereg-f3c-guards", Revision: 1}
	for _, final := range []cessationObligation{
		{finalPeriod: true},
		{state: ObligationCancelled},
		{state: obligationStateWaived},
	} {
		effect := cessationEffect{
			sourceEvent: "evt", actor: "actor",
			closingDay: "2026-09-19", dueDate: "2026-10-20", now: now,
		}
		if err := applyCessationFinal(t.Context(), nil, view, final, effect); err != nil {
			t.Fatalf("applyCessationFinal skipped state %+v error = %v", final, err)
		}
	}
	if err := flagFinalPeriodMismatch(t.Context(), nil, cessationObligation{
		reviewFlag: ReviewFlagFinalPeriodMismatch,
	}, now); err != nil {
		t.Fatalf("flagFinalPeriodMismatch already flagged = %v", err)
	}
	if !obligationFiled("return-1", "") || !obligationFiled("", obligationStateFiled) ||
		obligationFiled("", ObligationScheduled) {
		t.Fatal("obligationFiled classification failed")
	}
	final := cessationObligation{reference: "missing-f3c", periodStart: "2026-09-01",
		periodEnd: "2026-10-01", state: ObligationScheduled, revision: 1}
	effect := cessationEffect{
		sourceEvent: "evt", actor: "actor",
		closingDay: "2026-09-19", dueDate: "2026-10-20", now: now,
	}
	updates := []struct {
		name string
		run  func(context.Context, pgx.Tx) error
	}{
		{"flag mismatch", func(ctx context.Context, tx pgx.Tx) error {
			return flagFinalPeriodMismatch(ctx, tx, final, now)
		}},
		{"clip final", func(ctx context.Context, tx pgx.Tx) error {
			return clipFinalObligation(ctx, tx, view, final, effect)
		}},
		{"cancel cessation", func(ctx context.Context, tx pgx.Tx) error {
			return cancelCessationObligation(ctx, tx, view, cancellableObligation{
				reference: final.reference, state: ObligationScheduled, revision: 1,
			}, effect)
		}},
	}
	for _, update := range updates {
		err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return update.run(ctx, tx)
		})
		if err == nil {
			t.Fatalf("concurrent cessation update %s returned nil error", update.name)
		}
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, found, err := lockCessationObligation(ctx, tx, "missing-f3c", "2026-09-18"); err != nil || found {
			t.Fatalf("lockCessationObligation missing = found %v err %v", found, err)
		}
		return clipRegistrationObligations(ctx, tx, view, "2026-09-18", effect)
	}); err != nil {
		t.Fatalf("run locked cessation updates: %v", err)
	}
}
