package registration

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Suspension case lifecycle states. A case is pending while it is opened,
// has recorded checks, is blocked by a failing/escalated check, or is cleared
// awaiting independent final approval or its approved start date.
const (
	SuspensionCaseStateOpened         = "opened"
	SuspensionCaseStateChecksRecorded = "checks_recorded"
	SuspensionCaseStateBlocked        = "blocked"
	SuspensionCaseStateCleared        = "cleared"
	SuspensionCaseStateExecuted       = "executed"
	SuspensionCaseStateRejected       = "rejected"
	SuspensionCaseStateWithdrawn      = "withdrawn"
)

// The three clearance checks evaluated for every suspension case.
const (
	SuspensionCheckOpenCases       = "open_cases"
	SuspensionCheckUnpostedReturns = "unposted_returns"
	SuspensionCheckBalances        = "balances"
)

// Recorded check outcomes.
const (
	SuspensionCheckPending   = "pending"
	SuspensionCheckPassed    = "passed"
	SuspensionCheckFailed    = "failed"
	SuspensionCheckEscalated = "escalated"
)

// Balance directions reported by the account balance adapter.
const (
	BalanceKindNone   = "none"
	BalanceKindCredit = "credit"
	BalanceKindDebit  = "debit"
)

// Balance routing targets. Routing records an instruction only; it never moves
// money or writes a ledger entry.
const (
	SuspensionRouteRefund      = "refund"
	SuspensionRouteCollection  = "collection"
	SuspensionRouteEnforcement = "enforcement"
)

// Destinations and actions recorded on routed task notices.
const (
	SuspensionTaskDestinationAccounting  = "accounting"
	SuspensionTaskActionRefund           = "refund"
	SuspensionTaskDestinationCollection  = "collection"
	SuspensionTaskActionCollection       = "collection"
	SuspensionTaskDestinationEnforcement = "enforcement"
	SuspensionTaskActionEnforcement      = "enforcement"

	SuspensionTaskDestinationReturnOfficer = DeregistrationTaskDestinationReturnOfficer
	SuspensionTaskActionPostReturn         = DeregistrationTaskActionPostReturn
	SuspensionTaskDestinationManager       = "processing_manager"
	SuspensionTaskActionReturnEscalation   = "return_escalation"

	SuspensionRecipientReturnOfficer = "return_officer"

	// Officer referral outcomes offered from the expiry review queue.
	SuspensionReferralReactivation = "reactivation"
	SuspensionReferralClosure      = "closure"
)

// SuspensionRecipientProcessingManager identifies the escalation recipient for
// an unposted return that exceeded the business-day window.
const SuspensionRecipientProcessingManager = "processing_manager"

// History actions recorded by the suspension case lifecycle.
const (
	ActionSuspensionScheduled     = "type_suspension_scheduled"
	ActionSuspensionCaseOpened    = "type_suspension_case_opened"
	ActionSuspensionCaseRejected  = "type_suspension_case_rejected"
	ActionSuspensionCaseWithdrawn = "type_suspension_case_withdrawn"
)

// Suspension case business rules.
const (
	defaultSuspensionCheckMaxAge = 24 * time.Hour
)

// SuspensionBlockingStates are the states in which a case still locks its
// target tax type against conflicting maintenance and transfers.
var SuspensionBlockingStates = []string{
	SuspensionCaseStateOpened,
	SuspensionCaseStateChecksRecorded,
	SuspensionCaseStateBlocked,
	SuspensionCaseStateCleared,
}

