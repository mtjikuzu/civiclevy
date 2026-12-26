package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

const registrationPageSize = 50

// RegistrationSnapshot pages the registry's version 1 facts in ascending
// registration reference order, strictly after the supplied reference.
type RegistrationSnapshot interface {
	Page(ctx context.Context, cutoff time.Time, after string, limit int) ([]RegistrationView, error)
}

// Fill runs after subscription. Start buffering before fixing the cutoff,
// including on another instance's receiver. A reclaim reuses both the job
// cutoff and the last page committed by the previous worker. False without
// an error means another worker still owns an unfinished fill.
func (r RegistrationReceiver) Fill(ctx context.Context, c clock.Clock, source RegistrationSnapshot) (bool, error) {
	_, err := r.Store.Exec(ctx, `INSERT INTO registration_fill DEFAULT VALUES ON CONFLICT DO NOTHING`)
	if err != nil {
		return false, err
	}
	key := jobs.Key{Job: "accounting_registration_fill", Scope: "all", Window: time.Unix(0, 0).UTC()}
	lease, err := jobs.Claim(ctx, r.Store, c, key, c.Now())
	if err != nil {
		return false, err
	}
	if lease == nil {
		var complete bool
		err := r.Store.QueryRow(ctx, `SELECT complete FROM registration_fill`).Scan(&complete)
		return complete, err
	}
	err = lease.Run(ctx, func(ctx context.Context) error {
		var after string
		var complete bool
		err := r.Store.QueryRow(ctx, `SELECT after_reference, complete FROM registration_fill`).Scan(&after, &complete)
		if err != nil || complete {
			return err
		}
		return r.loadPages(ctx, lease, source, after)
	})
	return err == nil, err
}

func (r RegistrationReceiver) loadPages(ctx context.Context, lease *jobs.Lease, source RegistrationSnapshot, after string) error {
	for {
		page, err := source.Page(ctx, lease.Cutoff(), after, registrationPageSize)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return r.drain(ctx, lease)
		}
		after = page[len(page)-1].RegistrationReference
		if err := r.installPage(ctx, lease, page, after); err != nil {
			return err
		}
	}
}

func (r RegistrationReceiver) installPage(ctx context.Context, lease *jobs.Lease, page []RegistrationView, after string) error {
	return r.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, row := range page {
			if err := upsertRegistrationView(ctx, tx, row, row.RegistryRevision); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE registration_fill SET after_reference = $1`, after); err != nil {
			return err
		}
		return lease.Advance(ctx, tx)
	})
}

func (r RegistrationReceiver) drain(ctx context.Context, lease *jobs.Lease) error {
	for {
		done, err := r.replayBatch(ctx, lease)
		if done || err != nil {
			return err
		}
	}
}

func (r RegistrationReceiver) replayBatch(ctx context.Context, lease *jobs.Lease) (bool, error) {
	var done bool
	err := r.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		events, err := takeBufferedEvents(ctx, tx)
		if err != nil {
			return err
		}
		for _, event := range events {
			if err := r.apply(ctx, tx, event); err != nil {
				return err
			}
		}
		done = len(events) < registrationPageSize
		if done {
			if _, err := tx.Exec(ctx, `UPDATE registration_fill SET complete = true`); err != nil {
				return err
			}
		}
		return lease.Advance(ctx, tx)
	})
	return done, err
}

// Lock before reading the buffer so this transaction sees all committed
// senders and no sender can slip past the handoff. A failed replay rolls back
// the deletion along with the projection.
func takeBufferedEvents(ctx context.Context, tx pgx.Tx) ([]RegistrationEvent, error) {
	if _, err := tx.Exec(ctx, `SELECT singleton FROM registration_fill FOR UPDATE`); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `WITH batch AS (
		DELETE FROM registration_buffer WHERE position IN
			(SELECT position FROM registration_buffer ORDER BY position LIMIT $1)
		RETURNING position, change
	) SELECT change FROM batch ORDER BY position`, registrationPageSize)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[RegistrationEvent])
}
