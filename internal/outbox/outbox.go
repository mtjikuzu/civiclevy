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
	Target               string   `json:"target"`
	TargetKind           string   `json:"target_kind,omitempty"`
	Revision             int      `json:"revision"`
	Action               string   `json:"action"`
	PreviousState        string   `json:"previous_state"`
	NextState            string   `json:"next_state"`
	ChangedFields        []string `json:"changed_fields"`
	Actor                string   `json:"actor,omitempty"`
	Office               string   `json:"office,omitempty"`
	Outcome              string   `json:"outcome,omitempty"`
	Reason               string   `json:"reason,omitempty"`
	Purpose              string   `json:"purpose,omitempty"`
	BasisReference       string   `json:"basis_reference,omitempty"`
	Channel              string   `json:"channel,omitempty"`
	CorrelationReference string   `json:"correlation_reference,omitempty"`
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
	data, err := json.Marshal(event.Data)
	if err != nil {
		return Event{}, fmt.Errorf("encode lifecycle event data: %w", err)
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		return Event{}, fmt.Errorf("encode lifecycle event envelope: %w", err)
	}
	_, err = db.Exec(ctx,
		`INSERT INTO domain_events_outbox
		 (event_id, specversion, event_type, source, subject, revision, sequence,
		  event_time, data, envelope)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		t.Revision, event.Sequence, event.Time, data, envelope,
	)
	if err != nil {
		return Event{}, fmt.Errorf("append lifecycle event: %w", err)
	}
	return event, nil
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
