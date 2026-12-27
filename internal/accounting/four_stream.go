package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const fourStreamKind = "four_stream_reconciliation"

// FourStreamReconciliation records differences without posting corrections.
type FourStreamReconciliation ProjectionReconciliation

// Name identifies the weekly comparison in the daily scheduler and job history.
func (FourStreamReconciliation) Name() string { return fourStreamKind }

// RunDaily catches up through the most recently completed pack-local Sunday.
func (f FourStreamReconciliation) RunDaily(ctx context.Context, _ string) error {
	day, err := f.Pack.LocalDay(f.Clock.Now())
	if err != nil {
		return err
	}
	today, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return err
	}
	end := today.AddDate(0, 0, -1)
	end = end.AddDate(0, 0, -int(end.Weekday()))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	worker, err := NewJobWorker(ctx, f.Store, f.Clock)
	if err != nil {
		return err
	}
	for {
		run, err := f.weeklyRun(ctx, worker.db, end)
		if err != nil || run.State == finished {
			return err
		}
		if err := worker.Run(ctx, f.Name(), run.ID, reconcileWeek); err != nil {
			return err
		}
		if run.AsOf == end.Format(time.DateOnly) {
			return nil
		}
	}
}

// Serialize the lookup and claim together. Even if another scheduler finishes
// between calls, a completed week keeps its original run and evidence.
func (f FourStreamReconciliation) weeklyRun(ctx context.Context, db *Store, end time.Time) (JobRun, error) {
	var run JobRun
	err := db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", f.Name()); err != nil {
			return err
		}
		latest, err := scanJob(tx.QueryRow(ctx, "SELECT "+jobColumns+
			" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", f.Name()))
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		if latest.ID != 0 && (latest.State != finished || latest.AsOf >= end.Format(time.DateOnly)) {
			run = latest
			return nil
		}
		run, err = f.startWeek(ctx, tx, latest.AsOf, end)
		return err
	})
	return run, err
}

func (f FourStreamReconciliation) startWeek(ctx context.Context, tx pgx.Tx, previous string, end time.Time) (JobRun, error) {
	if previous != "" {
		last, err := time.Parse(time.DateOnly, previous)
		if err != nil {
			return JobRun{}, err
		}
		end = last.AddDate(0, 0, 7)
	}
	params, err := f.weeklyInputs(ctx, tx)
	if err != nil {
		return JobRun{}, err
	}
	return insertJobWithParams(ctx, tx, jobStart{Kind: f.Name(), Day: end.Format(time.DateOnly),
		Version: f.Pack.Edition, At: f.Clock.Now(), Params: params})
}

// Preserve the pack mappings and import watermark across a stopped run.
// Statements have a sequence per bank but no recorded_at column.
func (f FourStreamReconciliation) weeklyInputs(ctx context.Context, tx pgx.Tx) ([]byte, error) {
	var statement int64
	if err := tx.QueryRow(ctx, "SELECT coalesce(max(id),0) FROM bank_statement").Scan(&statement); err != nil {
		return nil, err
	}
	var receivable, credit, payable []string
	for _, r := range f.Pack.Accounting.PostingRules {
		switch {
		case r.Kind == assessmentKind && !r.CreditAssessment:
			receivable = append(receivable, r.Debit)
		case r.Kind == paymentKind && r.Component != suspenseComponent:
			credit = append(credit, r.Credit)
		case r.Kind == refundKind && r.BankAccount == "":
			payable = append(payable, r.Credit)
		}
	}
	return json.Marshal(map[string]any{
		"statement": statement, "banks": f.Pack.Accounting.BankAccounts, "zone": f.Pack.Timezone,
		"receivable": receivable, "taxpayer_credit": credit, "payable": payable,
	})
}

// All four totals share one snapshot and commit with one weekly checkpoint.
func reconcileWeek(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	if run.Checkpoint != "" {
		return "", nil
	}
	_, err := tx.Exec(ctx, weeklyDifferences, run.ID)
	return run.AsOf, err
}