// SuspensionCase is one governed clearance case bound to exactly one tax type.
type SuspensionCase struct {
	Reference          string                `json:"reference"`
	Registration       string                `json:"registration"`
	Taxpayer           string                `json:"taxpayer,omitempty"`
	TaxType            string                `json:"tax_type"`
	State              string                `json:"state"`
	Revision           int                   `json:"revision"`
	Supervisor         string                `json:"supervisor"`
	Reason             string                `json:"reason"`
	ReasonCode         string                `json:"reason_code,omitempty"`
	StartDate          string                `json:"start_date,omitempty"`
	EndDate            string                `json:"end_date,omitempty"`
	EvidenceReferences []string              `json:"evidence_references,omitempty"`
	ReviewFlagged      bool                  `json:"review_flagged"`
	ReviewFlaggedAt    *time.Time            `json:"review_flagged_at,omitempty"`
	FinalChecker       string                `json:"final_checker,omitempty"`
	ExecutedAt         *time.Time            `json:"executed_at,omitempty"`
	ClosedAt           *time.Time            `json:"closed_at,omitempty"`
	CreatedAt          time.Time             `json:"created_at"`
	UpdatedAt          time.Time             `json:"updated_at"`
	Checks             []SuspensionCheck     `json:"checks,omitempty"`
	Extensions         []SuspensionExtension `json:"extensions,omitempty"`
	LatestExtension    *SuspensionExtension  `json:"latest_extension,omitempty"`
	ExtensionReason    string                `json:"extension_reason,omitempty"`
	ExtensionEndDate   string                `json:"extension_end_date,omitempty"`
	Referral           string                `json:"referral,omitempty"`
	ReferralReason     string                `json:"referral_reason,omitempty"`
	ReferralRecordedBy string                `json:"referral_recorded_by,omitempty"`
	ReferralRecordedAt *time.Time            `json:"referral_recorded_at,omitempty"`
	Referrals          []SuspensionReferral  `json:"referrals,omitempty"`
	ReferralOptions    []string              `json:"referral_options,omitempty"`
}

// SuspensionExtension is one persisted evidenced extension request on an
// approved suspension case. Reason and EndDate carry the officer request.
type SuspensionExtension struct {
	Reference          string    `json:"reference"`
	CaseReference      string    `json:"case_reference"`
	PreviousEndDate    string    `json:"previous_end_date,omitempty"`
	EndDate            string    `json:"end_date"`
	Reason             string    `json:"reason"`
	EvidenceReferences []string  `json:"evidence_references"`
	RecordedBy         string    `json:"recorded_by"`
	RecordedAt         time.Time `json:"recorded_at"`
}

// SuspensionReferral is one recorded officer referral from the expiry review
// queue for either reactivation or closure.
type SuspensionReferral struct {
	Reference     string    `json:"reference"`
	CaseReference string    `json:"case_reference"`
	Target        string    `json:"target"`
	Reason        string    `json:"reason,omitempty"`
	RecordedBy    string    `json:"recorded_by"`
	RecordedAt    time.Time `json:"recorded_at"`
}

// SuspensionCheck is one recorded clearance check outcome.
type SuspensionCheck struct {
	Kind        string         `json:"kind"`
	Outcome     string         `json:"outcome"`
	Detail      map[string]any `json:"detail,omitempty"`
	EvaluatedAt *time.Time     `json:"evaluated_at,omitempty"`
}

// SuspensionExtensionRequest asks to extend one reason-coded suspension with
// fresh evidence before or at its current end date.
type SuspensionExtensionRequest struct {
	Revision           *int     `json:"revision,omitempty"`
	EndDate            *string  `json:"end_date"`
	EvidenceReferences []string `json:"evidence_references,omitempty"`
	Reason             *string  `json:"reason,omitempty"`
}

// SuspensionCaseDecisionRequest carries a final checker decision on a case.
type SuspensionCaseDecisionRequest struct {
	Revision *int    `json:"revision,omitempty"`
	Reason   *string `json:"reason,omitempty"`
}

// SuspensionReferralRequest asks an officer to refer a case in the expiry
// review queue for reactivation or closure. Referral and Target are accepted
// aliases for the referral outcome so existing client vocabulary maps cleanly.
type SuspensionReferralRequest struct {
	Revision *int    `json:"revision,omitempty"`
	Referral *string `json:"referral,omitempty"`
	Target   *string `json:"target,omitempty"`
	Outcome  *string `json:"outcome,omitempty"`
	Reason   *string `json:"reason,omitempty"`
}

// TaxTypeOperation classifies an operation against a tax type for the pending
// suspension lock. Maintenance and transfer conflict with a pending case;
// corrections and payments proceed unchanged.
type TaxTypeOperation string

