package accounting

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const jobColumns = `id, kind, to_char(as_of, 'YYYY-MM-DD'), cutoff, pack_version,
	state, processed, failed, checkpoint, started_at, finished_at, revision`

func scanJob(row pgx.Row) (JobRun, error) {
	var r JobRun
	err := row.Scan(&r.ID, &r.Kind, &r.AsOf, &r.Cutoff, &r.PackVersion, &r.State, &r.Processed,
		&r.Failed, &r.Checkpoint, &r.StartedAt, &r.FinishedAt, &r.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, domain.ErrNotFound
	}
	return r, jobError(err)
}

func jobError(err error) error {
	if e, ok := errors.AsType[*pgconn.PgError](err); ok && e.ConstraintName == "job_run_active_kind" {
		return jobRunning()
	}
	return err
}

type jobStart struct {
	Kind, Day, Version string
	At                 time.Time
	Through            *int64
	Params             []byte
}

func insertJob(ctx context.Context, tx pgx.Tx, kind, day, version string, at time.Time, through *int64) (JobRun, error) {
	return insertJobWithParams(ctx, tx, jobStart{Kind: kind, Day: day, Version: version, At: at, Through: through})
}

func insertJobWithParams(ctx context.Context, tx pgx.Tx, start jobStart) (JobRun, error) {
	params := start.Params
	if params == nil {
		params = []byte("{}")
	}
	r, err := scanJob(tx.QueryRow(ctx, `INSERT INTO accounting.job_run
		(kind,as_of,pack_version,cutoff,started_at,state,through_journal_id,params)
		VALUES ($1,$2,$3,$4,$4,'claimed',$5,$6) RETURNING `+jobColumns,
		start.Kind, start.Day, start.Version, start.At, start.Through, params))
	if err != nil {
		return r, err
	}
	return r, jobHistory(ctx, tx, r, "", start.At)
}

func runningJob(ctx context.Context, tx pgx.Tx, kind string) (JobRun, error) {
	return scanJob(tx.QueryRow(ctx, "SELECT "+jobColumns+" FROM accounting.job_run WHERE kind=$1 AND state='running'", kind))
}

func loadJob(ctx context.Context, db store.DBTX, id int64) (JobRun, error) {
	return scanJob(db.QueryRow(ctx, "SELECT "+jobColumns+" FROM accounting.job_run WHERE id=$1", id))
}

func changeJob(ctx context.Context, tx pgx.Tx, r *JobRun, state string, at time.Time) error {
	next, err := r.transition(state)
	if err != nil {
		return err
	}
	if state == finished {
		next.FinishedAt = &at
	}
	tag, err := tx.Exec(ctx, `UPDATE accounting.job_run
		SET state=$3, failed=$4, finished_at=$5, revision=revision+1 WHERE id=$1 AND revision=$2`,
		r.ID, r.Revision, next.State, next.Failed, next.FinishedAt)
	if err != nil {
		return jobError(err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	if err := jobHistory(ctx, tx, next, r.State, at); err != nil {
		return err
	}
	if next.Kind == handoffImportKind {
		if err := setImportState(ctx, tx, next.State); err != nil {
			return err
		}
	}
	*r = next
	return nil
}

// Operational history stays local to the transaction. These transitions
// publish no taxpayer or registry events.
func jobHistory(ctx context.Context, tx pgx.Tx, r JobRun, previous string, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO core.history_record
		(target,target_kind,target_revision,action,actor,office,recorded_at,outcome,
		 previous_state,next_state,channel,correlation_reference)
		VALUES ($1,'accounting_job',$2,'job_state','accounting','',$3,'success',$4,$5,'service',$1)`,
		"accounting-job-"+strconv.FormatInt(r.ID, 10), r.Revision, at, previous, r.State)
	return err
}

func advanceJob(ctx context.Context, tx pgx.Tx, r *JobRun, key string) error {
	tag, err := tx.Exec(ctx, `UPDATE accounting.job_run
		SET processed=processed+1, checkpoint=$3, revision=revision+1
		WHERE id=$1 AND revision=$2 AND state='running'`, r.ID, r.Revision, key)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	r.Processed++
	r.Checkpoint = key
	r.Revision++
	return nil
}

// Return the effective state even between lease expiry and a worker's
// takeover. The next owner records the stop and restart under the fence.
func readJobs(ctx context.Context, tx pgx.Tx, q jobQuery, now time.Time) ([]JobRun, error) {
	rows, err := tx.Query(ctx, `SELECT id, kind, to_char(as_of,'YYYY-MM-DD'), cutoff, pack_version,
		CASE WHEN state='running' AND EXISTS (
			SELECT FROM core.job_run l WHERE l.job='accounting' AND l.scope=r.id::text
				AND l.due_window=r.cutoff AND l.expires_at <= $4
		) THEN 'stopped' ELSE state END,
		processed, failed, checkpoint, started_at, finished_at, revision
		FROM accounting.job_run r
		WHERE ($1::bigint=0 OR id=$1) AND ($2='' OR kind=$2) AND ($3::bigint=0 OR id<$3)
		ORDER BY id DESC LIMIT 100`, q.id, q.kind, q.before, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (JobRun, error) { return scanJob(row) })
}
