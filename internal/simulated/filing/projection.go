package filing

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// LocalScheduleProjection answers the registry's opened-periods port as an
// in-memory test double of the retired Filing schedule projection.
type LocalScheduleProjection struct {
	mu     sync.RWMutex
	latest map[string]time.Time
}

// NewLocalScheduleProjection returns an empty simulated Filing schedule
// projection.
func NewLocalScheduleProjection() *LocalScheduleProjection {
	return &LocalScheduleProjection{latest: make(map[string]time.Time)}
}

// SeedOpenedPeriod records one opened period start for registration, keeping
// the latest period. Registry unit tests use it to stage opened periods.
func (p *LocalScheduleProjection) SeedOpenedPeriod(registration, periodStart string) error {
	if p == nil {
		return fmt.Errorf("seed opened filing period: projection unavailable")
	}
	if registration == "" {
		return fmt.Errorf("seed opened filing period: registration unavailable")
	}
	opened, err := time.Parse(time.DateOnly, periodStart)
	if err != nil {
		return fmt.Errorf("seed opened filing period %q: %w", periodStart, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.latest == nil {
		p.latest = make(map[string]time.Time)
	}
	if existing, ok := p.latest[registration]; !ok || opened.After(existing) {
		p.latest[registration] = opened.UTC()
	}
	return nil
}

// OpenedThrough returns the start of the latest opened period for registration,
// or the zero time when no period is open.
func (p *LocalScheduleProjection) OpenedThrough(_ context.Context, tx pgx.Tx,
	registration string,
) (time.Time, error) {
	if tx == nil {
		return time.Time{}, fmt.Errorf("read opened filing periods: transaction unavailable")
	}
	if registration == "" {
		return time.Time{}, fmt.Errorf("read opened filing periods: registration unavailable")
	}
	if p == nil {
		return time.Time{}, nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.latest[registration], nil
}