// Tax type operation classes.
const (
	TaxTypeOperationMaintenance TaxTypeOperation = "maintenance"
	TaxTypeOperationTransfer    TaxTypeOperation = "transfer"
	TaxTypeOperationCorrection  TaxTypeOperation = "correction"
	TaxTypeOperationPayment     TaxTypeOperation = "payment"
)

// ConflictsWithSuspension reports whether the operation is blocked while a
// suspension case is pending on the tax type.
func (op TaxTypeOperation) ConflictsWithSuspension() bool {
	return op == TaxTypeOperationMaintenance || op == TaxTypeOperationTransfer
}

// Valid reports whether op is a recognized operation class.
func (op TaxTypeOperation) Valid() bool {
	switch op {
	case TaxTypeOperationMaintenance, TaxTypeOperationTransfer,
		TaxTypeOperationCorrection, TaxTypeOperationPayment:
		return true
	default:
		return false
	}
}

// SuspensionLockedError reports a conflicting maintenance or transfer on a
// tax type with a pending suspension case. It unwraps to domain.ErrConflict.
type SuspensionLockedError struct {
	TaxType       string
	CaseReference string
	Operation     TaxTypeOperation
}

func (e *SuspensionLockedError) Error() string {
	if e.CaseReference == "" {
		return "tax type " + e.TaxType + " is locked by a pending suspension case"
	}
	return fmt.Sprintf("tax type %s is locked by suspension case %s", e.TaxType, e.CaseReference)
}

func (e *SuspensionLockedError) Unwrap() error { return domain.ErrConflict }

// Conflict names the pending suspension lock rule.
func (e *SuspensionLockedError) Conflict() domain.ConflictInfo {
	return domain.ConflictInfo{Pointer: "/suspension_case", Reason: domain.ReasonSuspensionLocked, Detail: "tax type is locked by a pending suspension case"}
}

// Is reports whether target is another SuspensionLockedError.
func (e *SuspensionLockedError) Is(target error) bool {
	_, ok := target.(*SuspensionLockedError)
	return ok
}

// ErrSuspensionLocked is the sentinel form of SuspensionLockedError.
var ErrSuspensionLocked = &SuspensionLockedError{}

// SuspensionBlockedError reports that one or more clearance checks are failing
// or escalated, so final approval cannot execute.
type SuspensionBlockedError struct {
	Blocking []string
}

func (e *SuspensionBlockedError) Error() string {
	list := append([]string(nil), e.Blocking...)
	sort.Strings(list)
	if len(list) == 0 {
		return "suspension case clearance checks are not clear"
	}
	return "suspension case blocked by checks: " + strings.Join(list, ", ")
}

func (e *SuspensionBlockedError) Unwrap() error { return domain.ErrConflict }

// Conflict names the blocked suspension clearance rule.
func (e *SuspensionBlockedError) Conflict() domain.ConflictInfo {
	return domain.ConflictInfo{Pointer: pointerClearance, Reason: domain.ReasonClearanceBlocked, Detail: "suspension case clearance checks are not clear"}
}

// Is reports whether target is another SuspensionBlockedError.
func (e *SuspensionBlockedError) Is(target error) bool {
	_, ok := target.(*SuspensionBlockedError)
	return ok
}

// ErrSuspensionBlocked is the sentinel form of SuspensionBlockedError.
var ErrSuspensionBlocked = &SuspensionBlockedError{}

// SuspensionCheckStaleError reports recorded checks older than the case's
// freshness window or missing required check records.
type SuspensionCheckStaleError struct {
	Reason string
}

func (e *SuspensionCheckStaleError) Error() string {
	if e.Reason == "" {
		return "suspension case clearance checks are stale"
	}
	return "suspension case clearance checks are stale: " + e.Reason
}

func (e *SuspensionCheckStaleError) Unwrap() error { return domain.ErrConflict }

// Conflict names the stale suspension checks rule.
func (e *SuspensionCheckStaleError) Conflict() domain.ConflictInfo {
	return domain.ConflictInfo{Pointer: pointerClearance, Reason: domain.ReasonSuspensionChecksStale, Detail: "suspension case clearance checks are stale"}
}

// Is reports whether target is another SuspensionCheckStaleError.
func (e *SuspensionCheckStaleError) Is(target error) bool {
	_, ok := target.(*SuspensionCheckStaleError)
	return ok
}

