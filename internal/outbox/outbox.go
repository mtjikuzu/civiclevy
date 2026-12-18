// Package outbox stores versioned CloudEvents 1.0 lifecycle events in the
// PostgreSQL transactional outbox.
package outbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// CloudEvents 1.0 envelope values written to the outbox.
const (
	SpecVersion = "1.0"
	Source      = "urn:civiclevy:registry"
	// ActionTaskEscalated is the event action emitted for an overdue task notice.
	ActionTaskEscalated = "task_escalated"
)

// Event is one CloudEvents 1.0 envelope for a lifecycle transition.
// Sequence is also carried as a CloudEvents extension attribute so the stored
// envelope orders steps within one subject revision.
type Event struct {
	SpecVersion string         `json:"specversion"`
	ID          string         `json:"id"`
	Source      string         `json:"source"`
	Type        string         `json:"type"`
	Subject     string         `json:"subject"`
	Time        time.Time      `json:"time"`
	Sequence    int            `json:"sequence"`
	Data        TransitionData `json:"data"`
}

// TransitionData is the data payload of a lifecycle transition event.
type TransitionData struct {
	Target               string     `json:"target"`
	TargetKind           string     `json:"target_kind,omitempty"`
	Revision             int        `json:"revision"`
	Action               string     `json:"action"`
	PreviousState        string     `json:"previous_state"`
	NextState            string     `json:"next_state"`
	ChangedFields        []string   `json:"changed_fields"`
	Actor                string     `json:"actor,omitempty"`
	Office               string     `json:"office,omitempty"`
	Outcome              string     `json:"outcome,omitempty"`
	Reason               string     `json:"reason,omitempty"`
	Purpose              string     `json:"purpose,omitempty"`
	BasisReference       string     `json:"basis_reference,omitempty"`
	Channel              string     `json:"channel,omitempty"`
	CorrelationReference string     `json:"correlation_reference,omitempty"`
	IdempotencyKey       string     `json:"idempotency_key,omitempty"`
	CaseReference        string     `json:"case_reference,omitempty"`
	Destination          string     `json:"destination,omitempty"`
	TaskAction           string     `json:"task_action,omitempty"`
	TaskNoticeID         int64      `json:"task_notice_id,omitempty"`
	TaskDeadline         *time.Time `json:"task_deadline,omitempty"`
}

// Transition is one lifecycle step to append to the outbox.
type Transition struct {
	Subject              string
	TargetKind           string
	Revision             int
	Action               string
	PreviousState        string
	NextState            string
	ChangedFields        []string
	Actor                string
	Office               string
	Outcome              string
	Reason               string
	Purpose              string
	BasisReference       string
	Channel              string
	CorrelationReference string
	Time                 time.Time
}

// TaskEscalation is one overdue task notice escalation appended to the
// outbox. Its event id is derived from the notice idempotency key so retries
// and crashes cannot emit a second escalation for the same notice.
type TaskEscalation struct {
	NoticeID       int64
	CaseReference  string
	IdempotencyKey string
	Destination    string
	TaskAction     string
	Deadline       time.Time
	Actor          string
	Office         string
	RequestID      string
	Time           time.Time
}

// EventType returns the CloudEvents type for one transition action.
func EventType(action string) string {
	return "io.civiclevy.registry." + action
}

// EventID derives a stable id from the transition identity. Separate steps in
// the same revision stay distinct because sequence and states are part of the
// hashed name.
func EventID(subject string, revision, sequence int, action, previousState, nextState string) string {
	name := fmt.Sprintf("%s|%d|%d|%s|%s|%s", subject, revision, sequence, action, previousState, nextState)
	sum := sha256.Sum256([]byte(name))
	return "evt-" + hex.EncodeToString(sum[:])
}

// NewEvent builds the CloudEvents 1.0 envelope for t at sequence.
func NewEvent(t Transition, sequence int) Event {
	fields := t.ChangedFields
	if fields == nil {
		fields = []string{}
	}
	return Event{
		SpecVersion: SpecVersion,
		ID:          EventID(t.Subject, t.Revision, sequence, t.Action, t.PreviousState, t.NextState),
		Source:      Source,
		Type:        EventType(t.Action),
		Subject:     t.Subject,
		Time:        t.Time.UTC(),
		Sequence:    sequence,
		Data: TransitionData{
			Target:               t.Subject,
			TargetKind:           t.TargetKind,
			Revision:             t.Revision,
			Action:               t.Action,
			PreviousState:        t.PreviousState,
			NextState:            t.NextState,
			ChangedFields:        fields,
			Actor:                t.Actor,
			Office:               t.Office,
			Outcome:              t.Outcome,
			Reason:               t.Reason,
			Purpose:              t.Purpose,
			BasisReference:       t.BasisReference,
			Channel:              t.Channel,
			CorrelationReference: t.CorrelationReference,
		},
	}
}

