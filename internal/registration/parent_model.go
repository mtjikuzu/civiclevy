package registration

import (
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
)

// Taxpayer (parent) lifecycle states used by reasoned status requests.
const (
	TaxpayerStatusActive       = "active"
	TaxpayerStatusDormant      = "dormant"
	TaxpayerStatusSuspended    = "suspended"
	TaxpayerStatusDeregistered = "deregistered"
	TaxpayerStatusDeceased     = "deceased"
)

// Parent status history and decision actions.
const (
	ActionTaxpayerStatusProposed  = "taxpayer_status_proposed"
	ActionTaxpayerStatusRejected  = "taxpayer_status_rejected"
	ActionTaxpayerStatusWithdrawn = "taxpayer_status_withdrawn"
	ActionTaxpayerSuspended       = "taxpayer_suspended"
	ActionTaxpayerReactivated     = "taxpayer_reactivated"
	ActionTaxpayerDormant         = "taxpayer_dormant"
	ActionTaxpayerDeregistered    = "taxpayer_deregistered"
	ActionTaxpayerDeceased        = "taxpayer_deceased"
	ActionTaxpayerClosureBlocked  = "taxpayer_closure_blocked"
	ActionTypeStatusCancelled     = "type_status_cancelled"
)

// Effective-permission restriction reasons.
const (
	RestrictionParentSuspended = "parent_suspended"
	RestrictionParentDormant   = "parent_dormant"
	RestrictionParentInactive  = "parent_inactive"
	RestrictionTypeSuspended   = "type_suspended"
	RestrictionTypeClosed      = "type_closed"
	RestrictionTypeInactive    = "type_inactive"
	RestrictionIneligible      = "ineligible"
)

// TaxpayerStatusProposalRequest asks a maker to propose a parent status change.
// It carries no suspension reason code or end date: those bind a time-bound
// tax type suspension only.
type TaxpayerStatusProposalRequest struct {
	Revision            *int                               `json:"revision"`
	ProposedState       *string                            `json:"proposed_state"`
	Reason              *string                            `json:"reason"`
	SupportingReference *string                            `json:"supporting_reference"`
	EventDate           *string                            `json:"event_date"`
	Verification        *DeregistrationVerificationRequest `json:"verification,omitempty"`
}

// ParentStatusProposalRequest is an alias for TaxpayerStatusProposalRequest.
type ParentStatusProposalRequest = TaxpayerStatusProposalRequest

// TaxpayerStatusDecisionRequest carries an independent checker decision.
type TaxpayerStatusDecisionRequest = TypeStatusDecisionRequest

// ParentStatusDecisionRequest is an alias for TaxpayerStatusDecisionRequest.
type ParentStatusDecisionRequest = TypeStatusDecisionRequest