// ErrSuspensionCheckStale is the sentinel form of SuspensionCheckStaleError.
var ErrSuspensionCheckStale = &SuspensionCheckStaleError{}

// SuspensionSameActorError reports an approval, extension or referral attempted by the supervisor
// who opened the case.
type SuspensionSameActorError struct {
	Actor string
}

func (e *SuspensionSameActorError) Error() string {
	return "suspension review requires a different actor than the supervisor"
}

func (e *SuspensionSameActorError) Unwrap() error { return domain.ErrForbidden }

// Is reports whether target is another SuspensionSameActorError.
func (e *SuspensionSameActorError) Is(target error) bool {
	_, ok := target.(*SuspensionSameActorError)
	return ok
}

// ErrSuspensionSameActor is the sentinel form of SuspensionSameActorError.
var ErrSuspensionSameActor = &SuspensionSameActorError{}

// SuspensionCaseClosedError reports an operation on a terminal case.
type SuspensionCaseClosedError struct {
	Reference string
	State     string
}

func (e *SuspensionCaseClosedError) Error() string {
	return fmt.Sprintf("suspension case %s is already %s", e.Reference, e.State)
}

func (e *SuspensionCaseClosedError) Unwrap() error { return domain.ErrConflict }

// Conflict names the closed suspension case rule.
func (e *SuspensionCaseClosedError) Conflict() domain.ConflictInfo {
	return domain.ConflictInfo{Pointer: "/suspension_case", Reason: domain.ReasonSuspensionCaseClosed, Detail: "suspension case is already closed"}
}

// Is reports whether target is another SuspensionCaseClosedError.
func (e *SuspensionCaseClosedError) Is(target error) bool {
	_, ok := target.(*SuspensionCaseClosedError)
	return ok
}

// ErrSuspensionCaseClosed is the sentinel form of SuspensionCaseClosedError.
var ErrSuspensionCaseClosed = &SuspensionCaseClosedError{}

// SuspensionCaseNotFoundError reports a missing suspension case.
type SuspensionCaseNotFoundError struct {
	Reference string
}

func (e *SuspensionCaseNotFoundError) Error() string {
	return "suspension case " + e.Reference + " not found"
}

func (e *SuspensionCaseNotFoundError) Unwrap() error { return domain.ErrNotFound }

// Is reports whether target is another SuspensionCaseNotFoundError.
func (e *SuspensionCaseNotFoundError) Is(target error) bool {
	_, ok := target.(*SuspensionCaseNotFoundError)
	return ok
}

// ErrSuspensionCaseNotFound is the sentinel form of SuspensionCaseNotFoundError.
var ErrSuspensionCaseNotFound = &SuspensionCaseNotFoundError{}

// ErrSuspensionClearanceRequired reports an attempt to suspend a tax type
// without a completed clearance case.
var ErrSuspensionClearanceRequired = domain.NewConflict(domain.ReasonSuspensionClearanceRequired, pointerClearance, "suspension requires a completed clearance case")

// Suspension clearance view states exposed on a status approval response.
const (
	SuspensionClearanceStatusWaiting     = "waiting"
	SuspensionClearanceStatusPendingCase = "pending_case"
	SuspensionClearanceStatusSuspended   = "suspended"
)

// SuspensionClearanceView is the waiting or pending-clearance summary attached
// to a type registration after a suspension approval or retry.
type SuspensionClearanceView struct {
	Status                   string              `json:"status"`
	CaseReference            string              `json:"case_reference,omitempty"`
	CaseState                string              `json:"case_state,omitempty"`
	GatesPassed              []string            `json:"gates_passed,omitempty"`
	GatesOutstanding         []string            `json:"gates_outstanding,omitempty"`
	OutstandingPrerequisites []OutstandingReturn `json:"outstanding_prerequisites,omitempty"`
	SuspensionPermitted      bool                `json:"suspension_permitted"`
}

// SuspensionGateDecisionRequest records one clearance gate outcome.
type SuspensionGateDecisionRequest struct {
	Revision *int           `json:"revision,omitempty"`
	Outcome  *string        `json:"outcome"`
	Detail   map[string]any `json:"detail,omitempty"`
}

