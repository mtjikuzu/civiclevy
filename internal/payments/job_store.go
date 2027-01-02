package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	jobRunColumns       = `id, kind, cutoff, state, processed, failed, checkpoint, started_at, finished_at, revision`
	jobRunActiveKindKey = "job_run_active_kind"
	jobRunTable         = "payments.job_run"
	jobLeaseTable       = "core.job_run"
)

func scanJobRun(row pgx.Row) (JobRun, error) {
	var run JobRun
	err := row.Scan(&run.ID, &run.Kind, &run.Cutoff, &run.State, &run.Processed,
		&run.Failed, &run.Checkpoint, &run.StartedAt, &run.FinishedAt, &run.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return JobRun{}, domain.ErrNotFound
	}
	return run, jobRunError(err)
}

func jobRunError(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == jobRunActiveKindKey {
		return jobRunning()
	}
	return err
}

func insertJobRun(ctx context.Context, tx pgx.Tx, kind string, cutoff, at time.Time) (JobRun, error) {
	return scanJobRun(tx.QueryRow(ctx, `INSERT INTO `+jobRunTable+`
		(kind, cutoff, state, started_at) VALUES ($1, $2, $3, $4)
		RETURNING `+jobRunColumns, kind, cutoff, jobStateClaimed, at))
}

func loadJobRun(ctx context.Context, db store.DBTX, id int64) (JobRun, error) {
	return scanJobRun(db.QueryRow(ctx, `SELECT `+jobRunColumns+` FROM `+jobRunTable+` WHERE id = $1`, id))
}

func loadActiveJob(ctx context.Context, tx pgx.Tx, kind string) (JobRun, error) {
	return scanJobRun(tx.QueryRow(ctx, `SELECT `+jobRunColumns+` FROM `+jobRunTable+`
		WHERE kind = $1 AND state IN ($2, $3)`, kind, jobStateRunning, jobStateClaimed))
}

func changeJobState(ctx context.Context, tx pgx.Tx, run *JobRun, next string, at time.Time) error {
	updated, err := run.transition(next, at)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE `+jobRunTable+`
		SET state = $3, failed = $4, finished_at = $5, revision = $6
		WHERE id = $1 AND revision = $2`,
		run.ID, run.Revision, updated.State, updated.Failed, updated.FinishedAt, updated.Revision)
	if err != nil {
		return jobRunError(err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	*run = updated
	return nil
}

func advanceCheckpoint(ctx context.Context, tx pgx.Tx, run *JobRun, key string) error {
	tag, err := tx.Exec(ctx, `UPDATE `+jobRunTable+`
		SET processed = processed + 1, checkpoint = $3, revision = revision + 1
		WHERE id = $1 AND revision = $2 AND state = $4`,
		run.ID, run.Revision, key, jobStateRunning)
	if err != nil {
		return jobRunError(err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	run.Processed++
	run.Checkpoint = key
	run.Revision++
	return nil
}

func readJobRun(ctx context.Context, tx pgx.Tx, id int64, now time.Time) (JobRun, error) {
	return scanJobRun(tx.QueryRow(ctx, `SELECT r.id, r.kind, r.cutoff,
		CASE WHEN r.state = $2 AND l.expires_at <= $3 THEN $4 ELSE r.state END,
		r.processed, r.failed, r.checkpoint, r.started_at, r.finished_at, r.revision
		FROM `+jobRunTable+` r
		LEFT JOIN `+jobLeaseTable+` l ON l.job = $5 AND l.scope = r.id::text
			AND l.due_window = r.cutoff
		WHERE r.id = $1`, id, jobStateRunning, now, jobStateStopped, jobLeaseJob))
}
