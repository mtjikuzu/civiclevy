package filing

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Claimed daily Filing jobs. Each job claims one statutory local day and
// pages its registrations in registration reference order.
const (
	// JobHorizon extends every ready registration's obligations to the pack
	// horizon.
	JobHorizon = "filing_horizon"
	// JobOpen persists scheduled obligations whose filing window has opened.
	JobOpen = "filing_open"
)

const (
	dailyScope      = "all"
	dailyPageSize   = 100
	dailyActor      = "filing_scheduler"
	emptyCursorBase = ""
)

// Daily runs Filing's claimed daily stages in pack order.
type Daily struct {
	store *store.Store
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewDaily builds the Filing daily stages over a Filing store, the country
// pack and the shared service clock.
func NewDaily(st *store.Store, pack *countrypack.Pack, c clock.Clock) *Daily {
	if c == nil {
		c = clock.RealClock{}
	}
	return &Daily{store: st, pack: pack, clock: c}
}

// RunScheduledDaily runs the horizon stage and then the open stage for the
// clock's statutory local day. A day already claimed or completed by another
// run does nothing.
func (d *Daily) RunScheduledDaily(ctx context.Context, _ string) error {
	if err := d.RunHorizon(ctx); err != nil {
		return err
	}
	if err := d.RunOpen(ctx); err != nil {
		return err
	}
	return d.RunDueDateRecalc(ctx)
}

// RunHorizon claims and runs only the horizon stage for the clock's statutory
// local day.
func (d *Daily) RunHorizon(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	return d.runStage(ctx, JobHorizon, d.runHorizon)
}

// RunOpen claims and runs only the open stage for the clock's statutory local
// day.
func (d *Daily) RunOpen(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	return d.runStage(ctx, JobOpen, d.runOpen)
}

func (d *Daily) validate() error {
	if d == nil || d.store == nil {
		return fmt.Errorf("filing daily: store unavailable")
	}
	if d.pack == nil {
		return fmt.Errorf("filing daily: pack unavailable")
	}
	return nil
}

func (d *Daily) runStage(ctx context.Context, job string,
	work func(context.Context, *jobs.Lease, string, time.Time) error,
) error {
	now := d.clock.Now().UTC()
	day, err := d.pack.LocalDay(now)
	if err != nil {
		return fmt.Errorf("filing %s local day: %w", job, err)
	}
	window, _, err := d.pack.LocalDayBounds(day)
	if err != nil {
		return fmt.Errorf("filing %s window: %w", job, err)
	}
	key := jobs.Key{Job: job, Scope: dailyScope, Window: window}
	lease, err := jobs.Claim(ctx, d.store, d.clock, key, now)
	if err != nil {
		return fmt.Errorf("claim %s: %w", job, err)
	}
	if lease == nil {
		return nil
	}
	cutoff := lease.Cutoff()
	cutoffDay, err := d.pack.LocalDay(cutoff)
	if err != nil {
		return fmt.Errorf("filing %s cutoff day: %w", job, err)
	}
	return lease.Run(ctx, func(ctx context.Context) error {
		return work(ctx, lease, cutoffDay, cutoff)
	})
}

func (d *Daily) runHorizon(ctx context.Context, lease *jobs.Lease, day string, cutoff time.Time) error {
	progress, err := d.claimedProgress(ctx, lease)
	if err != nil {
		return err
	}
	cursor := emptyCursorBase
	skip := int(progress)
	for {
		refs, err := d.readyRegistrationsPage(ctx, cursor, skip)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return nil
		}
		for _, ref := range refs {
			if err := d.horizonRegistration(ctx, lease, ref, day, cutoff); err != nil {
				return err
			}
		}
		cursor = refs[len(refs)-1]
		skip = 0
	}
}

func (d *Daily) claimedProgress(ctx context.Context, lease *jobs.Lease) (int64, error) {
	key := lease.Key()
	var progress int64
	if err := d.store.QueryRow(ctx,
		`SELECT progress FROM job_run
		 WHERE job = $1 AND scope = $2 AND due_window = $3`,
		key.Job, key.Scope, key.Window).Scan(&progress); err != nil {
		return 0, fmt.Errorf("read %s progress: %w", key.Job, err)
	}
	return progress, nil
}