// SuspensionGateView renders one of the three clearance gates for a scoped
// case check.
type SuspensionGateView struct {
	Kind        string         `json:"kind"`
	Outcome     string         `json:"outcome"`
	EvaluatedAt *time.Time     `json:"evaluated_at,omitempty"`
	Detail      map[string]any `json:"detail,omitempty"`
}

// SuspensionCaseCheck is the scoped view of a clearance case, its gates and
// whether the caller may perform the final suspension decision.
type SuspensionCaseCheck struct {
	Reference           string               `json:"reference"`
	Registration        string               `json:"registration"`
	TaxType             string               `json:"tax_type"`
	State               string               `json:"state"`
	Revision            int                  `json:"revision"`
	StartDate           string               `json:"start_date,omitempty"`
	Gates               []SuspensionGateView `json:"gates"`
	GatesPassed         []string             `json:"gates_passed"`
	GatesOutstanding    []string             `json:"gates_outstanding"`
	SuspensionPermitted bool                 `json:"suspension_permitted"`
}

// IsTerminalSuspensionCaseState reports whether state closes the case.
func IsTerminalSuspensionCaseState(state string) bool {
	return state == SuspensionCaseStateExecuted ||
		state == SuspensionCaseStateRejected ||
		state == SuspensionCaseStateWithdrawn
}

// IsPendingSuspensionCaseState reports whether state keeps the tax type locked.
func IsPendingSuspensionCaseState(state string) bool {
	for _, candidate := range SuspensionBlockingStates {
		if state == candidate {
			return true
		}
	}
	return false
}

// IsBusinessDay reports whether day is a Monday-Friday day that is not in the
// supplied holiday set (dates keyed as YYYY-MM-DD).
func IsBusinessDay(day time.Time, holidays map[string]bool) bool {
	weekday := day.Weekday()
	if weekday == time.Saturday || weekday == time.Sunday {
		return false
	}
	if holidays != nil && holidays[day.Format("2006-01-02")] {
		return false
	}
	return true
}

// AddBusinessDays returns start advanced by count business days, preserving
// the time of day and skipping weekends and holiday dates. The function is
// pure: callers inject both start and the holiday calendar.
func AddBusinessDays(start time.Time, count int, holidays map[string]bool) time.Time {
	if count <= 0 {
		return start
	}
	day := start
	for added := 0; added < count; {
		day = day.AddDate(0, 0, 1)
		if IsBusinessDay(day, holidays) {
			added++
		}
	}
	return day
}

// ExceedsBusinessDays reports whether at is strictly later than from advanced
// by count business days.
func ExceedsBusinessDays(from, at time.Time, count int, holidays map[string]bool) bool {
	return at.After(AddBusinessDays(from, count, holidays))
}

// BalanceRouteDecision is the instruction target selected for a balance.
type BalanceRouteDecision struct {
	Route       string
	Destination string
	Action      string
	Escalated   bool
}

// DecideBalanceRoute classifies a balance and selects its routing target.
// Credit balances route to a refund instruction and debit balances route to a
// collection instruction. Escalated is set for an unpaid debit whose payment
// notice is at least enforcementDays calendar days old, which also requires
// enforcement. The threshold comes from the country pack.
func DecideBalanceRoute(balance TaxTypeBalance, today string, enforcementDays int) (BalanceRouteDecision, error) {
	switch balance.Kind {
	case BalanceKindNone, "":
		if balance.Amount != "" && !isZeroDecimalText(balance.Amount) {
			return BalanceRouteDecision{}, fmt.Errorf("balance kind is required for amount %q", balance.Amount)
		}
		return BalanceRouteDecision{Route: ""}, nil
	case BalanceKindCredit:
		return BalanceRouteDecision{
			Route:       SuspensionRouteRefund,
			Destination: SuspensionTaskDestinationAccounting,
			Action:      SuspensionTaskActionRefund,
		}, nil
	case BalanceKindDebit:
		escalate, err := SuspensionDebitEscalated(balance, today, enforcementDays)
		if err != nil {
			return BalanceRouteDecision{}, err
		}
		return BalanceRouteDecision{
			Route:       SuspensionRouteCollection,
			Destination: SuspensionTaskDestinationCollection,
			Action:      SuspensionTaskActionCollection,
			Escalated:   escalate,
		}, nil
	default:
		return BalanceRouteDecision{}, fmt.Errorf("unknown balance kind %q", balance.Kind)
	}
}

