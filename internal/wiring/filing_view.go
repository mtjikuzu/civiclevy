package wiring

import (
	"context"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// newFilingViewRepairer wires the claimed registration view repair job. The
// Filing store reaches the shared core job table through its search path.
func newFilingViewRepairer(filingStore *store.Store, reader filing.SnapshotReader, c clock.Clock) *filing.ViewRepairer {
	if filingStore == nil {
		return nil
	}
	return filing.NewViewRepairer(filingStore, filingRepairJobs{st: filingStore, clock: c}, reader, c)
}

type filingRepairJobs struct {
	st    *store.Store
	clock clock.Clock
}

func (j filingRepairJobs) Claim(ctx context.Context, key filing.RepairJobKey, cutoff time.Time) (filing.RepairJobLease, error) {
	lease, err := jobs.Claim(ctx, j.st, j.clock,
		jobs.Key{Job: key.Job, Scope: key.Scope, Window: key.Window}, cutoff)
	if err != nil || lease == nil {
		return nil, err
	}
	return filingRepairLease{lease: lease}, nil
}

type filingRepairLease struct {
	lease *jobs.Lease
}

func (l filingRepairLease) Run(ctx context.Context, work func(context.Context) error) error {
	return l.lease.Run(ctx, work)
}
