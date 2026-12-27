package accounting

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const chargesKind = "charges"

// Charges runs the nightly charges job on the daily scheduler.
type Charges struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the scheduler and the Accounting job history.
func (Charges) Name() string { return chargesKind }

// RunDaily resumes an unfinished charges run at its original cutoff, then
// charges the current pack-local day unless that run already finished it.
func (c Charges) RunDaily(ctx context.Context, _ string) error {
	if c.Store == nil || c.Pack == nil || c.Clock == nil {
		return domain.ErrUnavailable
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	day, err := c.Pack.LocalDay(c.Clock.Now())
	if err != nil {
		return err
	}
	w, err := NewJobWorker(ctx, c.Store, c.Clock)
	if err != nil {
		return err
	}
	return c.runDay(ctx, w, day)
}

func (c Charges) runDay(ctx context.Context, w *JobWorker, day string) error {
	run, err := scanJob(w.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", chargesKind))
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if run.ID != 0 && run.State != finished {
		if _, err := w.RunCharges(ctx, c.Pack, run.ID); err != nil {
			return err
		}
		if run.AsOf == day {
			return nil
		}
	}
	if run.ID != 0 && run.State == finished && run.AsOf == day {
		return nil
	}
	started, err := StartChargesRun(ctx, c.Store, c.Clock, c.Pack, day)
	if err != nil {
		return err
	}
	_, err = w.RunCharges(ctx, c.Pack, started.ID)
	return err
}

// StartChargesRun claims a charges run for one day. An empty day uses the
// current pack-local day. The run's cutoff is frozen at the start instant.
func StartChargesRun(ctx context.Context, db *Store, c clock.Clock, pack *countrypack.Pack, day string) (JobRun, error) {
	if db == nil || c == nil || pack == nil {
		return JobRun{}, domain.ErrUnavailable
	}
	now := c.Now()
	day = strings.TrimSpace(day)
	if day == "" {
		var err error
		day, err = pack.LocalDay(now)
		if err != nil {
			return JobRun{}, err
		}
	}
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return JobRun{}, domain.ErrInvalid
	}
	var run JobRun
	err := db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := stopExpired(ctx, tx, chargesKind, now); err != nil {
			return err
		}
		var err error
		run, err = insertJob(ctx, tx, chargesKind, day, pack.Edition, now, nil)
		return err
	})
	return run, err
}

// ProcessChargesRun runs or resumes one claimed charges run to completion.
func ProcessChargesRun(ctx context.Context, db *Store, c clock.Clock, pack *countrypack.Pack, runID int64) (JobRun, error) {
	if db == nil || c == nil || pack == nil {
		return JobRun{}, domain.ErrUnavailable
	}
	worker, err := NewJobWorker(ctx, db, c)
	if err != nil {
		return JobRun{}, err
	}
	return worker.RunCharges(ctx, pack, runID)
}

// RunCharges resumes an unfinished run or returns the finished one.
func (w *JobWorker) RunCharges(ctx context.Context, pack *countrypack.Pack, runID int64) (JobRun, error) {
	run, err := loadJob(ctx, w.db, runID)
	if err != nil {
		return JobRun{}, err
	}
	if run.Kind != chargesKind {
		return JobRun{}, domain.ErrNotFound
	}
	if run.State == finished {
		return run, nil
	}
	service, err := chargesService(pack, w.clock)
	if err != nil {
		return JobRun{}, err
	}
	if err := w.Run(ctx, chargesKind, runID, chargesItem(pack, service)); err != nil {
		return JobRun{}, err
	}
	return loadJob(ctx, w.db, runID)
}

func chargesService(pack *countrypack.Pack, c clock.Clock) (*Service, error) {
	hasRule := func(kind string) bool {
		for _, rule := range pack.Accounting.PostingRules {
			if rule.Kind == kind {
				return true
			}
		}
		return false
	}
	return NewService(hasRule, ChargeHandlers(pack, c)...)
}

func chargesItem(pack *countrypack.Pack, service *Service) JobItem {
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		after, err := jobIDCheckpoint(run.Checkpoint)
		if err != nil {
			return "", err
		}
		liability, found, err := nextChargeLiability(ctx, tx, run.AsOf, run.Cutoff, after)
		if err != nil || !found {
			return "", err
		}
		if _, err := service.BringInterestUpToDate(ctx, tx, pack, liability.Reference,
			run.AsOf, run.Cutoff, run.ID); err != nil {
			return "", err
		}
		if _, err := service.BringLatePaymentPenaltyUpToDate(ctx, tx, pack, liability.Reference,
			run.AsOf, run.Cutoff, run.ID); err != nil {
			return "", err
		}
		return strconv.FormatInt(liability.ID, 10), nil
	}
}

type chargeLiability struct {
	ID        int64
	Reference string
}

// An instalment liability never accrues statutory charges: its plan fixed the
// interest in advance.
func nextChargeLiability(ctx context.Context, tx pgx.Tx, day string, cutoff time.Time, after int64) (chargeLiability, bool, error) {
	var item chargeLiability
	err := tx.QueryRow(ctx, `SELECT l.id, l.liability_reference
		FROM liability l
		JOIN liability_balance b ON b.liability_id=l.id AND b.component='TAXLB'
		WHERE l.id > $1 AND b.debit_minor > b.credit_minor AND l.origin <> 'plan'
		  AND (SELECT d.due_on FROM liability_due_date d
		       WHERE d.liability_id=l.id AND d.recorded_at <= $3 AND d.cause <> 'payment_extension'
		       ORDER BY d.recorded_at DESC, d.id DESC LIMIT 1) < $2::text::date
		ORDER BY l.id LIMIT 1`, after, day, cutoff).Scan(&item.ID, &item.Reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return chargeLiability{}, false, nil
	}
	return item, err == nil, err
}

func jobIDCheckpoint(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	after, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || after < 0 {
		return 0, domain.ErrInvalid
	}
	return after, nil
}
