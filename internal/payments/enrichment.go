package payments

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
)

// EnrichmentAnswersPath receives an outside provider's answer to one request.
const EnrichmentAnswersPath = "/api/v1/enrichment-answers/{request}"

// Enrichment request states, answers and timeout actions.
const (
	EnrichmentStateSent     = "sent"
	EnrichmentStateAnswered = "answered"
	EnrichmentStateExpired  = "expired"

	EnrichmentAnswerMatch    = "match"
	EnrichmentAnswerMismatch = "mismatch"

	EnrichmentTimeoutRelease = "release"
	EnrichmentTimeoutHold    = "hold"
)

// Enrichment request history identifiers and field names.
const (
	enrichmentRequestKind          = "enrichment_request"
	enrichmentRequestSentAction    = "enrichment_request_sent"
	enrichmentRequestAnsweredAct   = "enrichment_request_answered"
	enrichmentRequestExpiredAction = "enrichment_request_expired"
	refundEnrichmentRequestedAct   = "refund_claim_enrichment_requested"

	enrichmentReferenceField  = "enrichment_reference"
	enrichmentAnswerField     = "enrichment_answer"
	enrichmentDeadlineField   = "enrichment_deadline"
	enrichmentTimeoutField    = "timeout_action"
	enrichmentResolvedAtField = "resolved_at"
	enrichmentDeadlineFormat  = time.RFC3339

	enrichmentAnswerPointer = "/answer"
	enrichmentStatePointer  = "/state"
	enrichmentReasonUnknown = "answer_invalid"
	enrichmentAnswerDetail  = "Choose match or mismatch."
	enrichmentConflictState = "The enrichment request is already resolved."
	enrichmentExpiredDetail = "The enrichment request has expired."
	enrichmentWindowEnded   = "The enrichment window has ended."
)

// EnrichmentCheck is the request a provider needs to answer one enrichment check.
type EnrichmentCheck struct {
	Reference      string
	ClaimReference string
	TaxType        string
	Amount         string
	RequestedAt    time.Time
}

// Enrichment is the Payments port for sending a check to an outside provider.
// The provider answers later through EnrichmentAnswersPath.
type Enrichment interface {
	Send(ctx context.Context, check EnrichmentCheck) error
}

// ErrEnrichmentUnavailable reports that no provider port is wired.
var ErrEnrichmentUnavailable = errors.New("enrichment provider unavailable")

// LocalEnrichment is the in-process deterministic test double for the
// Enrichment port. It records every check it receives.
type LocalEnrichment struct {
	mu      sync.RWMutex
	checks  []EnrichmentCheck
	failure error
}

// NewLocalEnrichment constructs an empty local enrichment provider.
func NewLocalEnrichment() *LocalEnrichment {
	return &LocalEnrichment{}
}

// SetFailure makes every later Send fail with err. A nil err clears it.
func (e *LocalEnrichment) SetFailure(err error) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failure = err
}

// Send records one check and answers with the configured failure.
func (e *LocalEnrichment) Send(ctx context.Context, check EnrichmentCheck) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e == nil {
		return ErrEnrichmentUnavailable
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.checks = append(e.checks, check)
	if e.failure != nil {
		return e.failure
	}
	return nil
}

// Sent returns a copy of the checks the double received.
func (e *LocalEnrichment) Sent() []EnrichmentCheck {
	if e == nil {
		return nil
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return append([]EnrichmentCheck(nil), e.checks...)
}

// EnrichmentAnswerRequest carries the provider's answer for one request.
type EnrichmentAnswerRequest struct {
	Answer string `json:"answer"`
}

// EnrichmentRequest is the recorded enrichment check and its answer.
type EnrichmentRequest struct {
	Reference      string     `json:"reference"`
	ClaimReference string     `json:"claim_reference"`
	TaxType        string     `json:"tax_type"`
	State          string     `json:"state"`
	Answer         string     `json:"answer,omitempty"`
	TimeoutAction  string     `json:"timeout_action"`
	RequestedAt    time.Time  `json:"requested_at"`
	DeadlineAt     time.Time  `json:"deadline_at"`
	ResolvedAt     *time.Time `json:"resolved_at,omitempty"`
	Revision       int        `json:"revision"`
}

type storedEnrichmentRequest struct {
	ID             int64
	Reference      string
	ClaimReference string
	TaxType        string
	State          string
	Answer         string
	TimeoutAction  string
	RequestedAt    time.Time
	DeadlineAt     time.Time
	ResolvedAt     *time.Time
	PackVersion    string
	Revision       int
}

func (r storedEnrichmentRequest) view() EnrichmentRequest {
	var resolvedAt *time.Time
	if r.ResolvedAt != nil {
		at := r.ResolvedAt.UTC()
		resolvedAt = &at
	}
	return EnrichmentRequest{
		Reference: r.Reference, ClaimReference: r.ClaimReference, TaxType: r.TaxType,
		State: r.State, Answer: r.Answer, TimeoutAction: r.TimeoutAction,
		RequestedAt: r.RequestedAt.UTC(), DeadlineAt: r.DeadlineAt.UTC(),
		ResolvedAt: resolvedAt, Revision: r.Revision,
	}
}

type enrichmentOutcome struct {
	reference     string
	answer        string
	timeoutAction string
}

func normalizeEnrichmentAnswer(raw string) (string, error) {
	answer := strings.ToLower(strings.TrimSpace(raw))
	if answer != EnrichmentAnswerMatch && answer != EnrichmentAnswerMismatch {
		return "", newPayoutValidationError(api.FieldError{
			Pointer: enrichmentAnswerPointer, Reason: enrichmentReasonUnknown,
			Detail: enrichmentAnswerDetail,
		})
	}
	return answer, nil
}

// enrichmentAnswerResult reports whether an answer applies or is a repeat.
func enrichmentAnswerResult(before storedEnrichmentRequest, answer string,
	now time.Time,
) (bool, error) {
	switch {
	case before.State == EnrichmentStateAnswered && before.Answer == answer:
		return false, nil
	case before.State == EnrichmentStateAnswered:
		return false, domain.NewConflict(domain.ReasonInvalidState, enrichmentStatePointer, enrichmentConflictState)
	case before.State == EnrichmentStateExpired:
		return false, domain.NewConflict(domain.ReasonInvalidState, enrichmentStatePointer, enrichmentExpiredDetail)
	case before.State != EnrichmentStateSent:
		return false, domain.NewConflict(domain.ReasonInvalidState, enrichmentStatePointer, enrichmentConflictState)
	case !now.Before(before.DeadlineAt):
		return false, domain.NewConflict(domain.ReasonInvalidState, enrichmentStatePointer, enrichmentWindowEnded)
	default:
		return true, nil
	}
}

func enrichmentLane(answer, timeoutAction string) string {
	if answer == EnrichmentAnswerMatch || timeoutAction == EnrichmentTimeoutRelease {
		return risk.LaneGreen
	}
	return risk.LaneAmber
}
