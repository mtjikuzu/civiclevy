// Package clearance routes cross-module task notices for clearance cases and
// escalates overdue unacknowledged work through the transactional outbox.
package clearance

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

// TaskRequest describes one task routed by a case commit.
type TaskRequest struct {
	Destination string
	Action      string
}

// CaseCommand commits a clearance case and its required task notices.
type CaseCommand struct {
	Reference string
	RetryKey  string
	Tasks     []TaskRequest
}

// EnqueueRequest asks to route one task notice for a case.
type EnqueueRequest struct {
	CaseRef     string
	RetryKey    string
	Destination string
	Action      string
}

// EscalationResult counts one escalation job pass.
type EscalationResult struct {
	Due       int `json:"due"`
	Escalated int `json:"escalated"`
	Skipped   int `json:"skipped"`
}

// TaskIdempotencyKey derives the unique notice key from the case, the caller's
// retry key, the destination and the action. Length prefixes keep the fields
// unambiguous regardless of their content.
func TaskIdempotencyKey(caseRef, retryKey, destination, action string) string {
	name := fmt.Sprintf("%d:%s|%d:%s|%d:%s|%d:%s",
		len(caseRef), caseRef, len(retryKey), retryKey,
		len(destination), destination, len(action), action)
	sum := sha256.Sum256([]byte(name))
	return "task-" + hex.EncodeToString(sum[:])
}

// TaskOrderingKey derives the ordering key shared by every task produced for
// the same clearance case so delivery preserves per-case order.
func TaskOrderingKey(caseRef string) string {
	return "case:" + caseRef
}