// TaxpayerStatusRequest is one reasoned proposal to change a taxpayer's
// (parent) lifecycle status, decided independently by a checker.
type TaxpayerStatusRequest struct {
	ClosureReview
	Channel             string     `json:"channel"`
	ConfirmingOfficers  []string   `json:"-"`
	Reference           string     `json:"reference"`
	Taxpayer            string     `json:"taxpayer"`
	TargetRevision      int        `json:"target_revision"`
	PreviousState       string     `json:"previous_state"`
	ProposedState       string     `json:"proposed_state"`
	Reason              string     `json:"reason"`
	SupportingReference string     `json:"supporting_reference,omitempty"`
	EventDate           string     `json:"event_date,omitempty"`
	Maker               string     `json:"maker"`
	DecisionState       string     `json:"decision_state"`
	DecidedBy           string     `json:"decided_by,omitempty"`
	DecidedAt           *time.Time `json:"decided_at,omitempty"`
	DecisionReason      string     `json:"decision_reason,omitempty"`
	EffectiveDate       string     `json:"effective_date,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	VerificationState   string     `json:"verification_state,omitempty"`
	MissingProofs       []string   `json:"missing_proofs,omitempty"`
	TerminalOutcome     string     `json:"terminal_outcome,omitempty"`
}

// TaxpayerStatusView exposes the current parent status, its reasoned status
// request history and the derived effective permissions for a day.
type TaxpayerStatusView struct {
	Taxpayer             string                  `json:"taxpayer"`
	TIN                  string                  `json:"tin"`
	Status               string                  `json:"status"`
	Revision             int                     `json:"revision"`
	Date                 string                  `json:"date,omitempty"`
	EffectiveDate        string                  `json:"effective_date,omitempty"`
	LastActivityDate     string                  `json:"last_activity_date,omitempty"`
	ActivityDate         string                  `json:"activity_date,omitempty"`
	InactiveDays         int                     `json:"inactive_days"`
	Request              *TaxpayerStatusRequest  `json:"request,omitempty"`
	StatusRequests       []TaxpayerStatusRequest `json:"status_requests,omitempty"`
	History              []audit.HistoryEntry    `json:"history,omitempty"`
	EffectivePermissions []EffectivePermission   `json:"effective_permissions,omitempty"`
	OutstandingRequests  []OutstandingRequest    `json:"outstanding_requests,omitempty"`
	Archived             bool                    `json:"archived,omitempty"`
	ArchivedAt           string                  `json:"archived_at,omitempty"`
	TerminalOutcome      string                  `json:"terminal_outcome,omitempty"`
	TerminalEventDate    string                  `json:"terminal_event_date,omitempty"`
	ClosureReason        string                  `json:"closure_reason,omitempty"`
	ClosureEvidence      string                  `json:"closure_evidence,omitempty"`
	ClosureRequest       string                  `json:"closure_request,omitempty"`
	RetentionYears       int                     `json:"retention_years,omitempty"`
	RetentionUntil       string                  `json:"retention_until,omitempty"`
	ReadOnly             bool                    `json:"read_only,omitempty"`
}

// ParentStateUnknown indicates that no parent transition was visible at
// the requested day and cutoff. It is never a writable taxpayer status.
const ParentStateUnknown = "unknown"

// EffectivePermissionsView is the dated permission derivation for a taxpayer.
// Each permission combines the parent status history, the type status history
// and current eligibility, so either history alone can never grant access.
type EffectivePermissionsView struct {
	Cutoff      time.Time             `json:"cutoff"`
	Taxpayer    string                `json:"taxpayer"`
	TIN         string                `json:"tin"`
	Date        string                `json:"date"`
	ParentState string                `json:"parent_state"`
	Permissions []EffectivePermission `json:"permissions"`

	ParentRestriction string `json:"parent_restriction,omitempty"`
}

// EffectivePermission is one type's effective permission on a date.
type EffectivePermission struct {
	Type               string   `json:"type"`
	Registration       string   `json:"registration"`
	Date               string   `json:"date"`
	ParentState        string   `json:"parent_state"`
	TypeState          string   `json:"type_state"`
	EffectiveState     string   `json:"effective_state"`
	Allowed            bool     `json:"allowed"`
	Reason             string   `json:"reason,omitempty"`
	EligibilityReasons []string `json:"eligibility_reasons,omitempty"`
	EffectiveStart     string   `json:"effective_start,omitempty"`
	EffectiveEnd       string   `json:"effective_end,omitempty"`
}

// taxpayerStatusTransitions is the allowed parent status state machine for
// reasoned changes in this slice. Terminal states are intentionally absent.
var taxpayerStatusTransitions = map[string]map[string]Event{
	TaxpayerStatusActive: {
		TaxpayerStatusMerged: {
			PreviousState: TaxpayerStatusActive, NextState: TaxpayerStatusMerged,
			Action: actionTakenOver, ChangedFields: []string{fieldStatus, "taken_over_by"},
		},
		TaxpayerStatusSuspended: {
			PreviousState: TaxpayerStatusActive, NextState: TaxpayerStatusSuspended,
			Action: ActionTaxpayerSuspended, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
		TaxpayerStatusDormant: {
			PreviousState: TaxpayerStatusActive, NextState: TaxpayerStatusDormant,
			Action: ActionTaxpayerDormant, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
		TaxpayerStatusDeregistered: {
			PreviousState: TaxpayerStatusActive, NextState: TaxpayerStatusDeregistered,
			Action: ActionTaxpayerDeregistered, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
		TaxpayerStatusDeceased: {
			PreviousState: TaxpayerStatusActive, NextState: TaxpayerStatusDeceased,
			Action: ActionTaxpayerDeceased, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
	},
	TaxpayerStatusDormant: {
		TaxpayerStatusSuspended: {
			PreviousState: TaxpayerStatusDormant, NextState: TaxpayerStatusSuspended,
			Action: ActionTaxpayerSuspended, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
		TaxpayerStatusActive: {
			PreviousState: TaxpayerStatusDormant, NextState: TaxpayerStatusActive,
			Action: ActionTaxpayerReactivated, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
		TaxpayerStatusDeregistered: {
			PreviousState: TaxpayerStatusDormant, NextState: TaxpayerStatusDeregistered,
			Action: ActionTaxpayerDeregistered, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
		TaxpayerStatusDeceased: {
			PreviousState: TaxpayerStatusDormant, NextState: TaxpayerStatusDeceased,
			Action: ActionTaxpayerDeceased, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
	},
	TaxpayerStatusSuspended: {
		TaxpayerStatusActive: {
			PreviousState: TaxpayerStatusSuspended, NextState: TaxpayerStatusActive,
			Action: ActionTaxpayerReactivated, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
		TaxpayerStatusDeregistered: {
			PreviousState: TaxpayerStatusSuspended, NextState: TaxpayerStatusDeregistered,
			Action: ActionTaxpayerDeregistered, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
		TaxpayerStatusDeceased: {
			PreviousState: TaxpayerStatusSuspended, NextState: TaxpayerStatusDeceased,
			Action: ActionTaxpayerDeceased, ChangedFields: []string{fieldStatus, fieldEffectiveDate},
		},
	},
}

// TaxpayerStatusTransition returns the event for a listed parent status change.
func TaxpayerStatusTransition(from, to string) (Event, bool) {
	byTarget, ok := taxpayerStatusTransitions[from]
	if !ok {
		return Event{}, false
	}
	event, ok := byTarget[to]
	return event, ok
}

var taxpayerStatusProposals = map[string]map[string]bool{
	TaxpayerStatusActive: {
		TaxpayerStatusSuspended: true, TaxpayerStatusDeregistered: true, TaxpayerStatusDeceased: true,
	},
	TaxpayerStatusDormant: {
		TaxpayerStatusSuspended: true, TaxpayerStatusActive: true,
		TaxpayerStatusDeregistered: true, TaxpayerStatusDeceased: true,
	},
	TaxpayerStatusSuspended: {
		TaxpayerStatusActive: true, TaxpayerStatusDeregistered: true, TaxpayerStatusDeceased: true,
	},
}

// parentStateAsOf derives the parent's status on day from its append-only
// history. When no history entry has taken effect by day, fallback is used.
func parentStateAsOf(entries []audit.HistoryEntry, day, fallback string) string {
	parent := parentTransitionAsOf(entries, day)
	if parent.NextState == "" {
		return fallback
	}
	return parent.NextState
}

func parentTransitionAsOf(entries []audit.HistoryEntry, day string) audit.HistoryEntry {
	var parent audit.HistoryEntry
	for _, entry := range entries {
		eventDay := entry.RecordedAt.UTC().Format(isoDateLayout)
		switch entry.Action {
		case ActionTaxpayerSuspended, ActionTaxpayerReactivated, ActionTaxpayerDormant,
			ActionTaxpayerDeregistered, ActionTaxpayerDeceased, actionTakenOver, "tin_assigned":
		default:
			continue
		}
		if eventDay > day {
			continue
		}
		if entry.NextState != "" {
			parent = entry
		}
	}
	return parent
}

// DeriveEffectivePermission combines the parent and type states. Only an
// active parent and an active type grant an effective permission; neither
// history can override the other.
func DeriveEffectivePermission(parentState, typeState string) (bool, string) {
	switch parentState {
	case TaxpayerStatusActive:
	case TaxpayerStatusSuspended:
		return false, RestrictionParentSuspended
	case TaxpayerStatusDormant:
		return false, RestrictionParentDormant
	case TaxpayerStatusDeregistered, TaxpayerStatusDeceased:
		return false, RestrictionParentInactive
	default:
		return false, RestrictionParentInactive
	}
	switch typeState {
	case TypeRegistrationStateActive:
		return true, ""
	case TypeRegistrationStateSuspended:
		return false, RestrictionTypeSuspended
	case TypeRegistrationStateClosed:
		return false, RestrictionTypeClosed
	default:
		return false, RestrictionTypeInactive
	}
}

func parseTaxpayerStatusProposedState(value *string, issues *issueList) string {
	if value == nil {
		issues.add(proposedStatePointer, reasonMissing, "proposed state is required")
		return ""
	}
	proposed := strings.TrimSpace(*value)
	switch proposed {
	case "":
		issues.add(proposedStatePointer, "blank", "proposed state must not be blank")
	case TaxpayerStatusSuspended, TaxpayerStatusActive,
		TaxpayerStatusDeregistered, TaxpayerStatusDeceased:
	default:
		issues.add(proposedStatePointer, "invalid", "proposed state is not recognized")
	}
	return proposed
}
