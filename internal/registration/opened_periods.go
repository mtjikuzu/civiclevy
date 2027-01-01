package registration

import (
	"context"
	"time"
)

// OpenedPeriodsPort asks Filing which periods it has already opened for a
// registration at the decision instant. Filing reads its own committed snapshot.
type OpenedPeriodsPort interface {
	OpenedThrough(ctx context.Context, cutoff time.Time, registration string) (time.Time, error)
}

// WithOpenedPeriodsPort replaces the Filing opened-periods port.
func WithOpenedPeriodsPort(port OpenedPeriodsPort) Option {
	return func(s *Service) {
		if port != nil {
			s.openedPeriods = port
		}
	}
}
