// Package jobs coordinates scheduled work across service instances.
package jobs

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Operational timeout, independent of statutory deadlines.
const leaseDuration = time.Minute

// ErrLost indicates that this worker can no longer commit work.
var ErrLost = errors.New("job lease lost")

// Key identifies one scheduled window independently of its trigger.
type Key struct {
	Job, Scope string
	Window     time.Time
}

// Lease holds a single generation of a claimed run.
type Lease struct {
	db     *store.Store
	clock  clock.Clock
	key    Key
	token  int64
	cutoff time.Time
}

type catchUpKey struct{}

// WithCatchUp makes startup wait for a running window to complete or
// become reclaimable before advancing to dependent stages.
func WithCatchUp(ctx context.Context) context.Context {
	return context.WithValue(ctx, catchUpKey{}, true)
}

// Claim commits before returning. A nil lease means the window is already
// running or complete. Reclaim retains the original cutoff and progress.
func Claim(ctx context.Context, db *store.Store, c clock.Clock, key Key, cutoff time.Time) (*Lease, error) {
	wait, _ := ctx.Value(catchUpKey{}).(bool)
	for {
		lease, err := tryClaim(ctx, db, c, key, cutoff)
		if err != nil || lease != nil || !wait {
			return lease, err
		}
		var done bool
		err = db.QueryRow(ctx, `SELECT completed_at IS NOT NULL FROM core.job_run
			WHERE job=$1 AND scope=$2 AND due_window=$3`, key.Job, key.Scope, key.Window).Scan(&done)
		if err != nil || done {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func tryClaim(ctx context.Context, db *store.Store, c clock.Clock, key Key, cutoff time.Time) (*Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l := &Lease{db: db, clock: c, key: key}
	now := c.Now()
	err := db.QueryRow(ctx, `
 INSERT INTO core.job_run (job,scope,due_window,cutoff,expires_at)
 VALUES ($1,$2,$3,$4,$5)
 ON CONFLICT (job,scope,due_window) DO UPDATE
 SET token = job_run.token + 1, expires_at = excluded.expires_at
 WHERE job_run.completed_at IS NULL AND job_run.expires_at <= $6
 RETURNING token,cutoff`, key.Job, key.Scope, key.Window, cutoff, now.Add(leaseDuration), now).Scan(&l.token, &l.cutoff)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return l, nil
}

// FenceClaim retires a claim that may have died before creating its lease.
// Insert an expired generation in the missing slot so a concurrent first
// claim and this fence serialize on the same key.
func FenceClaim(ctx context.Context, tx pgx.Tx, key Key, started, now time.Time) (bool, error) {
	if now.Before(started.Add(leaseDuration)) {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `INSERT INTO core.job_run (job,scope,due_window,cutoff,expires_at)
		VALUES ($1,$2,$3,$3,$4)
		ON CONFLICT (job,scope,due_window) DO UPDATE SET token=job_run.token+1
		WHERE job_run.completed_at IS NULL AND job_run.expires_at <= $4`,
		key.Job, key.Scope, key.Window, now)
	return tag.RowsAffected() == 1, err
}

// FenceExpired invalidates a dead generation without taking its work. An
// owner can then mark the run stopped and free its slot in the same commit.
// A concurrent renewal or takeover prevents the stop.
func FenceExpired(ctx context.Context, tx pgx.Tx, key Key, now time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE core.job_run SET token=token+1
		WHERE job=$1 AND scope=$2 AND due_window=$3
		AND completed_at IS NULL AND expires_at <= $4`, key.Job, key.Scope, key.Window, now)
	return tag.RowsAffected() == 1, err
}

// Cutoff is the input boundary frozen by the first claimant.
func (l *Lease) Cutoff() time.Time { return l.cutoff.UTC() }

// Guard fences a state transition without counting an item. Like Advance,
// it holds the generation lock through the caller's commit.
func (l *Lease) Guard(ctx context.Context, tx pgx.Tx) error {
	return l.update(ctx, tx, "renew")
}

// Advance fences the caller's entire item transaction. The conditional
// update locks the run through commit, serializing it with takeover.
func (l *Lease) Advance(ctx context.Context, tx pgx.Tx) error {
	return l.update(ctx, tx, "advance")
}

// Complete closes this window to all future claims.
func (l *Lease) Complete(ctx context.Context) error {
	return l.update(ctx, l.db, "complete")
}

func (l *Lease) update(ctx context.Context, db store.DBTX, action string) error {
	now := l.clock.Now()
	tag, err := db.Exec(ctx, `
 UPDATE core.job_run SET
 progress = progress + CASE WHEN $6 = 'advance' THEN 1 ELSE 0 END,
 completed_at = CASE WHEN $6 = 'complete' THEN $5 ELSE completed_at END,
 expires_at = CASE $6 WHEN 'renew' THEN $7 WHEN 'release' THEN $5 ELSE expires_at END
 WHERE job=$1 AND scope=$2 AND due_window=$3 AND token=$4
 AND completed_at IS NULL AND expires_at > $5`,
		l.key.Job, l.key.Scope, l.key.Window, l.token, now, action, now.Add(leaseDuration))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	return nil
}

// Run renews independently of the item's transaction and stops the heartbeat
// before completing the window or releasing it for immediate retry.
func (l *Lease) Run(ctx context.Context, work func(context.Context) error) error {
	return l.run(ctx, leaseDuration/3, work)
}

func (l *Lease) run(ctx context.Context, interval time.Duration, work func(context.Context) error) error {
	worker, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		l.heartbeat(worker, cancel, interval)
	}()
	err := work(worker)
	cancel(nil)
	<-stopped
	if cause := context.Cause(worker); !errors.Is(cause, context.Canceled) {
		return cause
	}
	if err != nil {
		return errors.Join(err, l.update(ctx, l.db, "release"))
	}
	return l.Complete(ctx)
}

func (l *Lease) heartbeat(ctx context.Context, cancel context.CancelCauseFunc, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := l.update(ctx, l.db, "renew"); err != nil {
				cancel(err)
				return
			}
		}
	}
}

// Key identifies the claimed window for item queries.
func (l *Lease) Key() Key { return l.key }

// RecordFailure counts a rolled-back attempt without advancing progress.
// Lock the current generation through the insert, just as Advance does for
// successful items. Only the item key and count persist, never error details.
func (l *Lease) RecordFailure(ctx context.Context, itemID int64) error {
	tag, err := l.db.Exec(ctx, `
 INSERT INTO core.job_item_failure (job,scope,due_window,item_id,attempts)
 SELECT job,scope,due_window,$6,1 FROM core.job_run
 WHERE job=$1 AND scope=$2 AND due_window=$3 AND token=$4
 AND completed_at IS NULL AND expires_at > $5
 FOR UPDATE
 ON CONFLICT (job,scope,due_window,item_id) DO UPDATE
 SET attempts=job_item_failure.attempts+1`, l.key.Job, l.key.Scope, l.key.Window, l.token, l.clock.Now(), itemID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	return nil
}
