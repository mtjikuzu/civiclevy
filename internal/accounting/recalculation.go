package accounting

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const recalculationKind = "recalculation"

// A first debit assessment and its earmarked advances only touch the
// new liability. A credit assessment can allocate against older debt.
func (req journalRequest) onlyNewPrincipal() bool {
	if req.AssessmentLiability == nil || !req.AssessmentLiability.created {
		return false
	}
	for _, entry := range req.Entries {
		for _, part := range entry.Parts {
			if part.Credit.CreditID != 0 {
				return false
			}
		}
	}
	return true
}

// Read the completed journal, including derived allocations and releases.
// Assessments follow the current due date. Allocation entries carry the
// credit's value date. Equal and opposite changes on one day cancel out.
func queueJournalRecalculation(ctx context.Context, tx pgx.Tx, j postedJournal, cause string) error {
	_, err := tx.Exec(ctx, `WITH principal AS (
		SELECT l.liability_id, e.kind, l.side, l.amount_minor,
			CASE WHEN e.kind IN ('assessment','assessment_reversal') THEN
				coalesce((SELECT due_on FROM liability_due_date WHERE liability_id=l.liability_id AND cause <> 'payment_extension'
					ORDER BY recorded_at DESC,id DESC LIMIT 1), e.effective_on)
			ELSE e.effective_on END AS day
		FROM ledger_entry e JOIN ledger_line l ON l.entry_id=e.id
		WHERE e.journal_id=$1 AND l.liability_id IS NOT NULL AND l.component='TAXLB'
	), changes AS (
		SELECT liability_id,day,min(kind) AS cause FROM principal GROUP BY liability_id,day
		HAVING sum(CASE side WHEN 'debit' THEN amount_minor ELSE -amount_minor END) <> 0
	)
	INSERT INTO recalculation (liability_id,from_day,cause,queued_at)
	SELECT DISTINCT ON (liability_id) liability_id,day,coalesce(nullif($2,''),cause),$3
	FROM changes d WHERE EXISTS (SELECT FROM charge c WHERE c.liability_id=d.liability_id
		AND c.component IN ('INTRES','LPPEN') AND c.covers_to>=d.day)
	ORDER BY liability_id,day`, j.ID, cause, j.RecordedAt)
	return err
}

// Use the recorded dates, since delivery may have skipped an intermediate
// date. A second change can arrive after a worker froze its cutoff. Retain
// each change and let the worker group the ones it can satisfy.
func queueDueDateRecalculation(ctx context.Context, tx pgx.Tx, id int64, at time.Time) error {
	_, err := tx.Exec(ctx, `WITH latest AS (
		SELECT due_on FROM liability_due_date WHERE liability_id=$1 AND cause <> 'payment_extension'
		ORDER BY recorded_at DESC,id DESC LIMIT 2
	)
	INSERT INTO recalculation (liability_id,from_day,cause,queued_at)
	SELECT $1,min(due_on),'due_date_change',$2 FROM latest
	HAVING min(due_on)<>max(due_on) AND min(due_on) <=
		(SELECT max(covers_to) FROM charge WHERE liability_id=$1 AND component IN ('INTRES','LPPEN'))`, id, at)
	return err
}

// The caller holds the account locks and has not started the allocating journal.
func bringQueuedRecalculations(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, at time.Time, accounts []int64, silent bool) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT r.liability_id FROM recalculation r
		JOIN liability l ON l.id=r.liability_id
		WHERE l.account_id=ANY($1) AND r.done_at IS NULL ORDER BY r.liability_id`, accounts)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) == 0 {
		return err
	}
	c := clock.NewFixedClock(at)
	s, err := chargesService(pack, c)
	if err != nil {
		return err
	}
	s.silentCharges = silent
	for _, id := range ids {
		if err := s.recalculate(ctx, tx, pack, id, JobRun{Cutoff: at}, c); err != nil {
			return err
		}
	}
	return nil
}

type chargedPeriod struct {
	Reference, Component, Through string
}

// Recheck the queue after locking. An allocation may have drained it while
// the worker waited. Each component retains its own last charged day.
func (s *Service) recalculate(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, id int64, run JobRun, c clock.Clock) error {
	rows, err := tx.Query(ctx, `SELECT l.liability_reference,c.component,max(c.covers_to)::text
		FROM liability l JOIN charge c ON c.liability_id=l.id
		WHERE l.id=$1 AND c.component IN ('INTRES','LPPEN')
		  AND EXISTS (SELECT FROM recalculation r WHERE r.liability_id=l.id
			AND r.done_at IS NULL AND r.queued_at <= $2)
		GROUP BY l.liability_reference,c.component ORDER BY c.component`, id, run.Cutoff)
	if err != nil {
		return err
	}
	periods, err := pgx.CollectRows(rows, pgx.RowToStructByPos[chargedPeriod])
	if err != nil {
		return err
	}
	due, err := liabilityDueDayAt(ctx, tx, id, run.Cutoff)
	if err != nil {
		return err
	}
	for _, period := range periods {
		if err := s.restateCharge(ctx, tx, pack, period, due, run); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE recalculation SET done_at=$3
		WHERE liability_id=$1 AND done_at IS NULL AND queued_at <= $2`, id, run.Cutoff, c.Now())
	return err
}

