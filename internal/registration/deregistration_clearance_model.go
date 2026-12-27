package registration

import (
	"sort"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// Deregistration clearance lifecycle states and refund request states.
const (
	DeregistrationClearanceStateBlocked = "blocked"
	DeregistrationClearanceStateCleared = "cleared"

	DeregistrationRefundStateRequested = "requested"
	DeregistrationRefundStateConfirmed = "confirmed"
	DeregistrationRefundStateRejected  = "rejected"
)

// Destination queues for deregistration clearance task routing. Collection,
// accounting and enforcement reuse the suspension clearance destinations.
const (
	DeregistrationTaskDestinationAudit         = "audit"
	DeregistrationTaskDestinationObjection     = "objection"
	DeregistrationTaskDestinationCollection    = SuspensionTaskDestinationCollection
	DeregistrationTaskDestinationEnforcement   = SuspensionTaskDestinationEnforcement
	DeregistrationTaskDestinationReturnOfficer = "return_officer"
	DeregistrationTaskDestinationAccounting    = SuspensionTaskDestinationAccounting
	DeregistrationTaskDestinationCaseOwner     = "case_owner"
)

// Actions recorded on deregistration clearance task notices.
const (
	DeregistrationTaskActionOpenCase    = "open_case"
	DeregistrationTaskActionPostReturn  = "post_return"
	DeregistrationTaskActionCollection  = SuspensionTaskActionCollection
	DeregistrationTaskActionRefund      = SuspensionTaskActionRefund
	DeregistrationTaskActionEnforcement = SuspensionTaskActionEnforcement
)

// Reasons recorded with each deregistration clearance gate result.
const (
	DeregistrationReasonNoOpenCases             = "no_open_cases"
	DeregistrationReasonOpenCases               = "open_cases"
	DeregistrationReasonNoOutstandingReturns    = "no_outstanding_returns"
	DeregistrationReasonUnfiledReturn           = "unfiled_return"
	DeregistrationReasonUnpostedReturn          = "unposted_return"
	DeregistrationReasonUnpostedReturnEscalated = "unposted_return_escalated"
	DeregistrationReasonZeroBalance             = "zero_balance"
	DeregistrationReasonDebitWithinTolerance    = "debit_within_tolerance"
	DeregistrationReasonDebitAboveTolerance     = "debit_above_tolerance"
	DeregistrationReasonPostedNotYetDue         = "posted_not_yet_due"
	DeregistrationReasonPayoutAccount           = "verified_payout_account_required"
	DeregistrationReasonCreditRefundPending     = "credit_refund_pending"
	DeregistrationReasonCreditRefundConfirmed   = "credit_refund_confirmed"
	DeregistrationReasonCreditRefundRejected    = "credit_refund_rejected"

	DeregistrationReasonClearanceMissing = "missing_clearance"
	DeregistrationReasonClearanceStale   = "stale_clearance"
)

const deregistrationReasonDefault = "not_clear"

// Deregistration clearance sentinel errors.
var (
	ErrDeregistrationClearanceNotFound = domain.NewError(domain.CodeNotFound, "deregistration clearance not found")
	ErrDeregistrationRefundNotFound    = domain.NewError(domain.CodeNotFound, "deregistration refund request not found")
	ErrDeregistrationRefundRejected    = domain.NewConflict(domain.ReasonDeregistrationRefundRejected, "/refund", "deregistration refund request was rejected")
)

// DeregistrationGate is one independently evaluated clearance gate outcome.
// Its kind reuses the suspension check kinds so the two paths share gate
// semantics.
type DeregistrationGate struct {
	Kind        string         `json:"kind"`
	Outcome     string         `json:"outcome"`
	Reason      string         `json:"reason,omitempty"`
	Detail      map[string]any `json:"detail,omitempty"`
	EvaluatedAt *time.Time     `json:"evaluated_at,omitempty"`
}

// DeregistrationClearance is the persisted daily recheck state of one
// deregistration case together with its three gate results.
type DeregistrationClearance struct {
	CaseReference   string               `json:"case_reference"`
	Taxpayer        string               `json:"taxpayer"`
	State           string               `json:"state"`
	ClosureBlocked  bool                 `json:"closure_blocked"`
	BlockingReasons []string             `json:"blocking_reasons,omitempty"`
	Gates           []DeregistrationGate `json:"gates,omitempty"`
	Revision        int                  `json:"revision"`
	LastEvaluatedAt time.Time            `json:"last_evaluated_at"`
	ClearedAt       *time.Time           `json:"cleared_at,omitempty"`
	CreatedAt       time.Time            `json:"created_at"`
	UpdatedAt       time.Time            `json:"updated_at"`
}

// RefundSettlement is the subject confirmed by simulated Accounting.
// Delivery status is deliberately absent.
type RefundSettlement struct {
	CaseReference   string
	Registration    string
	RefundReference string
}

// DeregistrationRefundRequest is one Accounting refund request created for a
// credit balance that blocks deregistration clearance.
type DeregistrationRefundRequest struct {
	domain.PayloadSchema
	Registration  string     `json:"registration_reference"`
	Reference     string     `json:"reference"`
	CaseReference string     `json:"case_reference"`
	Taxpayer      string     `json:"taxpayer"`
	TaxType       string     `json:"tax_type"`
	Amount        string     `json:"amount"`
	Currency      string     `json:"currency"`
	State         string     `json:"state"`
	ConfirmedAt   *time.Time `json:"confirmed_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

func (r DeregistrationRefundRequest) settledFor(registration string) bool {
	return registration != "" && r.Registration == registration && r.State == DeregistrationRefundStateConfirmed
}

// DeregistrationClearanceBlockedError reports that one or more gates still
// fail, so deregistration closure cannot proceed. It unwraps to a conflict.
type DeregistrationClearanceBlockedError struct {
	CaseReference string
	Blocking      []string
}

// Error implements the error interface.
func (e *DeregistrationClearanceBlockedError) Error() string {
	blocking := append([]string(nil), e.Blocking...)
	sort.Strings(blocking)
	if len(blocking) == 0 {
		return "deregistration clearance gates are not clear"
	}
	return "deregistration clearance blocked by gates: " + strings.Join(blocking, ", ")
}

// Unwrap exposes domain.ErrConflict.
func (e *DeregistrationClearanceBlockedError) Unwrap() error { return domain.ErrConflict }

// Conflict names the blocked deregistration clearance rule.
func (e *DeregistrationClearanceBlockedError) Conflict() domain.ConflictInfo {
	return domain.ConflictInfo{Pointer: pointerClearance, Reason: domain.ReasonClearanceBlocked, Detail: "deregistration clearance gates are not clear"}
}

// Is matches another DeregistrationClearanceBlockedError.
func (e *DeregistrationClearanceBlockedError) Is(target error) bool {
	_, ok := target.(*DeregistrationClearanceBlockedError)
	return ok
}

// ErrDeregistrationClearanceBlocked is the sentinel form of
// DeregistrationClearanceBlockedError.
var ErrDeregistrationClearanceBlocked = &DeregistrationClearanceBlockedError{}

func deregistrationBlockingReasons(gates []DeregistrationGate) []string {
	blocking := make([]string, 0, len(gates))
	for _, gate := range gates {
		if gate.Outcome == SuspensionCheckPassed {
			continue
		}
		reason := strings.TrimSpace(gate.Reason)
		if reason == "" {
			reason = gate.Outcome
			if reason == "" {
				reason = deregistrationReasonDefault
			}
		}
		blocking = append(blocking, gate.Kind+":"+reason)
	}
	return blocking
}

func deregistrationRefundReference(caseReference, taxType string) string {
	return caseReference + "-refund-" + taxType
}

// RefundClearanceRetryKey returns the retry-key component of one refund
// clearance subject (the tax type inside the clearance case).
func RefundClearanceRetryKey(taxType string) string {
	return "deregistration_refund:" + taxType
}

// RefundClearanceIdempotencyKey derives the stable idempotency key for the
// registry.tpn.refund_clearance task of one clearance subject identified by its
// case reference and tax type. Re-runs and retries reuse this exact key.
func RefundClearanceIdempotencyKey(caseReference, taxType string) string {
	return SuspensionTaskIdempotencyKey(caseReference, RefundClearanceRetryKey(taxType),
		DeregistrationTaskDestinationAccounting, DeregistrationTaskActionRefund)
}

// DeregistrationReturnOwnerNoticeEventID derives the stable event id for the
// owner notice of one outstanding return obligation on a clearance case.
func DeregistrationReturnOwnerNoticeEventID(caseReference, obligation string) string {
	return outbox.OwnerNoticeEventIDFor(caseReference,
		outbox.ActionDeregistrationReturnNotice, obligation)
}

func normalizeDeregistrationOpenCaseKind(raw, reference string) string {
	kind := strings.ToLower(strings.TrimSpace(raw))
	switch kind {
	case DeregistrationTaskDestinationAudit, DeregistrationTaskDestinationObjection,
		DeregistrationTaskDestinationEnforcement:
		return kind
	case "objections":
		return DeregistrationTaskDestinationObjection
	}
	lowerReference := strings.ToLower(strings.TrimSpace(reference))
	for _, candidate := range []string{
		DeregistrationTaskDestinationAudit,
		DeregistrationTaskDestinationObjection,
		DeregistrationTaskDestinationEnforcement,
	} {
		if strings.HasPrefix(lowerReference, candidate) {
			return candidate
		}
	}
	if kind != "" {
		return kind
	}
	return DeregistrationTaskDestinationCaseOwner
}

func deregistrationOpenCaseDestination(kind string) string {
	switch kind {
	case DeregistrationTaskDestinationAudit:
		return DeregistrationTaskDestinationAudit
	case DeregistrationTaskDestinationObjection:
		return DeregistrationTaskDestinationObjection
	case DeregistrationTaskDestinationEnforcement:
		return DeregistrationTaskDestinationEnforcement
	default:
		return DeregistrationTaskDestinationCaseOwner
	}
}
