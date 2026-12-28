package filing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/calendar"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

var f3gInternalNow = time.Date(2026, time.October, 10, 9, 0, 0, 0, time.UTC)

func f3gInternalPack(t *testing.T, mutate func(*countrypack.ReturnType)) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(f3gInternalNow))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	for i := range pack.Filing.ReturnTypes {
		if pack.Filing.ReturnTypes[i].Code == "vat_monthly" {
			mutate(&pack.Filing.ReturnTypes[i])
			return pack
		}
	}
	t.Fatal("reference pack has no vat_monthly return type")
	return nil
}

func f3gInternalView() RegistrationView {
	return RegistrationView{
		RegistrationReference: "typereg-f3g-internal",
		TaxpayerReference:     "taxpayer-1",
		TaxType:               "vat",
		EffectiveStart:        "2026-07-01",
		Frequency:             "monthly",
		FiscalYearEnd:         "12-31",
		State:                 "active",
		ParentState:           "active",
		ViewState:             ViewReady,
		Revision:              1,
		LearnedAt:             f3gInternalNow,
	}
}

func TestF3gStartComparisonPeriodsRefusesInvalidDueRuleAndGrace(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*countrypack.ReturnType)
	}{
		{name: "invalid due rule", mutate: func(rt *countrypack.ReturnType) {
			rt.DueRule = countrypack.DueRule{Kind: "unknown"}
		}},
		{name: "negative grace", mutate: func(rt *countrypack.ReturnType) {
			rt.BackPeriodGraceDays = -1
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pack := f3gInternalPack(t, tc.mutate)
			if _, err := startComparisonPeriods(f3gInternalView(), pack, "2026-10-10", "2026-10-10"); err == nil {
				t.Fatalf("startComparisonPeriods(%s) = nil error, want error", tc.name)
			}
		})
	}
}

func TestF3gDeriveRefusesNegativeGraceAndInvalidLearningDay(t *testing.T) {
	t.Parallel()
	pack := f3gInternalPack(t, func(rt *countrypack.ReturnType) {
		rt.BackPeriodGraceDays = -1
	})
	if _, err := DeriveObligations(f3gInternalView(), pack, "2026-10-10"); err == nil {
		t.Fatal("DeriveObligations with negative grace = nil error, want error")
	}
	due := calendar.DueDates{
		OpensOn: "2026-09-01", StatutoryDueDate: "2026-09-20", EffectiveDueDate: "2026-09-21",
	}
	if _, err := backPeriodDueDate(due, 0, "not-a-day"); err == nil {
		t.Fatal("backPeriodDueDate with invalid learned day = nil error, want error")
	}
}

func TestF3gLearnedLocalDayFallsBackAndChoosesEarlierDay(t *testing.T) {
	t.Parallel()
	pack := f3gInternalPack(t, func(*countrypack.ReturnType) {})
	if got := learnedLocalDay(pack, time.Time{}, "2026-10-10"); got != "2026-10-10" {
		t.Fatalf("learnedLocalDay(zero time) = %q, want fallback", got)
	}
	badZone := *pack
	badZone.Timezone = "Not/AZone"
	if got := learnedLocalDay(&badZone, f3gInternalNow, "2026-10-10"); got != "2026-10-10" {
		t.Fatalf("learnedLocalDay(bad zone) = %q, want fallback", got)
	}
	earlier := time.Date(2026, time.October, 1, 9, 0, 0, 0, time.UTC)
	if got := learnedLocalDay(pack, earlier, "2026-10-10"); got != "2026-10-01" {
		t.Fatalf("learnedLocalDay(earlier event) = %q, want 2026-10-01", got)
	}
	later := time.Date(2026, time.October, 11, 9, 0, 0, 0, time.UTC)
	if got := learnedLocalDay(pack, later, "2026-10-10"); got != "2026-10-10" {
		t.Fatalf("learnedLocalDay(later event) = %q, want fallback", got)
	}
}

type f3gStubTx struct {
	pgx.Tx
	exec     func(context.Context, string, ...any) (pgconn.CommandTag, error)
	queryRow func(context.Context, string, ...any) pgx.Row
}

func (t f3gStubTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if t.exec != nil {
		return t.exec(ctx, sql, args...)
	}
	return pgconn.CommandTag{}, nil
}

func (t f3gStubTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if t.queryRow != nil {
		return t.queryRow(ctx, sql, args...)
	}
	return nil
}

type f3gStubRow struct {
	value int
	err   error
}

func (r f3gStubRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	pointer, ok := dest[0].(*int)
	if !ok {
		return errors.New("unexpected scan destination")
	}
	*pointer = r.value
	return nil
}

func TestF3gStoreObligationPropagatesOpenFailure(t *testing.T) {
	t.Parallel()
	openErr := errors.New("update obligation failed")
	calls := 0
	tx := f3gStubTx{exec: func(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
		calls++
		if calls < 3 {
			return pgconn.NewCommandTag("INSERT 0 1"), nil
		}
		return pgconn.CommandTag{}, openErr
	}}
	_, err := storeObligation(t.Context(), tx, ReconcileInput{
		View: RegistrationView{RegistrationReference: "typereg-f3g"}, SourceEvent: "evt-f3g",
		Actor: "actor", Now: f3gInternalNow,
	}, Obligation{Reference: "obligation-f3g", State: ObligationOpen})
	if !errors.Is(err, openErr) {
		t.Fatalf("storeObligation error = %v, want open failure", err)
	}
}

func TestF3gOpenDerivedObligationRefusesChangedStateAndQueryFailure(t *testing.T) {
	t.Parallel()
	changed := f3gStubTx{exec: func(context.Context, string, ...any) (pgconn.CommandTag, error) {
		return pgconn.NewCommandTag("UPDATE 0"), nil
	}}
	if err := openDerivedObligation(t.Context(), changed, "obligation-f3g", "evt", "actor", f3gInternalNow); err == nil {
		t.Fatal("openDerivedObligation with no updated row = nil error, want error")
	}
	queryErr := errors.New("query failed")
	queryFails := f3gStubTx{
		exec: func(context.Context, string, ...any) (pgconn.CommandTag, error) {
			return pgconn.NewCommandTag("UPDATE 1"), nil
		},
		queryRow: func(context.Context, string, ...any) pgx.Row {
			return f3gStubRow{err: queryErr}
		},
	}
	if err := openDerivedObligation(t.Context(), queryFails, "obligation-f3g", "evt", "actor", f3gInternalNow); !errors.Is(err, queryErr) {
		t.Fatalf("openDerivedObligation query error = %v, want query failure", err)
	}
}
