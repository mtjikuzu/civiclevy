package clearance

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const taskNoticeColumns = `id, case_ref, destination, action, idempotency_key, deadline,
	acknowledgement_state, acknowledged_at, escalation_state, escalated_at,
	escalation_event_id, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTaskNotice(scanner rowScanner) (TaskNotice, error) {
	n := TaskNotice{PayloadSchema: domain.VersionOne("TaskNotice")}
	err := scanner.Scan(
		&n.ID, &n.CaseRef, &n.Destination, &n.Action, &n.IdempotencyKey,
		&n.Deadline, &n.AcknowledgementState, &n.AcknowledgedAt,
		&n.EscalationState, &n.EscalatedAt, &n.EscalationEventID,
		&n.CreatedAt, &n.UpdatedAt,
	)
	return n, err
}

type caseRow struct {
	Reference string
	RetryKey  string
	State     string
	Revision  int
	CreatedAt time.Time
	UpdatedAt time.Time
}

func scanCaseRow(scanner rowScanner) (caseRow, error) {
	var c caseRow
	err := scanner.Scan(&c.Reference, &c.RetryKey, &c.State, &c.Revision, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

func insertTaskNotice(ctx context.Context, tx pgx.Tx, req EnqueueRequest, key string,
	now, deadline time.Time) (TaskNotice, bool, error) {
	escalationState := EscalationPending
	var escalatedAt *time.Time
	if req.EscalatedEventID != "" {
		escalationState = EscalationEscalated
		escalatedAt = &now
	}
	notice, err := scanTaskNotice(tx.QueryRow(ctx,
		`INSERT INTO task_notice
		 (case_ref, destination, action, idempotency_key, deadline,
		  acknowledgement_state, escalation_state, escalated_at, escalation_event_id,
		  created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, 'pending', $6, $7, $8, $9, $9)
		 ON CONFLICT (idempotency_key) DO NOTHING
		 RETURNING `+taskNoticeColumns,
		req.CaseRef, req.Destination, req.Action, key, deadline,
		escalationState, escalatedAt, req.EscalatedEventID, now,
	))
	if err == nil {
		return notice, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return TaskNotice{}, false, fmt.Errorf("insert task notice: %w", err)
	}
	existing, err := scanTaskNotice(tx.QueryRow(ctx,
		`SELECT `+taskNoticeColumns+` FROM task_notice WHERE idempotency_key = $1`, key,
	))
	if err != nil {
		return TaskNotice{}, false, fmt.Errorf("load existing task notice: %w", err)
	}
	return existing, false, nil
}

func loadCase(ctx context.Context, db store.DBTX, reference string) (caseRow, error) {
	row, err := scanCaseRow(db.QueryRow(ctx,
		`SELECT reference, retry_key, state, revision, created_at, updated_at
		 FROM clearance_case WHERE reference = $1`, reference,
	))
	if err != nil {
		return caseRow{}, fmt.Errorf("load clearance case: %w", err)
	}
	return row, nil
}

func selectTaskNotice(ctx context.Context, db store.DBTX, id int64) (TaskNotice, error) {
	notice, err := scanTaskNotice(db.QueryRow(ctx,
		`SELECT `+taskNoticeColumns+` FROM task_notice WHERE id = $1`, id,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskNotice{}, ErrTaskNoticeNotFound
	}
	if err != nil {
		return TaskNotice{}, fmt.Errorf("select task notice: %w", err)
	}
	return notice, nil
}

// DueForEscalation returns at most limit due, unacknowledged, not-yet-escalated
// task notices whose deadline is at or before now, ordered by deadline then id.
func DueForEscalation(ctx context.Context, db store.DBTX, now time.Time, limit int) ([]TaskNotice, error) {
	if db == nil {
		return nil, fmt.Errorf("select due task notices: database unavailable")
	}
	if limit <= 0 {
		limit = escalationBatchSize
	}
	rows, err := db.Query(ctx,
		`SELECT `+taskNoticeColumns+`
		 FROM task_notice
		 WHERE deadline <= $1
		   AND acknowledgement_state = 'pending'
		   AND escalation_state = 'pending'
		 ORDER BY deadline, id
		 LIMIT $2`, now.UTC(), limit,
	)
	if err != nil {
		return nil, fmt.Errorf("select due task notices: %w", err)
	}
	defer rows.Close()

	out := make([]TaskNotice, 0)
	for rows.Next() {
		notice, scanErr := scanTaskNotice(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan due task notice: %w", scanErr)
		}
		out = append(out, notice)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due task notices: %w", err)
	}
	return out, nil
}

func lockDueNotice(ctx context.Context, tx pgx.Tx, id int64, now time.Time) (TaskNotice, bool, error) {
	notice, err := scanTaskNotice(tx.QueryRow(ctx,
		`SELECT `+taskNoticeColumns+`
		 FROM task_notice
		 WHERE id = $1 AND deadline <= $2
		   AND acknowledgement_state = 'pending'
		   AND escalation_state = 'pending'
		 FOR UPDATE`, id, now,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskNotice{}, false, nil
	}
	if err != nil {
		return TaskNotice{}, false, fmt.Errorf("lock due task notice: %w", err)
	}
	return notice, true, nil
}

func markEscalated(ctx context.Context, tx pgx.Tx, id int64, at time.Time, eventID string) error {
	tag, err := tx.Exec(ctx,
		`UPDATE task_notice
		 SET escalation_state = 'escalated', escalated_at = $2,
		     escalation_event_id = $3, updated_at = $2
		 WHERE id = $1 AND escalation_state = 'pending'
		   AND acknowledgement_state = 'pending'`,
		id, at, eventID,
	)
	if err != nil {
		return fmt.Errorf("mark task notice escalated: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("mark task notice escalated: row missing")
	}
	return nil
}

func acknowledgeRow(ctx context.Context, tx pgx.Tx, id int64, now time.Time) (TaskNotice, bool, error) {
	notice, err := scanTaskNotice(tx.QueryRow(ctx,
		`UPDATE task_notice
		 SET acknowledgement_state = 'acknowledged',
		     acknowledged_at = $2,
		     updated_at = $2
		 WHERE id = $1 AND acknowledged_at IS NULL
		 RETURNING `+taskNoticeColumns, id, now,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		existing, err := selectTaskNotice(ctx, tx, id)
		return existing, false, err
	}
	if err != nil {
		return TaskNotice{}, false, fmt.Errorf("acknowledge task notice: %w", err)
	}
	return notice, true, nil
}

type escalationItem struct {
	ID       int64
	Deadline time.Time
	Attempts int
}

// Pending state is the durable cursor on restart. Within a pass, seek past
// exhausted items as well, even if they fill an entire page.
func escalationPage(ctx context.Context, db store.DBTX, lease *jobs.Lease, after escalationItem) ([]escalationItem, error) {
	key := lease.Key()
	rows, err := db.Query(ctx, `
 SELECT n.id,n.deadline,coalesce(f.attempts,0)
 FROM task_notice n LEFT JOIN job_item_failure f
 ON f.job=$1 AND f.scope=$2 AND f.due_window=$3 AND f.item_id=n.id
 WHERE n.deadline <= $4 AND (n.deadline,n.id)>($5,$6)
 AND n.acknowledgement_state='pending' AND n.escalation_state='pending'
 ORDER BY n.deadline,n.id LIMIT $7`, key.Job, key.Scope, key.Window, lease.Cutoff(), after.Deadline, after.ID, escalationBatchSize)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[escalationItem])
}
