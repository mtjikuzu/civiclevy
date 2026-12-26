package accounting

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// SuspenseAgeing scans unallocated receipts on the daily scheduler.
type SuspenseAgeing struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the scheduler and the Accounting job history.
func (SuspenseAgeing) Name() string { return "suspense_ageing" }

// RunDaily resumes a stopped scan at its original cutoff before catching up.
func (s SuspenseAgeing) RunDaily(ctx context.Context, _ string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	day, err := s.Pack.LocalDay(s.Clock.Now())
	if err != nil {
		return err
	}
	w, err := NewJobWorker(ctx, s.Store, s.Clock)
	if err != nil {
		return err
	}
	run, err := scanJob(w.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", s.Name()))
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if run.ID != 0 && run.State != finished {
		if err := w.Run(ctx, s.Name(), run.ID, s.raiseAlert); err != nil {
			return err
		}
		if run.AsOf == day {
			return nil
		}
	}
	run, err = w.Start(ctx, s.Name(), day, s.Pack.Edition)
	if err != nil {
		return err
	}
	return w.Run(ctx, s.Name(), run.ID, s.raiseAlert)
}

// The alert belongs to the item. Its timestamp and run are set once, in
// the same transaction as the history and checkpoint.
func (s SuspenseAgeing) raiseAlert(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	var id int64
	var ref string
	var revision int
	days := s.Pack.Accounting.Suspense.AlertAfterDays
	err := tx.QueryRow(ctx, `WITH due AS (
		  SELECT id,revision FROM suspense_item
		  WHERE state='unallocated' AND alerted_at IS NULL AND opened_at <= $1
		    AND id > coalesce(nullif($2,'')::bigint,0)
		    AND $3::text::date - value_on > $4
		  ORDER BY id LIMIT 1 FOR UPDATE
		)
		UPDATE suspense_item i SET alerted_at=$5,alert_run_id=$6,revision=i.revision+1
		FROM due WHERE i.id=due.id AND i.revision=due.revision
		RETURNING i.id,i.suspense_reference,i.revision`, run.Cutoff, run.Checkpoint, run.AsOf, days, s.Clock.Now(), run.ID).Scan(&id, &ref, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	err = audit.NewWriter(s.Clock).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		TargetKind: suspenseKind, Target: ref, TargetRevision: revision, PreviousRevision: revision - 1,
		Action: "suspense_alert_raised", Actor: accountingSource, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: "accounting-job-" + strconv.FormatInt(run.ID, 10), ChangedFields: []string{"alerted_at"},
		Metadata: map[string]any{packVersionKey: run.PackVersion, "alert_after_days": days, "as_of": run.AsOf},
	})
	return strconv.FormatInt(id, 10), err
}
