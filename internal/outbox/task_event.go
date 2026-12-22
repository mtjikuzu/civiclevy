package outbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Task event contract and closed destination set.
const (
	// TaskEventSchemaVersion is the supported schema version of a clearance
	// task event payload.
	TaskEventSchemaVersion = 1
	// ActionTaskRouted is the lifecycle action of a versioned clearance task
	// event appended inside the notice transaction.
	ActionTaskRouted = "task_routed"
	// TaskEventType is the CloudEvents type of a clearance task event.
	TaskEventType = "io.civiclevy.clearance.task"
	// RefundClearanceEventType is the CloudEvents type of the Accounting
	// refund clearance task event emitted by a credit balance gate.
	RefundClearanceEventType = "registry.tpn.refund_clearance"

	// Task destinations are the closed set of local consumer destinations.
	TaskDestinationFiling      = "filing"
	TaskDestinationAccounting  = "accounting"
	TaskDestinationRefunds     = "refunds"
	TaskDestinationAudit       = "audit"
	TaskDestinationEnforcement = "enforcement"
)

var taskDestinations = []string{
	TaskDestinationFiling,
	TaskDestinationAccounting,
	TaskDestinationRefunds,
	TaskDestinationAudit,
	TaskDestinationEnforcement,
}

// TaskDestinationNames returns the closed set of task destinations.
func TaskDestinationNames() []string {
	out := make([]string, len(taskDestinations))
	copy(out, taskDestinations)
	return out
}

// IsTaskDestination reports whether destination belongs to the closed task
// destination set.
func IsTaskDestination(destination string) bool {
	for _, candidate := range taskDestinations {
		if destination == candidate {
			return true
		}
	}
	return false
}

// TaskEvent is one versioned clearance task event appended to the outbox when a
// notice transaction creates a task. EventID, EventType, Subject, Time and
// Sequence are populated when reading stored events; callers appending an event
// set SchemaVersion, TaskID, Destination, IdempotencyKey, OrderingKey, Payload
// and Time.
type TaskEvent struct {
	EventID              string
	EventType            string
	Subject              string
	Sequence             int
	SchemaVersion        int
	TaskID               int64
	Destination          string
	IdempotencyKey       string
	OrderingKey          string
	Payload              TaskPayload
	CorrelationReference string
	BasisReference       string
	Time                 time.Time
}

// TaskEventID derives the stable event id and deduplication key for one task
// from its idempotency key, so retries and replays converge on one event.
func TaskEventID(idempotencyKey string) string {
	sum := sha256.Sum256([]byte("task-event|" + idempotencyKey))
	return "taskevt-" + hex.EncodeToString(sum[:])
}

// AppendTaskEvent appends one versioned clearance task event through db, which
// may be a pool or a transaction. The write shares the caller's transaction
// boundary and the event id is derived from the task idempotency key so a
// replay leaves exactly one stored event.
func AppendTaskEvent(ctx context.Context, db store.DBTX, e TaskEvent) (Event, error) {
	if err := validateTaskEventVersion(e.SchemaVersion); err != nil {
		return Event{}, err
	}
	if e.TaskID <= 0 {
		return Event{}, fmt.Errorf("invalid task event: task id %d", e.TaskID)
	}
	if e.IdempotencyKey == "" || e.OrderingKey == "" {
		return Event{}, fmt.Errorf("invalid task event for task %d: missing identifier", e.TaskID)
	}
	if e.Time.IsZero() {
		return Event{}, fmt.Errorf("invalid task event for task %d: missing time", e.TaskID)
	}
	payload, err := validateTaskDestinationAndPayload(e.Destination, e.Payload)
	if err != nil {
		return Event{}, err
	}
	eventType, err := taskEventTypeOrDefault(e.EventType)
	if err != nil {
		return Event{}, err
	}
	deadline := payload.Deadline.UTC()
	sequence, err := nextSequence(ctx, db, e.OrderingKey, 1)
	if err != nil {
		return Event{}, err
	}
	event := Event{
		SpecVersion: SpecVersion,
		ID:          TaskEventID(e.IdempotencyKey),
		Source:      Source,
		Type:        eventType,
		Subject:     e.OrderingKey,
		Time:        e.Time.UTC(),
		Sequence:    sequence,
		Data: TransitionData{
			Target:                payload.CaseReference,
			TargetKind:            "clearance-task",
			Revision:              1,
			Action:                ActionTaskRouted,
			PreviousState:         pendingState,
			NextState:             "routed",
			ChangedFields:         []string{"task_routed"},
			Purpose:               "clearance_task",
			BasisReference:        e.BasisReference,
			CorrelationReference:  e.CorrelationReference,
			SchemaID:              transitionSchema,
			SchemaVersion:         e.SchemaVersion,
			TaskID:                e.TaskID,
			IdempotencyKey:        e.IdempotencyKey,
			OrderingKey:           e.OrderingKey,
			CaseReference:         payload.CaseReference,
			Destination:           e.Destination,
			TaskAction:            payload.Action,
			TaskNoticeID:          e.TaskID,
			TaskDeadline:          &deadline,
			TaskPayload:           &payload,
			RegistrationReference: payload.Registration,
		},
	}
	if err := writeEvent(ctx, db, event, 1, true); err != nil {
		return Event{}, err
	}
	return loadTaskEventEnvelope(ctx, db, event.ID)
}

