package wiring

import (
	"context"
	"log/slog"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type accountingSnapshot struct {
	registry *registration.Service
}

func (s accountingSnapshot) Page(ctx context.Context, cutoff time.Time, after string, limit int) ([]accounting.RegistrationView, error) {
	snapshots, err := s.registry.RegistrationSnapshotsForService(ctx, "accounting-fill", cutoff, after, limit)
	if err != nil {
		return nil, err
	}
	page := make([]accounting.RegistrationView, len(snapshots))
	for i, snap := range snapshots {
		page[i], err = accountingRegistrationRow(snap)
		if err != nil {
			return nil, err
		}
	}
	return page, nil
}

// RunAccountingRegistrationFill starts only after the dispatcher has subscribed.
// A restart can precede expiry of a crashed worker's lease. Retry until the
// durable fill is complete, independently of the daily schedule.
func RunAccountingRegistrationFill(ctx context.Context, stores *Stores, pack *countrypack.Pack, c clock.Clock, logger *slog.Logger) {
	if stores.Accounting == nil {
		return
	}
	for ctx.Err() == nil {
		done, err := fillAccountingRegistrations(ctx, stores, pack, c)
		if done {
			return
		}
		if err != nil {
			logger.ErrorContext(ctx, "accounting registration fill failed", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

func fillAccountingRegistrations(ctx context.Context, stores *Stores, pack *countrypack.Pack, c clock.Clock) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// One snapshot reader, one projection writer and an independent heartbeat.
	registry, err := stores.Registry.WorkerPool(ctx, 1)
	if err != nil {
		return false, err
	}
	ledger, err := stores.Accounting.WorkerPool(ctx, 2)
	if err != nil {
		return false, err
	}
	svc := registration.NewService(registry, pack, nil, nil, nil, c)
	receiver := accountingRegistrationReceiver(ledger, svc, pack)
	return receiver.Fill(ctx, c, accountingSnapshot{registry: svc})
}
