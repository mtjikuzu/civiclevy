package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ReportBuild builds each configured Payments report kind as of a day.
type ReportBuild struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Ledger LedgerFacts
}

// Name identifies the job in the scheduler and the Payments job history.
func (ReportBuild) Name() string { return JobReportBuild }

// RunDaily builds the reports for the most recently ended local day.
func (r ReportBuild) RunDaily(ctx context.Context, _ string) error {
	if r.Pack == nil || r.Clock == nil {
		return domain.ErrUnavailable
	}
	current, err := r.Pack.LocalDay(r.Clock.Now())
	if err != nil {
		return err
	}
	date, err := time.Parse(time.DateOnly, current)
	if err != nil {
		return err
	}
	return r.Build(ctx, date.AddDate(0, 0, -1).Format(time.DateOnly))
}

// Build builds every report kind for day into a stored snapshot. A complete
// snapshot is never rebuilt, so repeating a day leaves one snapshot per kind.
func (r ReportBuild) Build(ctx context.Context, day string) error {
	if r.Store == nil || r.Pack == nil || r.Clock == nil {
		return domain.ErrUnavailable
	}
	if err := validateReportDay(day); err != nil {
		return err
	}
	worker, err := NewJobWorker(ctx, r.Store, r.Clock)
	if err != nil {
		return err
	}
	run, err := r.startOrResumeRun(ctx, worker, day)
	if err != nil {
		return err
	}
	return worker.Run(ctx, JobReportBuild, run.ID, r.item(day))
}

func validateReportDay(day string) error {
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil || parsed.Format(time.DateOnly) != day {
		return domain.NewError(domain.CodeInvalid, "report day must use YYYY-MM-DD")
	}
	return nil
}

func (r ReportBuild) startOrResumeRun(ctx context.Context, worker *JobWorker, day string) (JobRun, error) {
	latest, err := scanJobRun(worker.db.QueryRow(ctx, `SELECT `+jobRunColumns+
		` FROM `+jobRunTable+` WHERE kind=$1 ORDER BY id DESC LIMIT 1`, JobReportBuild))
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return JobRun{}, err
	}
	if err == nil && latest.State != jobStateFinished {
		latestDay, dayErr := r.Pack.LocalDay(latest.Cutoff)
		if dayErr != nil {
			return JobRun{}, dayErr
		}
		if latestDay == day {
			return latest, nil
		}
	}
	start, _, err := r.Pack.LocalDayBounds(day)
	if err != nil {
		return JobRun{}, err
	}
	return worker.Start(ctx, JobReportBuild, start)
}

func (r ReportBuild) item(day string) JobItem {
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		kind, found, err := nextReportKind(r.Pack, run.Checkpoint)
		if err != nil || !found {
			return "", err
		}
		if err := r.buildSnapshot(ctx, tx, kind, day, run.ID, r.Clock.Now().UTC()); err != nil {
			return "", err
		}
		return kind, nil
	}
}

func nextReportKind(pack *countrypack.Pack, after string) (string, bool, error) {
	kinds := pack.PaymentReportKinds()
	if len(kinds) == 0 {
		return "", false, errors.New("pack has no payment report kinds")
	}
	if after == "" {
		return kinds[0], true, nil
	}
	index := slices.Index(kinds, after)
	if index < 0 {
		return "", false, fmt.Errorf("unknown report build checkpoint %q", after)
	}
	if index+1 == len(kinds) {
		return "", false, nil
	}
	return kinds[index+1], true, nil
}

func (r ReportBuild) buildSnapshot(ctx context.Context, tx pgx.Tx,
	kind, day string, runID int64, at time.Time,
) error {
	snap, err := openReportSnapshot(ctx, tx, r.Pack, kind, day, runID)
	if err != nil {
		return err
	}
	if snap.State == reportStateComplete {
		return nil
	}
	rows, err := r.reportRows(ctx, tx, kind, day)
	if err != nil {
		return err
	}
	return completeReportSnapshot(ctx, tx, snap, runID, at, rows)
}

func (r ReportBuild) reportRows(ctx context.Context, tx pgx.Tx,
	kind, day string,
) (json.RawMessage, error) {
	switch kind {
	case ReportKindArrearsAndPlans:
		return r.arrearsAndPlansRows(ctx, tx)
	case ReportKindRefundAgeing:
		return r.refundAgeingRows(ctx, tx, day)
	case ReportKindRefundTurnaround:
		return r.refundTurnaroundRows(ctx, tx, day)
	case ReportKindElectronicShare:
		return r.electronicShareRows(ctx, tx, day)
	case ReportKindServiceCharter:
		return r.serviceCharterRows(ctx, tx, day)
	default:
		return json.RawMessage(reportEmptyRows), nil
	}
}