func loadTaskEventEnvelope(ctx context.Context, db store.DBTX, eventID string) (Event, error) {
	var raw []byte
	if err := db.QueryRow(ctx,
		`SELECT envelope FROM domain_events_outbox WHERE event_id = $1`, eventID,
	).Scan(&raw); err != nil {
		return Event{}, fmt.Errorf("load task event %s: %w", eventID, err)
	}
	var event Event
	if err := json.Unmarshal(raw, &event); err != nil {
		return Event{}, fmt.Errorf("decode task event %s: %w", eventID, err)
	}
	return event, nil
}

// ReadTaskEvent reads and validates one stored task event. An unsupported
// schema version, missing identifier or unknown/missing destination returns a
// clear error instead of guessing.
func ReadTaskEvent(event Event) (TaskEvent, error) {
	if event.ID == "" {
		return TaskEvent{}, fmt.Errorf("invalid task event: missing event id")
	}
	task, err := readTaskData(event.Data)
	if err != nil {
		return TaskEvent{}, fmt.Errorf("read task event %s: %w", event.ID, err)
	}
	task.EventID = event.ID
	task.EventType = event.Type
	task.Subject = event.Subject
	task.Sequence = event.Sequence
	task.Time = event.Time
	return task, nil
}

// DecodeTaskEventPayload decodes and validates one raw task event data payload.
func DecodeTaskEventPayload(data []byte) (TaskEvent, error) {
	var payload TransitionData
	if err := json.Unmarshal(data, &payload); err != nil {
		return TaskEvent{}, fmt.Errorf("%w: decode task event payload: %w", domain.ErrMalformedPayload, err)
	}
	return readTaskData(payload)
}

func readTaskData(payload TransitionData) (TaskEvent, error) {
	if err := validateTaskEventVersion(payload.SchemaVersion); err != nil {
		return TaskEvent{}, err
	}
	task, err := parseTaskData(payload)
	if err != nil {
		return TaskEvent{}, fmt.Errorf("%w: %w", domain.ErrMalformedPayload, err)
	}
	return task, nil
}

func parseTaskData(payload TransitionData) (TaskEvent, error) {
	if payload.SchemaID != "" && payload.SchemaID != transitionSchema {
		return TaskEvent{}, fmt.Errorf("invalid task schema")
	}
	if payload.SchemaID != "" && payload.TaskPayload == nil {
		return TaskEvent{}, fmt.Errorf("missing task payload")
	}
	if payload.TaskID <= 0 {
		return TaskEvent{}, fmt.Errorf("invalid task event payload: task id %d", payload.TaskID)
	}
	if payload.IdempotencyKey == "" || payload.OrderingKey == "" {
		return TaskEvent{}, fmt.Errorf("invalid task event payload: missing identifier")
	}
	taskPayload, err := payload.canonicalTask()
	if err != nil {
		return TaskEvent{}, err
	}
	return TaskEvent{
		SchemaVersion:        payload.SchemaVersion,
		TaskID:               payload.TaskID,
		Destination:          payload.Destination,
		IdempotencyKey:       payload.IdempotencyKey,
		OrderingKey:          payload.OrderingKey,
		Payload:              taskPayload,
		CorrelationReference: payload.CorrelationReference,
		BasisReference:       payload.BasisReference,
	}, nil
}

func validateTaskEventVersion(version int) error {
	if version != TaskEventSchemaVersion {
		return fmt.Errorf("%w: unsupported task event schema version %d: want %d", domain.ErrUnknownVersion, version, TaskEventSchemaVersion)
	}
	return nil
}

func taskEventTypeOrDefault(eventType string) (string, error) {
	switch eventType {
	case "":
		return TaskEventType, nil
	case TaskEventType, RefundClearanceEventType:
		return eventType, nil
	default:
		return "", fmt.Errorf("unsupported task event type %q", eventType)
	}
}

func validateTaskDestinationAndPayload(destination string, payload TaskPayload) (TaskPayload, error) {
	if destination == "" {
		return TaskPayload{}, fmt.Errorf("invalid task event: missing destination")
	}
	if !IsTaskDestination(destination) {
		return TaskPayload{}, fmt.Errorf("unknown task destination %q", destination)
	}
	if payload.CaseReference == "" || payload.Action == "" || payload.Deadline.IsZero() {
		return TaskPayload{}, fmt.Errorf("invalid task event payload for destination %q", destination)
	}
	payload.Deadline = payload.Deadline.UTC()
	return payload, nil
}

// TaskIdempotencyKey identifies one routed task across clearance producers.
func TaskIdempotencyKey(caseRef, retryKey, destination, action string) string {
	name := fmt.Sprintf("%d:%s|%d:%s|%d:%s|%d:%s",
		len(caseRef), caseRef, len(retryKey), retryKey,
		len(destination), destination, len(action), action)
	sum := sha256.Sum256([]byte(name))
	return "task-" + hex.EncodeToString(sum[:])
}
