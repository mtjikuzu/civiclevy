package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type deadlineApplication struct {
	Reference, Office, State, Purpose string
	Revision                          int
	Submitted                         time.Time
	Returned                          *time.Time
	ReturnRevision                    *int
}

// Lock applications before reading their referrals. A correction continues
// through draft edits until resubmission replaces submitted_at.
func deadlineApplications(ctx context.Context, tx pgx.Tx) ([]deadlineApplication, error) {
	rows, err := tx.Query(ctx, `
		SELECT a.reference, a.office, a.state, a.purpose, a.revision, a.submitted_at,
		       h.recorded_at, h.target_revision
		FROM party_application a
		LEFT JOIN LATERAL (
		    SELECT recorded_at, target_revision FROM history_record
		    WHERE target = a.reference AND action = 'application_returned'
		      AND recorded_at >= a.submitted_at
		    ORDER BY id DESC LIMIT 1
		) h ON a.state IN ('returned', 'draft')
		WHERE a.submitted_at IS NOT NULL AND a.state IN ('submitted', 'held', 'returned', 'draft')
		ORDER BY a.reference FOR UPDATE OF a`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[deadlineApplication])
}

// Read only the timing and identity of referrals, without opinion or evidence data.
func deadlineReferrals(ctx context.Context, tx pgx.Tx, apps []deadlineApplication) (map[string][]LegalReferral, error) {
	refs := make([]string, len(apps))
	for i, app := range apps {
		refs[i] = app.Reference
	}
	rows, err := tx.Query(ctx, `
		SELECT application, reference, state, created_at, updated_at
		FROM legal_referral WHERE registration IS NULL AND application = ANY($1)
		ORDER BY application, created_at, updated_at, reference`, refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byApp := make(map[string][]LegalReferral)
	for rows.Next() {
		var r LegalReferral
		if err := rows.Scan(&r.Application, &r.Reference, &r.State, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		byApp[r.Application] = append(byApp[r.Application], r)
	}
	return byApp, rows.Err()
}

func insertDeadlineNotice(ctx context.Context, db store.DBTX, e outbox.TaskEscalation) (int64, error) {
	tag, err := db.Exec(ctx, `INSERT INTO clearance_case (reference,retry_key,state,revision,created_at,updated_at)
		 VALUES ($1,$2,'open',1,$3,$3) ON CONFLICT (reference) DO NOTHING`, e.CaseReference, e.IdempotencyKey, e.Time)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 1 {
		if err := audit.RecordClearanceCreation(ctx, db, e.CaseReference, e.Time); err != nil {
			return 0, err
		}
	}
	var id int64
	err = db.QueryRow(ctx, `INSERT INTO task_notice
		 (case_ref,destination,action,idempotency_key,deadline,acknowledgement_state,
		  escalation_state,escalated_at,escalation_event_id,created_at,updated_at)
		 VALUES ($1,$2,$3,$4,$5,'pending','escalated',$6,$7,$6,$6)
		 ON CONFLICT (idempotency_key) DO NOTHING RETURNING id`,
		e.CaseReference, e.Destination, e.TaskAction, e.IdempotencyKey, e.Deadline, e.Time, outbox.TaskEscalationEventID(e.IdempotencyKey)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return id, audit.RecordTaskCreation(ctx, db, id, "escalated", e.RequestID, e.Time)
}

func listOverdueReviews(ctx context.Context, db store.DBTX, office string) ([]Application, error) {
	return listApplicationQueue(ctx, db, office, ` AND EXISTS (SELECT FROM task_notice t
		 WHERE t.idempotency_key = 'registration_review:' || a.reference || ':' || a.revision::text
		 AND t.escalation_state='escalated')`)
}
