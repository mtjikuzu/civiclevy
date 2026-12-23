// Package clearance routes cross-module task notices for clearance cases and
// escalates overdue unacknowledged work through the transactional outbox.
package clearance

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// Destinations, actions and lifecycle states stored on a task notice.
const (
	DestinationFiling      = outbox.TaskDestinationFiling
	DestinationAccounting  = outbox.TaskDestinationAccounting
	DestinationRefunds     = outbox.TaskDestinationRefunds
	DestinationAudit       = outbox.TaskDestinationAudit
	DestinationEnforcement = outbox.TaskDestinationEnforcement
	ActionRefund           = "refund"

	AcknowledgementPending      = "pending"
	AcknowledgementAcknowledged = "acknowledged"
	EscalationPending           = "pending"
	EscalationEscalated         = "escalated"

	CaseStateOpen = "open"

	defaultTaskNoticeSLADays = 2
	escalationBatchSize      = 100
)

// Sentinel errors returned by the clearance service.
var (
	ErrTaskNoticeNotFound = domain.NewError(domain.CodeNotFound, "task notice not found")
	ErrInvalidTaskNotice  = domain.NewError(domain.CodeInvalid, "invalid task notice request")
)

// TaskNotice is one queued cross-module task linked to its owning case.
type TaskNotice struct {
	domain.PayloadSchema
	ID                   int64      `json:"id"`
	CaseRef              string     `json:"case_ref"`
	Destination          string     `json:"destination"`
	Action               string     `json:"action"`
	IdempotencyKey       string     `json:"idempotency_key"`
	Deadline             time.Time  `json:"deadline"`
	AcknowledgementState string     `json:"acknowledgement_state"`
	AcknowledgedAt       *time.Time `json:"acknowledged_at,omitempty"`
	EscalationState      string     `json:"escalation_state"`
	EscalatedAt          *time.Time `json:"escalated_at,omitempty"`
	EscalationEventID    string     `json:"escalation_event_id,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

// Case is a clearance case together with the task notices committed with it.
type Case struct {
	Reference string       `json:"reference"`
	RetryKey  string       `json:"retry_key,omitempty"`
	State     string       `json:"state"`
	Revision  int          `json:"revision"`
	Tasks     []TaskNotice `json:"tasks"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
}

// TaskDetail carries the optional routing detail that registration producers
// set when a notice needs more than the service defaults. The zero value gives
// the standard notice: derived key, clock time, pack SLA deadline, default
// event type and a pending acknowledgement and escalation state.
type TaskDetail struct {
	// SubjectRef is the case the task is about when it differs from the
	// clearance case that holds the notice. It scopes the idempotency key, the
	// ordering key and the event payload. Empty means the clearance case.
	SubjectRef string
	// IdempotencyKey replaces the derived key for producers whose keys are
	// already part of a stored contract.
	IdempotencyKey string
	// Deadline replaces the pack SLA deadline.
	Deadline time.Time
	// At replaces the service clock for the notice, case and event times.
	At time.Time
	// EventType replaces the default task event type.
	EventType string
	// CorrelationReference and BasisReference are carried on the task event.
	// The correlation also tags the notice creation audit row.
	CorrelationReference string
	BasisReference       string
	// TaxType through RefundReference are carried in the task event payload.
	TaxType            string
	Registration       string
	ReturnReference    string
	OwnerNoticeEventID string
	RefundReference    string
	// QueueOnly records the notice for an in-house work queue and appends no
	// task event, for destinations outside the outbox task destination set.
	QueueOnly bool
	// EscalatedEventID stores the notice already escalated under that event id,
	// for a producer that emits the escalation itself. No task event is routed.
	EscalatedEventID string
}

// TaskRequest describes one task routed by a case commit.
type TaskRequest struct {
	TaskDetail
	Destination string
	Action      string
}

// CaseCommand commits a clearance case and its required task notices. At, when
// set, replaces the service clock for the case and its notices.
type CaseCommand struct {
	Reference string
	RetryKey  string
	At        time.Time
	Tasks     []TaskRequest
}

// EnqueueRequest asks to route one task notice for a case.
type EnqueueRequest struct {
	TaskDetail
	CaseRef     string
	RetryKey    string
	Destination string
	Action      string
}

// EscalationResult counts one escalation job pass.
type EscalationResult struct {
	Due        int `json:"due"`
	Escalated  int `json:"escalated"`
	Skipped    int `json:"skipped"`
	Unresolved int `json:"unresolved"`
}

// TaskIdempotencyKey derives the unique notice key from the case, the caller's
// retry key, the destination and the action. Length prefixes keep the fields
// unambiguous regardless of their content.
func TaskIdempotencyKey(caseRef, retryKey, destination, action string) string {
	return outbox.TaskIdempotencyKey(caseRef, retryKey, destination, action)
}

// TaskOrderingKey derives the ordering key shared by every task produced for
// the same clearance case so delivery preserves per-case order.
func TaskOrderingKey(caseRef string) string {
	return "case:" + caseRef
}