// AppendTransition appends t to the outbox using db, which may be a pool or a
// transaction. Writes made through a transaction commit or roll back with it.
func AppendTransition(ctx context.Context, db store.DBTX, t Transition) (Event, error) {
	if t.Subject == "" || t.Revision < 0 || t.Action == "" || t.PreviousState == "" ||
		t.NextState == "" || t.Time.IsZero() {
		return Event{}, fmt.Errorf("invalid lifecycle transition for subject %q action %q", t.Subject, t.Action)
	}
	sequence, err := nextSequence(ctx, db, t.Subject, t.Revision)
	if err != nil {
		return Event{}, err
	}
	event := NewEvent(t, sequence)
	if err := writeEvent(ctx, db, event, t.Revision, false); err != nil {
		return Event{}, err
	}
	return event, nil
}

// TaskEscalationEventID derives the stable per-notice escalation event id.
func TaskEscalationEventID(idempotencyKey string) string {
	sum := sha256.Sum256([]byte("task-escalation|" + idempotencyKey))
	return "esc-" + hex.EncodeToString(sum[:])
}

// AppendTaskEscalation appends one overdue task escalation event through db,
// which may be a pool or a transaction. The insert is idempotent on the stable
// per-notice event id, so a retry or a crash between the outbox insert and the
// notice mark never emits a second escalation.
func AppendTaskEscalation(ctx context.Context, db store.DBTX, e TaskEscalation) (Event, error) {
	if e.IdempotencyKey == "" || e.CaseReference == "" || e.Destination == "" ||
		e.TaskAction == "" || e.Deadline.IsZero() || e.Time.IsZero() {
		return Event{}, fmt.Errorf("invalid task escalation for notice %d", e.NoticeID)
	}
	subject := "task-notice:" + e.IdempotencyKey
	deadline := e.Deadline.UTC()
	event := Event{
		SpecVersion: SpecVersion,
		ID:          TaskEscalationEventID(e.IdempotencyKey),
		Source:      Source,
		Type:        EventType(ActionTaskEscalated),
		Subject:     subject,
		Time:        e.Time.UTC(),
		Sequence:    1,
		Data: TransitionData{
			Target:               e.CaseReference,
			TargetKind:           "clearance-case",
			Revision:             1,
			Action:               ActionTaskEscalated,
			PreviousState:        "pending",
			NextState:            "escalated",
			ChangedFields:        []string{"escalation_state"},
			Actor:                e.Actor,
			Office:               e.Office,
			Reason:               "task_notice_deadline_elapsed",
			Purpose:              "task_escalation",
			CorrelationReference: e.RequestID,
			IdempotencyKey:       e.IdempotencyKey,
			CaseReference:        e.CaseReference,
			Destination:          e.Destination,
			TaskAction:           e.TaskAction,
			TaskNoticeID:         e.NoticeID,
			TaskDeadline:         &deadline,
		},
	}
	if err := writeEvent(ctx, db, event, 1, true); err != nil {
		return Event{}, err
	}
	return event, nil
}

// writeEvent stores one CloudEvents envelope. When idempotent is true, an
// existing event with the same event_id is left untouched.
func writeEvent(ctx context.Context, db store.DBTX, event Event, revision int, idempotent bool) error {
	data, err := json.Marshal(event.Data)
	if err != nil {
		return fmt.Errorf("encode lifecycle event data: %w", err)
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode lifecycle event envelope: %w", err)
	}
	query := `INSERT INTO domain_events_outbox
		 (event_id, specversion, event_type, source, subject, revision, sequence,
		  event_time, data, envelope)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`
	if idempotent {
		query += ` ON CONFLICT (event_id) DO NOTHING`
	}
	_, err = db.Exec(ctx, query,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		revision, event.Sequence, event.Time, data, envelope,
	)
	if err != nil {
		return fmt.Errorf("append lifecycle event: %w", err)
	}
	return nil
}

func nextSequence(ctx context.Context, db store.DBTX, subject string, revision int) (int, error) {
	var sequence int
	err := db.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1
		 FROM domain_events_outbox
		 WHERE subject = $1 AND revision = $2`, subject, revision,
	).Scan(&sequence)
	if err != nil {
		return 0, fmt.Errorf("next lifecycle event sequence: %w", err)
	}
	return sequence, nil
}
