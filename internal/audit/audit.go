// Package audit writes append-only audit records through a store DBTX so
// callers can record them inside their own transaction. The audit table and
// its update/delete trigger are defined in the store migrations.
package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Actions written to the audit tables.
const (
	ActionProtectedRead = "protected_read"
	ActionRefusal       = "refusal"
)

// Outcomes for recorded read and refusal events. Success, denied and failed
// are distinct values and must never be collapsed into one.
const (
	OutcomeSuccess = "success"
	OutcomeDenied  = "denied"
	OutcomeFailed  = "failed"

	// OutcomeRead and OutcomeRefused keep the earlier helper vocabulary while
	// mapping onto the distinct outcomes above.
	OutcomeRead    = OutcomeSuccess
	OutcomeRefused = OutcomeFailed
)

// Trusted channels recorded with an event. Values come from the service's own
// principal and request handling, never from a client-supplied field.
const (
	ChannelService     = "service"
	ChannelStaff       = "staff"
	ChannelSelfService = "self_service"
	ChannelNone        = "none"
)

// Purposes for protected-read events. They name the read kind without storing
// the looked-up value or any free-form detail.
const (
	PurposeReadDetail    = "read_detail"
	PurposeReadSearch    = "read_search"
	PurposeReadHistory   = "read_history"
	PurposeReadRecipient = "read_recipient"
	PurposeReadTimeline  = "read_timeline"
	PurposeReadProgress  = "read_progress"
	PurposeReadChanges   = "read_changes"
)

// Record is one append-only audit entry.
type Record struct {
	Actor      domain.PrincipalID
	Office     string
	RequestID  string
	Action     string
	Target     string
	Outcome    string
	Reason     string
	Purpose    string
	Channel    string
	TargetKind string
	Scope      string
}

// Event carries the trusted context shared by protected-read and refusal
// events. Target is the opaque target carried by the legacy audit row; denied
// reads and failed actions pass their categorical target kind as Target so no
// reference from another record is disclosed.
type Event struct {
	Actor       domain.PrincipalID
	Office      string
	Channel     string
	Purpose     string
	Correlation string
	Target      string
	TargetKind  string
	Reason      string
	Scope       string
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
	return w.writeAuditRow(ctx, db, r, w.clock.Now())
}

func (w *Writer) writeAuditRow(ctx context.Context, db store.DBTX, r Record, at time.Time) error {
	_, err := db.Exec(ctx,
		`INSERT INTO audit_record
		 (actor, office, request_id, action, target, outcome, reason, recorded_at,
		  purpose, channel, target_kind, scope)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		string(r.Actor), r.Office, r.RequestID, r.Action, r.Target, r.Outcome, r.Reason, at,
		r.Purpose, r.Channel, r.TargetKind, r.Scope,
	)
	if err != nil {
		return fmt.Errorf("write audit record: %w", err)
	}
	return nil
}

// RecordRead records a successful protected read in both append-only event
// stores. Target holds the opaque reference used by the legacy audit record;
// TargetKind is the categorical kind. The history event stores only the
// categorical target kind so read events never join a record's change history.
func (w *Writer) RecordRead(ctx context.Context, db store.DBTX, e Event) error {
	return w.recordEvent(ctx, db, ActionProtectedRead, OutcomeSuccess, e)
}

// RecordReadDenied records a protected read that the authorization decision
// refused. The event carries the outcome and target kind only.
func (w *Writer) RecordReadDenied(ctx context.Context, db store.DBTX, e Event) error {
	return w.recordEvent(ctx, db, ActionRefusal, OutcomeDenied, e)
}

// RecordActionFailed records a write action refused or failed on a permission
// or business-rule check without changing business state.
func (w *Writer) RecordActionFailed(ctx context.Context, db store.DBTX, e Event) error {
	return w.recordEvent(ctx, db, ActionRefusal, OutcomeFailed, e)
}

func (w *Writer) recordEvent(ctx context.Context, db store.DBTX, action, outcome string, e Event) error {
	now := w.clock.Now()
	if err := w.writeAuditRow(ctx, db, Record{
		Actor:      e.Actor,
		Office:     e.Office,
		RequestID:  e.Correlation,
		Action:     action,
		Target:     e.Target,
		Outcome:    outcome,
		Reason:     e.Reason,
		Purpose:    e.Purpose,
		Channel:    e.Channel,
		TargetKind: e.TargetKind,
		Scope:      e.Scope,
	}, now); err != nil {
		return err
	}
	target := e.TargetKind
	if target == "" {
		target = e.Target
	}
	_, err := db.Exec(ctx,
		`INSERT INTO history_record
		 (target, target_revision, action, actor, office, recorded_at, outcome,
		  previous_state, next_state, changed_fields, reason, purpose,
		  basis_reference, channel, correlation_reference, target_kind)
		 VALUES ($1, NULL, $2, $3, $4, $5, $6, '', '', '{}', $7, $8, '', $9, $10, $11)`,
		target, action, string(e.Actor), e.Office, now, outcome,
		e.Reason, e.Purpose, e.Channel, e.Correlation, e.TargetKind,
	)
	if err != nil {
		return fmt.Errorf("write history event: %w", err)
	}
	return nil
}

// ProtectedRead records a protected read through the legacy helper surface.
func (w *Writer) ProtectedRead(ctx context.Context, db store.DBTX, actor domain.PrincipalID, office, requestID, target, reason string) error {
	return w.Write(ctx, db, Record{
		Actor:      actor,
		Office:     office,
		RequestID:  requestID,
		Action:     ActionProtectedRead,
		Target:     target,
		Outcome:    OutcomeRead,
		Reason:     reason,
		Purpose:    reason,
		TargetKind: target,
	})
}

// Refusal records a refused command through the legacy helper surface.
func (w *Writer) Refusal(ctx context.Context, db store.DBTX, actor domain.PrincipalID, office, requestID, target, reason string) error {
	return w.Write(ctx, db, Record{
		Actor:      actor,
		Office:     office,
		RequestID:  requestID,
		Action:     ActionRefusal,
		Target:     target,
		Outcome:    OutcomeRefused,
		Reason:     reason,
		Purpose:    reason,
		TargetKind: target,
	})
}
