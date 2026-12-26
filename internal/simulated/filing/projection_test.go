package filing

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type projectionTx struct{ pgx.Tx }

func TestLocalScheduleProjectionOpenedThrough(t *testing.T) {
	t.Parallel()
	projection := NewLocalScheduleProjection()
	opened := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	requireNoError(t, projection.SeedOpenedPeriod("reg-1", "2026-06-01"), "seed June")
	requireNoError(t, projection.SeedOpenedPeriod("reg-1", "2026-08-01"), "seed August")
	requireNoError(t, projection.SeedOpenedPeriod("reg-1", "2026-07-01"), "seed July")

	got, err := projection.OpenedThrough(t.Context(), projectionTx{}, "reg-1")
	requireNoError(t, err, "opened period")
	requireThat(t, got.Equal(opened), "opened = %v, want %v", got, opened)

	got, err = projection.OpenedThrough(t.Context(), projectionTx{}, "missing")
	requireNoError(t, err, "no opened period")
	requireThat(t, got.IsZero(), "no opened period = %v, want zero", got)

	_, err = projection.OpenedThrough(t.Context(), nil, "reg-1")
	requireErrorContains(t, err, "transaction unavailable")
	_, err = projection.OpenedThrough(t.Context(), projectionTx{}, "")
	requireErrorContains(t, err, "registration unavailable")

	var zero *LocalScheduleProjection
	got, err = zero.OpenedThrough(t.Context(), projectionTx{}, "reg-1")
	requireNoError(t, err, "nil projection")
	requireThat(t, got.IsZero(), "nil projection = %v, want zero", got)

	var zeroValue LocalScheduleProjection
	requireNoError(t, zeroValue.SeedOpenedPeriod("reg-1", "2026-06-01"), "zero-value seed")
	got, err = zeroValue.OpenedThrough(t.Context(), projectionTx{}, "reg-1")
	requireNoError(t, err, "zero-value opened period")
	requireThat(t, got.Equal(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)), "zero-value opened = %v", got)

	requireErrorContains(t, zero.SeedOpenedPeriod("reg-1", "2026-06-01"), "projection unavailable")
	requireErrorContains(t, projection.SeedOpenedPeriod("", "2026-06-01"), "registration unavailable")
	requireErrorContains(t, projection.SeedOpenedPeriod("reg-1", "bad-day"), "seed opened filing period")
}
