package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// OpenedPeriodsPort asks Filing which periods it has already opened for a
// registration.
type OpenedPeriodsPort interface {
	OpenedThrough(ctx context.Context, tx pgx.Tx, registration string) (time.Time, error)
}

// WithOpenedPeriodsPort replaces the Filing opened-periods port.
func WithOpenedPeriodsPort(port OpenedPeriodsPort) Option {
	return func(s *Service) {
		if port != nil {
			s.openedPeriods = port
		}
	}
}