// SuspensionDebitEscalated reports whether debt is unpaid and at least
// enforcementDays calendar days have elapsed since its payment notice date,
// inclusive.
func SuspensionDebitEscalated(balance TaxTypeBalance, today string, enforcementDays int) (bool, error) {
	if balance.Kind != BalanceKindDebit || !balance.Unpaid || balance.PaymentNoticeDate == "" {
		return false, nil
	}
	due, err := addCalendarDays(balance.PaymentNoticeDate, enforcementDays)
	if err != nil {
		return false, fmt.Errorf("invalid payment notice date %q: %w", balance.PaymentNoticeDate, err)
	}
	if !validDay(today) {
		return false, fmt.Errorf("invalid evaluation day %q", today)
	}
	return today >= due, nil
}

func isZeroDecimalText(value string) bool {
	for _, c := range value {
		if c == '.' {
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
		if c >= '1' && c <= '9' {
			return false
		}
	}
	return value != ""
}

// ValidateSuspensionChecks verifies that all three checks are present, passed,
// and recorded within maxAge of now. Missing or non-passing checks return a
// SuspensionBlockedError; stale or future timestamps return a
// SuspensionCheckStaleError.
func ValidateSuspensionChecks(checks []SuspensionCheck, now time.Time, maxAge time.Duration) error {
	if maxAge <= 0 {
		maxAge = defaultSuspensionCheckMaxAge
	}
	byKind := make(map[string]SuspensionCheck, len(checks))
	for _, check := range checks {
		byKind[check.Kind] = check
	}
	var blocking []string
	for _, kind := range []string{SuspensionCheckOpenCases, SuspensionCheckUnpostedReturns, SuspensionCheckBalances} {
		check, ok := byKind[kind]
		if !ok || check.Outcome == "" || check.Outcome == SuspensionCheckPending {
			blocking = append(blocking, kind+":"+stringOr(SuspensionCheckPending, check.Outcome))
			continue
		}
		if check.Outcome != SuspensionCheckPassed {
			blocking = append(blocking, kind+":"+check.Outcome)
		}
	}
	if len(blocking) > 0 {
		return &SuspensionBlockedError{Blocking: blocking}
	}
	for _, kind := range []string{SuspensionCheckOpenCases, SuspensionCheckUnpostedReturns, SuspensionCheckBalances} {
		check := byKind[kind]
		if check.EvaluatedAt == nil {
			return &SuspensionCheckStaleError{Reason: kind + " has no evaluation timestamp"}
		}
		switch checkFreshness(*check.EvaluatedAt, now, maxAge) {
		case freshnessMissingTimestamp:
			return &SuspensionCheckStaleError{Reason: kind + " has no evaluation timestamp"}
		case freshnessFuture:
			return &SuspensionCheckStaleError{Reason: kind + " is recorded in the future"}
		case freshnessStale:
			return &SuspensionCheckStaleError{Reason: kind + " exceeds freshness window"}
		}
	}
	return nil
}

func stringOr(fallback, value string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// BalanceSummary describes a balance for the recorded check detail.
func BalanceSummary(balance TaxTypeBalance) map[string]any {
	detail := balanceIdentity(balance.Registration, balance.TaxType, balance.Currency, balance.Cutoff)
	detail["source_revision"] = balance.SourceRevision
	detail["active_plan"] = balance.ActivePlan
	detail["debit"] = balance.Debit
	detail["credit"] = balance.Credit
	detail["reserved_credit"] = balance.ReservedCredit
	detail["available_credit"] = balance.AvailableCredit
	detail[fieldKind] = balance.Kind
	detail["amount"] = balance.Amount
	detail["not_yet_due"] = balance.NotYetDue
	detail["unpaid"] = balance.Unpaid
	detail["payment_notice_date"] = balance.PaymentNoticeDate
	return detail
}
