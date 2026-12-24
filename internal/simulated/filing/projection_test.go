package filing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type projectionTx struct {
	pgx.Tx
	row pgx.Row
}

func (tx projectionTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return tx.row
}

type projectionRow struct {
	value time.Time
	err   error
}

func (r projectionRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*(dest[0].(*time.Time)) = r.value
	return nil
}

func TestLocalScheduleProjectionOpenedThrough(t *testing.T) {
	t.Parallel()
	projection := NewLocalScheduleProjection()
	opened := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	got, err := projection.OpenedThrough(t.Context(), projectionTx{row: projectionRow{value: opened}}, "reg-1")
	requireNoError(t, err, "opened period")
	requireThat(t, got.Equal(opened), "opened = %v, want %v", got, opened)

	got, err = projection.OpenedThrough(t.Context(), projectionTx{row: projectionRow{err: pgx.ErrNoRows}}, "reg-1")
	requireNoError(t, err, "no opened period")
	requireThat(t, got.IsZero(), "no opened period = %v, want zero", got)

	boom := errors.New("projection unavailable")
	_, err = projection.OpenedThrough(t.Context(), projectionTx{row: projectionRow{err: boom}}, "reg-1")
	requireErrorIs(t, err, boom)

	_, err = projection.OpenedThrough(t.Context(), nil, "reg-1")
	requireErrorContains(t, err, "transaction unavailable")
	_, err = projection.OpenedThrough(t.Context(), projectionTx{row: projectionRow{}}, "")
	requireErrorContains(t, err, "registration unavailable")
}
