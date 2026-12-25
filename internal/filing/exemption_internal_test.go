package filing

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestF3jExemptionAndDormancyErrorBranches(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	now := time.Date(2027, 8, 10, 12, 0, 0, 0, time.UTC)
	view := RegistrationView{
		RegistrationReference: "typereg-error", TaxpayerReference: "taxpayer-error",
		TaxType: "vat", State: registrationStateActive, ParentState: registrationStateActive,
		ViewState: ViewReady, Revision: 1,
	}
	payload := inboxPayload{
		RegistrationReference: "typereg-error", TaxpayerReference: "taxpayer-error",
		TaxType: "vat", EffectiveDate: "2027-08-10",
		Action: "accreditation_status_approved", NextState: "active",
	}
	event := Event{ID: "evt-error", Type: EventTypeAccreditationStatusApproved}
	pack, err := countrypack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if err := st.WithTx(t.Context(), func(txCtx context.Context, tx pgx.Tx) error {
		ctx, cancel := context.WithCancel(txCtx)
		defer cancel()
		cancel()
		checks := []error{
			(&ViewProjector{}).applyAccreditation(ctx, tx, event, payload),
			(&ViewProjector{}).applyDormant(ctx, tx, event, payload),
			func() error {
				_, err := accreditationViews(ctx, tx, payload)
				return err
			}(),
			func() error {
				_, err := accreditationViews(ctx, tx, inboxPayload{TaxpayerReference: "taxpayer-error"})
				return err
			}(),
			func() error {
				_, err := accreditationViewByRegistration(ctx, tx, payload)
				return err
			}(),
			func() error {
				_, err := updateExemptionView(ctx, tx, view, event.ID, "2027-08-10", true, now)
				return err
			}(),
			func() error {
				_, err := updateExemptionView(ctx, tx, RegistrationView{
					RegistrationReference: "typereg-error", Exempt: true,
				}, event.ID, "2027-08-10", true, now)
				return err
			}(),
			func() error {
				_, err := updateDormantView(ctx, tx, view, event.ID, "2027-08-10", now)
				return err
			}(),
			func() error {
				_, err := updateDormantView(ctx, tx, RegistrationView{
					RegistrationReference: "typereg-error", ParentState: parentStateDormant, Dormant: true,
				}, event.ID, "2027-08-10", now)
				return err
			}(),
			cancelExemptObligations(ctx, tx, view, event.ID, lifecycleActor, "2027-08-10", now),
			cancelExemptObligation(ctx, tx, view, cancellableObligation{
				reference: "obligation-error", state: ObligationScheduled, revision: 1,
			}, event.ID, lifecycleActor, now),
			(&ViewProjector{pack: pack}).restoreExemptObligations(ctx, tx, view,
				event.ID, lifecycleActor, "2027-08-10", now),
			waiveDormantObligations(ctx, tx, view, dormantWaiver{
				sourceEvent: event.ID, actor: lifecycleActor, day: "2027-08-10",
				pack: pack, now: now,
			}),
			func() error {
				_, err := lockDormantObligations(ctx, tx, "typereg-error")
				return err
			}(),
			waiveDormantObligation(ctx, tx, dormantObligation{
				reference: "obligation-error", state: ObligationScheduled, revision: 1,
			}, event.ID, lifecycleActor, now),
		}
		for i, err := range checks {
			if err == nil {
				t.Fatalf("canceled query %d returned nil error", i)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("run canceled exemption checks: %v", err)
	}
}

type zeroRowsTx struct {
	pgx.Tx
}

func (zeroRowsTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("UPDATE 0"), nil
}

func TestF3jExemptionStaleRevisionAndNilEligibilityEdges(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	now := time.Date(2027, 8, 10, 12, 0, 0, 0, time.UTC)
	view := RegistrationView{RegistrationReference: "typereg-missing"}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := cancelExemptObligation(ctx, zeroRowsTx{tx}, view, cancellableObligation{
			reference: "obligation-missing", state: ObligationScheduled, revision: 1,
		}, "evt", lifecycleActor, now); err == nil {
			t.Fatal("missing exempt obligation cancel accepted")
		}
		if err := waiveDormantObligation(ctx, zeroRowsTx{tx}, dormantObligation{
			reference: "obligation-missing", state: ObligationScheduled, revision: 1,
		}, "evt", lifecycleActor, now); err == nil {
			t.Fatal("missing dormant obligation waive accepted")
		}
		return nil
	}); err != nil {
		t.Fatalf("run stale revision checks: %v", err)
	}
	if nilEligibleReturnType(nil, "vat_monthly", "2027-01-01") {
		t.Fatal("nil pack reported a nil-eligible return type")
	}
	pack, err := countrypack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if !nilEligibleReturnType(pack, "vat_monthly", "2036-01-01") {
		t.Fatal("fallback definition scan missed nil-eligible vat_monthly")
	}
	if !nilEligibleReturnType(pack, "paye_monthly", "2027-01-01") {
		t.Fatal("PAYE with a form definition did not report nil-eligible")
	}
	if nilEligibleReturnType(pack, "unknown_return", "2027-01-01") {
		t.Fatal("unknown return type reported nil-eligible")
	}
}