func (d *Daily) readyRegistrationsPage(ctx context.Context, after string, skip int) ([]string, error) {
	rows, err := d.store.Query(ctx,
		`SELECT registration_reference FROM registration_view
		 WHERE view_state = $1 AND registration_reference > $2
		 ORDER BY registration_reference LIMIT $3 OFFSET $4`,
		ViewReady, after, dailyPageSize, skip)
	if err != nil {
		return nil, fmt.Errorf("page ready registration views: %w", err)
	}
	defer rows.Close()
	return scanReferences(rows)
}

func scanReferences(rows pgx.Rows) ([]string, error) {
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, fmt.Errorf("scan registration reference: %w", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate registration references: %w", err)
	}
	return refs, nil
}

func (d *Daily) horizonRegistration(ctx context.Context, lease *jobs.Lease,
	ref, day string, cutoff time.Time,
) error {
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, found, err := loadRegistrationViewForUpdate(ctx, tx, ref)
		if err != nil {
			return err
		}
		if !found || view.ViewState != ViewReady {
			return lease.Advance(ctx, tx)
		}
		err = ReconcileObligations(ctx, tx, ReconcileInput{
			View: view, Pack: d.pack, AsOf: day,
			Actor: dailyActor, Now: cutoff,
		})
		if err != nil && !isRegistrationNotEligible(err) {
			return err
		}
		return lease.Advance(ctx, tx)
	})
}

func (d *Daily) runOpen(ctx context.Context, lease *jobs.Lease, day string, cutoff time.Time) error {
	cursor := emptyCursorBase
	for {
		refs, err := d.openRegistrationsPage(ctx, cursor, day)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return nil
		}
		for _, ref := range refs {
			if err := d.openRegistration(ctx, lease, ref, day, cutoff); err != nil {
				return err
			}
		}
		cursor = refs[len(refs)-1]
	}
}

func (d *Daily) openRegistrationsPage(ctx context.Context, after, day string) ([]string, error) {
	rows, err := d.store.Query(ctx,
		`SELECT DISTINCT registration_reference FROM obligation
		 WHERE state = $1 AND opens_on <= $2 AND registration_reference > $3
		 ORDER BY registration_reference LIMIT $4`,
		ObligationScheduled, day, after, dailyPageSize)
	if err != nil {
		return nil, fmt.Errorf("page obligations to open: %w", err)
	}
	defer rows.Close()
	return scanReferences(rows)
}

type scheduledObligation struct {
	reference string
	revision  int
}

func (d *Daily) openRegistration(ctx context.Context, lease *jobs.Lease,
	ref, day string, cutoff time.Time,
) error {
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		obligations, err := lockScheduledObligations(ctx, tx, ref, day)
		if err != nil {
			return err
		}
		for _, obligation := range obligations {
			if err := openObligation(ctx, tx, obligation, cutoff); err != nil {
				return err
			}
		}
		return lease.Advance(ctx, tx)
	})
}

func lockScheduledObligations(ctx context.Context, tx pgx.Tx, ref, day string) ([]scheduledObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, revision FROM obligation
		 WHERE registration_reference = $1 AND state = $2 AND opens_on <= $3
		 ORDER BY period_start, reference FOR UPDATE`,
		ref, ObligationScheduled, day)
	if err != nil {
		return nil, fmt.Errorf("lock scheduled obligations for %s: %w", ref, err)
	}
	defer rows.Close()
	var obligations []scheduledObligation
	for rows.Next() {
		var obligation scheduledObligation
		if err := rows.Scan(&obligation.reference, &obligation.revision); err != nil {
			return nil, fmt.Errorf("scan scheduled obligation for %s: %w", ref, err)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scheduled obligations for %s: %w", ref, err)
	}
	return obligations, nil
}

func openObligation(ctx context.Context, tx pgx.Tx, obligation scheduledObligation, cutoff time.Time) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND state = $3 AND revision = $4`,
		obligation.reference, ObligationOpen, ObligationScheduled, obligation.revision)
	if err != nil {
		return fmt.Errorf("open obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("open obligation %s: state changed concurrently", obligation.reference)
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, obligation.reference)
	if err != nil {
		return err
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: obligation.reference, sequence: sequence,
		fromState: ObligationScheduled, toState: ObligationOpen,
		cause: obligationCauseOpened, actor: dailyActor, now: cutoff,
	})
}