func (s *Service) restateCharge(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, p chargedPeriod, due string, run JobRun) error {
	if p.Through < due {
		// An extension can move the entire timeline past the charged period.
		zero, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
		if err != nil {
			return err
		}
		_, err = s.PostCharge(ctx, tx, ChargeRequest{
			LiabilityReference: p.Reference, Component: p.Component, RunID: run.ID,
			CoversFrom: p.Through, CoversTo: p.Through, Basis: zero, Due: zero,
		})
		return err
	}
	bring := s.BringInterestUpToDate
	if p.Component == latePaymentPenaltyComponent {
		bring = s.BringLatePaymentPenaltyUpToDate
	}
	_, err := bring(ctx, tx, pack, p.Reference, p.Through, run.Cutoff, run.ID)
	return err
}

// ProcessRecalculation resumes a claimed or interrupted run, or starts one
// only when there is pending work.
func (w *JobWorker) ProcessRecalculation(ctx context.Context, pack *countrypack.Pack) (JobRun, error) {
	run, err := scanJob(w.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", recalculationKind))
	if errors.Is(err, domain.ErrNotFound) || (err == nil && run.State == finished) {
		run, err = w.startRecalculation(ctx, pack)
	}
	if err != nil || run.ID == 0 {
		return JobRun{}, err
	}
	s, err := chargesService(pack, w.clock)
	if err != nil {
		return JobRun{}, err
	}
	if err := w.Run(ctx, recalculationKind, run.ID, s.recalculationItem(pack, w.clock)); err != nil {
		return JobRun{}, err
	}
	return loadJob(ctx, w.db, run.ID)
}

func (w *JobWorker) startRecalculation(ctx context.Context, pack *countrypack.Pack) (JobRun, error) {
	var pending bool
	err := w.db.QueryRow(ctx, `SELECT EXISTS (SELECT FROM recalculation WHERE done_at IS NULL)`).Scan(&pending)
	if err != nil || !pending {
		return JobRun{}, err
	}
	day, err := pack.LocalDay(w.clock.Now())
	if err != nil {
		return JobRun{}, err
	}
	return w.Start(ctx, recalculationKind, day, pack.Edition)
}

func (s *Service) recalculationItem(pack *countrypack.Pack, c clock.Clock) JobItem {
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		after, err := jobIDCheckpoint(run.Checkpoint)
		if err != nil {
			return "", err
		}
		var id int64
		err = tx.QueryRow(ctx, `SELECT r.liability_id FROM recalculation r
			JOIN liability l ON l.id=r.liability_id JOIN taxpayer_account a ON a.id=l.account_id
			WHERE r.liability_id>$1 AND r.done_at IS NULL AND r.queued_at <= $2
			ORDER BY r.liability_id LIMIT 1 FOR NO KEY UPDATE OF a`, after, run.Cutoff).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if err := s.recalculate(ctx, tx, pack, id, run, c); err != nil {
			return "", err
		}
		return strconv.FormatInt(id, 10), nil
	}
}

// RunRecalculations continuously drains the queue on the worker pool.
func RunRecalculations(ctx context.Context, db *Store, pack *countrypack.Pack, c clock.Clock, logger *slog.Logger) {
	w, err := NewJobWorker(ctx, db, c)
	if err != nil {
		logger.ErrorContext(ctx, "accounting recalculation worker failed", slog.Any("error", err))
		return
	}
	for ctx.Err() == nil {
		_, err := w.ProcessRecalculation(ctx, pack)
		if err != nil && !errors.Is(err, domain.ErrConflict) {
			logger.ErrorContext(ctx, "accounting recalculation failed", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
