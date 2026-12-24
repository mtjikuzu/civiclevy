package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// LocalScheduleProjection answers the registry's opened-periods port from the
// simulated Filing schedule projection.
type LocalScheduleProjection struct{}

// NewLocalScheduleProjection returns the simulated Filing schedule projection.
func NewLocalScheduleProjection() *LocalScheduleProjection {
	return &LocalScheduleProjection{}
}

// OpenedThrough returns the first day of the latest opened period for
// registration, or the zero time when no period is open.
func (LocalScheduleProjection) OpenedThrough(ctx context.Context, tx pgx.Tx,
	registration string,
) (time.Time, error) {
	if tx == nil {
		return time.Time{}, fmt.Errorf("read opened filing periods: transaction unavailable")
	}
	if registration == "" {
		return time.Time{}, fmt.Errorf("read opened filing periods: registration unavailable")
	}
	var opened time.Time
	err := tx.QueryRow(ctx, `SELECT period_start FROM filing_schedule_projection
 WHERE registration=$1 ORDER BY period_start DESC LIMIT 1`, registration).Scan(&opened)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read opened filing periods: %w", err)
	}
	return opened, nil
}
