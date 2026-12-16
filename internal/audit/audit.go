// Package audit writes append-only audit records through a store DBTX so
// callers can record them inside their own transaction. The audit table and
// its update/delete trigger are defined in the store migrations.
package audit

import (
	"context"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Actions written to the audit table.
const (
	ActionProtectedRead = "protected_read"
	ActionRefusal       = "refusal"
)

// Outcomes for the helpers.
const (
	OutcomeRead    = "read"
	OutcomeRefused = "refused"
)

// Record is one append-only audit entry.
type Record struct {
	Actor     domain.PrincipalID
	Office    string
	RequestID string
	Action    string
	Target    string
	Outcome   string
	Reason    string
}

// Writer writes audit records with time supplied by a clock.Clock.
type Writer struct {
	clock clock.Clock
}

// NewWriter returns a Writer using c for recorded_at.
func NewWriter(c clock.Clock) *Writer {
	return &Writer{clock: c}
}

// Write inserts r into the audit table. db may be a pool or a transaction.
func (w *Writer) Write(ctx context.Context, db store.DBTX, r Record) error {
	_, err := db.Exec(ctx,
		`INSERT INTO audit_record
		 (actor, office, request_id, action, target, outcome, reason, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		string(r.Actor), r.Office, r.RequestID, r.Action, r.Target, r.Outcome, r.Reason, w.clock.Now(),
	)
	if err != nil {
		return fmt.Errorf("write audit record: %w", err)
	}
	return nil
}

// ProtectedRead records a protected read.
func (w *Writer) ProtectedRead(ctx context.Context, db store.DBTX, actor domain.PrincipalID, office, requestID, target, reason string) error {
	return w.Write(ctx, db, Record{
		Actor:     actor,
		Office:    office,
		RequestID: requestID,
		Action:    ActionProtectedRead,
		Target:    target,
		Outcome:   OutcomeRead,
		Reason:    reason,
	})
}

// Refusal records a refused command.
func (w *Writer) Refusal(ctx context.Context, db store.DBTX, actor domain.PrincipalID, office, requestID, target, reason string) error {
	return w.Write(ctx, db, Record{
		Actor:     actor,
		Office:    office,
		RequestID: requestID,
		Action:    ActionRefusal,
		Target:    target,
		Outcome:   OutcomeRefused,
		Reason:    reason,
	})
}
