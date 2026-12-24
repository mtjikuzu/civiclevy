// Package registration drives the registration decision lifecycle: submit,
// hold, duplicate resolution, withdrawal, return, rejection, correction,
// approval and atomic full completion. It builds on the party completeness
// rules, duplicate prevention reservations and taxpayer allocator.
package registration

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// Application lifecycle states.
const (
	StateDraft     = "draft"
	StateSubmitted = "submitted"
	StateHeld      = "held"
	StateReturned  = "returned"
	StateRejected  = "rejected"
	StateApproved  = "approved"
	StateCompleted = "completed"
	StateCancelled = "cancelled"
)

// PurposeProfileAmendment is the application purpose for an approved profile
// change that keeps the same party, identity and taxpayer binding.
const PurposeProfileAmendment = party.PurposeProfileAmendment

// History actions written by this slice.
const (
	ActionSubmitted = "application_submitted"
	ActionHeld      = "application_held"
	ActionReturned  = "application_returned"
	ActionRejected  = "application_rejected"
	ActionApproved  = "application_approved"
	ActionCompleted = "registration_completed"
	ActionWithdrawn = "application_withdrawn"
	ActionRevised   = "draft_revised"
	ActionRevision  = "application_revision_started"

	ActionTypeRegistrationRequested         = "type_registration_requested"
	ActionTypeRegistrationApproved          = "type_registration_approved"
	ActionTypeRegistrationRejected          = "type_registration_rejected"
	ActionTypeRegistrationWithdrawn         = "type_registration_withdrawn"
	ActionTypeRegistrationActivated         = "type_registration_activated"
	ActionTypeRegistrationActivationBlocked = "type_registration_activation_blocked"
	ActionTypeRegistrationSuspended         = "type_registration_suspended"
	ActionTypeRegistrationReactivated       = "type_registration_reactivated"
	ActionTypeRegistrationClosed            = "type_registration_closed"
	ActionTypeStatusProposed                = "type_status_proposed"
	ActionTypeStatusRejected                = "type_status_rejected"
	ActionTypeStatusReminderSent            = "type_status_reminder_sent"

	ActionSegmentationRecorded = "segmentation_recorded"
	ActionRiskAssessed         = "risk_assessed"
)

// Type registration states persisted by this slice.
const (
	TypeRegistrationStatePending   = "pending"
	TypeRegistrationStateApproved  = "approved"
	TypeRegistrationStateRejected  = "rejected"
	TypeRegistrationStateActive    = "active"
	TypeRegistrationStateSuspended = "suspended"
	TypeRegistrationStateClosed    = "closed"
	TypeRegistrationStateCancelled = "cancelled"
	TypeStatusRequestPending       = "pending"
	TypeStatusRequestApproved      = "approved"
	TypeStatusRequestRejected      = "rejected"
	TypeStatusRequestCancelled     = "cancelled"
	TypeStatusProposalSuspended    = "suspended"
	TypeStatusProposalReactivate   = "active"
	TypeStatusProposalClose        = "closed"
	TypeStatusProposalCancel       = "cancelled"
)

// taxTypeRegistrationPurpose identifies history entries for requested types.
const taxTypeRegistrationPurpose = "tax_type_registration"

const (
	fieldState            = "state"
	fieldPackVersion      = "pack_version"
	fieldKind             = "kind"
	fieldTaxpayer         = "taxpayer"
	fieldSuspensionCase   = "suspension_case"
	fieldHolds            = "holds"
	fieldEffectiveStart   = "effective_start"
	fieldEffectiveEnd     = "effective_end"
	fieldEffectiveDate    = "effective_date"
	fieldDecisionState    = "decision_state"
	fieldStatus           = "status"
	fieldFrequency        = "frequency"
	fieldFirstPeriodStart = "first_period_start"
	pointerKind           = "/kind"
	pointerTaxpayer       = "/taxpayer"
	reasonMissing         = "missing"
	reasonNotAllowed      = "not_allowed"
	reasonUnknownCode     = "unknown_code"
	kindImmutableDetail   = "party kind cannot be changed by a profile amendment"

	isoDateLayout                 = "2006-01-02"
	eventDatePointer              = "/event_date"
	proposedStatePointer          = "/proposed_state"
	supportingReferencePointer    = "/supporting_reference"
	declarationsPointer           = "/declarations"
	fullNamePointer               = "/full_name"
	bankReferencePointer          = "/profile/bank_reference"
	pointerClearance              = "/clearance"
	suspensionEndDatePointer      = "/end_date"
	suspensionReasonCodePointer   = "/reason_code"
	suspensionReasonNotConfigured = "reason code is not configured"
)

// Hold reason codes stored on an application revision.
const (
	HoldPossibleMatch          = "possible_match"
	HoldPossibleMatchConfirmed = "possible_match_confirmed"
	HoldChecksPending          = "checks_pending"
)

// Decision actions stored in the registration decision log.
const (
	DecisionSubmitted       = "submitted"
	DecisionHeld            = "held"
	DecisionReturned        = "returned"
	DecisionRejected        = "rejected"
	DecisionApproved        = "approved"
	DecisionWithdrawn       = "withdrawn"
	DecisionRevised         = "revised"
	DecisionActivated       = "activated"
	DecisionBlocked         = "activation_blocked"
	DecisionStatusProposed  = "status_proposed"
	DecisionStatusRejected  = "status_rejected"
	DecisionSuspended       = "suspended"
	DecisionReactivated     = "reactivated"
	DecisionClosed          = "closed"
	DecisionDormant         = "dormant"
	DecisionDeregistered    = "deregistered"
	DecisionDeceased        = "deceased"
	DecisionClosureBlocked  = "closure_blocked"
	DecisionStatusCancelled = "status_cancelled"
)

// ErrStateConflict reports a command the application's current state refuses.
var ErrStateConflict = domain.NewConflict(domain.ReasonInvalidState, pointerState, "application state does not allow this action")

// ErrStaleRevision reports an expected revision that is not current.
var ErrStaleRevision = domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "revision does not match current application revision")

// ErrProfileSuperseded reports a profile amendment based on a party profile
// revision that a completed amendment has already replaced.
var ErrProfileSuperseded = domain.NewConflict(domain.ReasonProfileSuperseded, "/prior_party_revision", "profile revision was superseded by a completed amendment")

const (
	maintenanceRequestOpenReason  = "maintenance_request_open"
	pointerOpenMaintenanceRequest = "/open_request"
	pointerActiveReservation      = "/active_reservation"
	reasonReservationConflict     = "reservation_conflict"
)

// openMaintenanceRequestError reports that the taxpayer already has an
// approval-gated amendment awaiting a decision. It carries the identifier of
// the request holding the reservation and maps to HTTP 409.
type openMaintenanceRequestError struct {
	reference string
}

func (e *openMaintenanceRequestError) Error() string {
	return "maintenance request " + e.reference + " is already open"
}

func (e *openMaintenanceRequestError) Unwrap() error {
	return domain.ErrConflict
}

// Conflict names the open maintenance request rule.
func (e *openMaintenanceRequestError) Conflict() domain.ConflictInfo {
	return domain.ConflictInfo{Pointer: pointerOpenMaintenanceRequest, Reason: maintenanceRequestOpenReason, Detail: "request " + e.reference + " is already open"}
}

// Event is the history effect of one listed state transition.
type Event struct {
	PreviousState string
	NextState     string
	Action        string
	ChangedFields []string
}

// typeRegistrationTransitions lists the tax-type registration state machine.
var typeRegistrationTransitions = map[string]map[string]Event{
	TypeRegistrationStatePending: {
		TypeRegistrationStateApproved:  {PreviousState: TypeRegistrationStatePending, NextState: TypeRegistrationStateApproved, Action: ActionTypeRegistrationApproved, ChangedFields: []string{fieldState, fieldEffectiveStart}},
		TypeRegistrationStateRejected:  {PreviousState: TypeRegistrationStatePending, NextState: TypeRegistrationStateRejected, Action: ActionTypeRegistrationRejected, ChangedFields: []string{fieldState}},
		TypeRegistrationStateCancelled: {PreviousState: TypeRegistrationStatePending, NextState: TypeRegistrationStateCancelled, Action: ActionTypeRegistrationWithdrawn, ChangedFields: []string{fieldState}},
	},
	TypeRegistrationStateApproved: {
		TypeRegistrationStateActive:    {PreviousState: TypeRegistrationStateApproved, NextState: TypeRegistrationStateActive, Action: ActionTypeRegistrationActivated, ChangedFields: []string{fieldState, fieldEffectiveStart, fieldFrequency, fieldFirstPeriodStart, "first_period_end"}},
		TypeRegistrationStateCancelled: {PreviousState: TypeRegistrationStateApproved, NextState: TypeRegistrationStateCancelled, Action: ActionTypeRegistrationWithdrawn, ChangedFields: []string{fieldState}},
	},
	TypeRegistrationStateActive: {
		TypeRegistrationStateSuspended: {PreviousState: TypeRegistrationStateActive, NextState: TypeRegistrationStateSuspended, Action: ActionTypeRegistrationSuspended, ChangedFields: []string{fieldState}},
		TypeRegistrationStateClosed:    {PreviousState: TypeRegistrationStateActive, NextState: TypeRegistrationStateClosed, Action: ActionTypeRegistrationClosed, ChangedFields: []string{fieldState, fieldEffectiveEnd}},
	},
	TypeRegistrationStateSuspended: {
		TypeRegistrationStateActive: {PreviousState: TypeRegistrationStateSuspended, NextState: TypeRegistrationStateActive, Action: ActionTypeRegistrationReactivated, ChangedFields: []string{fieldState, fieldEffectiveDate}},
		TypeRegistrationStateClosed: {PreviousState: TypeRegistrationStateSuspended, NextState: TypeRegistrationStateClosed, Action: ActionTypeRegistrationClosed, ChangedFields: []string{fieldState, fieldEffectiveEnd}},
	},
}

// TypeRegistrationTransition returns the history event for a listed tax-type
// registration state change.
func TypeRegistrationTransition(from, to string) (Event, bool) {
	byTarget, ok := typeRegistrationTransitions[from]
	if !ok {
		return Event{}, false
	}
	event, ok := byTarget[to]
	return event, ok
}

var transitionTable = map[string]map[string]Event{
	StateDraft: {
		StateSubmitted: {PreviousState: StateDraft, NextState: StateSubmitted, Action: ActionSubmitted, ChangedFields: []string{fieldState, fieldPackVersion}},
		StateCancelled: {PreviousState: StateDraft, NextState: StateCancelled, Action: ActionWithdrawn, ChangedFields: []string{fieldState}},
	},
	StateSubmitted: {
		StateHeld:      {PreviousState: StateSubmitted, NextState: StateHeld, Action: ActionHeld, ChangedFields: []string{fieldState, fieldHolds}},
		StateReturned:  {PreviousState: StateSubmitted, NextState: StateReturned, Action: ActionReturned, ChangedFields: []string{fieldState}},
		StateRejected:  {PreviousState: StateSubmitted, NextState: StateRejected, Action: ActionRejected, ChangedFields: []string{fieldState}},
		StateApproved:  {PreviousState: StateSubmitted, NextState: StateApproved, Action: ActionApproved, ChangedFields: []string{fieldState}},
		StateCancelled: {PreviousState: StateSubmitted, NextState: StateCancelled, Action: ActionWithdrawn, ChangedFields: []string{fieldState}},
	},
	StateHeld: {
		StateSubmitted: {PreviousState: StateHeld, NextState: StateSubmitted, Action: ActionSubmitted, ChangedFields: []string{fieldState, fieldHolds}},
		StateReturned:  {PreviousState: StateHeld, NextState: StateReturned, Action: ActionReturned, ChangedFields: []string{fieldState}},
		StateRejected:  {PreviousState: StateHeld, NextState: StateRejected, Action: ActionRejected, ChangedFields: []string{fieldState}},
		StateCancelled: {PreviousState: StateHeld, NextState: StateCancelled, Action: ActionWithdrawn, ChangedFields: []string{fieldState}},
	},
	StateReturned: {
		StateDraft:     {PreviousState: StateReturned, NextState: StateDraft, Action: ActionRevision, ChangedFields: []string{fieldState}},
		StateCancelled: {PreviousState: StateReturned, NextState: StateCancelled, Action: ActionWithdrawn, ChangedFields: []string{fieldState}},
	},
	StateRejected: {
		StateDraft: {PreviousState: StateRejected, NextState: StateDraft, Action: ActionRevision, ChangedFields: []string{fieldState}},
	},
	StateApproved: {
		StateCompleted: {PreviousState: StateApproved, NextState: StateCompleted, Action: ActionCompleted, ChangedFields: []string{fieldState}},
	},
}

// Transition returns the history event for a listed state change. Unlisted
// transitions are absent, so callers can refuse them.
func Transition(from, to string) (Event, bool) {
	byTarget, ok := transitionTable[from]
	if !ok {
		return Event{}, false
	}
	event, ok := byTarget[to]
	return event, ok
}

// CompulsoryRegistration carries the compulsory source, evidence and statutory
// start date of an officer-initiated registration request.
type CompulsoryRegistration = party.CompulsoryRegistration

// Application is the stored registration application as exposed over HTTP.
type Application struct {
	escalatedBy, partialApprover string                      `json:"-"`
	EvidenceChecklist            *EvidenceChecklist          `json:"evidence_checklist,omitempty"`
	Receipt                      *credential.Acknowledgement `json:"receipt,omitempty"`

	segment              string                    `json:"-"`
	YearEndPeriod        *domain.YearEndPeriod     `json:"transitional_period,omitempty"`
	Warnings             []string                  `json:"warnings,omitempty"`
	Claimant             string                    `json:"claimant,omitempty"`
	CaptureDueDate       string                    `json:"capture_due_date"`
	Guidance             *party.Guidance           `json:"guidance,omitempty"`
	PassHistory          []audit.HistoryEntry      `json:"pass_history,omitempty"`
	PassReason           string                    `json:"pass_reason,omitempty"`
	Pass                 *TradingPass              `json:"pass,omitempty"`
	Reference            string                    `json:"reference"`
	Kind                 string                    `json:"kind"`
	Purpose              string                    `json:"purpose"`
	State                string                    `json:"state"`
	Revision             int                       `json:"revision"`
	PriorPartyRevision   int                       `json:"prior_party_revision,omitempty"`
	Owner                string                    `json:"owner,omitempty"`
	Source               string                    `json:"source"`
	Maker                string                    `json:"maker"`
	Office               string                    `json:"office"`
	PackVersion          string                    `json:"pack_version"`
	Lineage              string                    `json:"lineage"`
	Holds                []string                  `json:"holds"`
	Party                string                    `json:"party,omitempty"`
	TaxpayerRef          string                    `json:"taxpayer_reference,omitempty"`
	Taxpayer             *TaxpayerSummary          `json:"taxpayer,omitempty"`
	SubmittedAt          *time.Time                `json:"submitted_at,omitempty"`
	CompletedAt          *time.Time                `json:"completed_at,omitempty"`
	Compulsory           *CompulsoryRegistration   `json:"compulsory,omitempty"`
	Profile              party.Profile             `json:"profile"`
	priorProfile         *party.Profile            `json:"-"`
	Selections           []countrypack.TaxChoice   `json:"selections"`
	Eligibility          []countrypack.TaxDecision `json:"eligibility,omitempty"`
	compulsoryApprovedBy string                    `json:"-"`
	compulsoryApprovedAt *time.Time                `json:"-"`
	Risk                 *RiskAssessment           `json:"risk,omitempty"`
	RiskDelivery         *RiskDelivery             `json:"risk_delivery,omitempty"`
	RiskPreview          *RiskAssessment           `json:"risk_preview,omitempty"`
	CreatedAt            time.Time                 `json:"created_at"`
	UpdatedAt            time.Time                 `json:"updated_at"`
	Contributors         []string                  `json:"contributors,omitempty"`
	History              []audit.HistoryEntry      `json:"history,omitempty"`
	Decisions            []Decision                `json:"decisions,omitempty"`
	ReviewSignals        []ReviewSignal            `json:"review_signals,omitempty"`
	Candidates           []duplicate.Candidate     `json:"candidates,omitempty"`
	TypeRegistrations    []TypeRegistration        `json:"type_registrations,omitempty"`
	TierRouting          *TierRouting              `json:"tier_routing,omitempty"`
	SharedBank           *SharedBankStatus         `json:"shared_bank,omitempty"`
	Clarifications       []Clarification           `json:"clarifications,omitempty"`
	LegalReferrals       []LegalReferral           `json:"legal_referrals,omitempty"`
	ProcessingClock      *ProcessingClock          `json:"processing_clock,omitempty"`
}

func (a *Application) applyOwnerView(reader string) {
	a.Guidance = party.OwnerGuidance(a.State, a.Owner, reader)
	if a.Owner == "" || reader != a.Owner {
		return
	}
	a.RiskPreview = nil
	a.Risk = nil
	a.RiskDelivery = nil
	a.LegalReferrals = nil
}

// Decision is one immutable registration decision record.
type Decision struct {
	Target      string    `json:"target"`
	Revision    int       `json:"revision"`
	Action      string    `json:"action"`
	Actor       string    `json:"actor"`
	Office      string    `json:"office"`
	Reason      string    `json:"reason,omitempty"`
	RecordedAt  time.Time `json:"recorded_at"`
	PackVersion string    `json:"pack_version"`
}

// TaxpayerSummary is the active taxpayer binding for a completed application.
type TaxpayerSummary struct {
	SimplifiedVATOnly bool   `json:"simplified_vat_only,omitempty"`
	Reference         string `json:"reference"`
	Party             string `json:"party"`
	TIN               string `json:"tin"`
	RegisteredOn      string `json:"registered_on"`
	Status            string `json:"status"`
}

// ProfileView is the scoped lookup result by TIN and the owner's own profile.
type ProfileView struct {
	DisplayTIN          string               `json:"display_tin,omitempty"`
	LegalReferrals      []LegalReferral      `json:"legal_referrals,omitempty"`
	Party               string               `json:"party"`
	Application         string               `json:"application"`
	Kind                string               `json:"kind"`
	DisplayName         string               `json:"display_name"`
	Office              string               `json:"office"`
	PackVersion         string               `json:"pack_version"`
	Revision            int                  `json:"revision"`
	Profile             party.Profile        `json:"profile"`
	Accreditation       *AccreditationView   `json:"accreditation,omitempty"`
	FilingSignals       []FilingSignal       `json:"filing_signals,omitempty"`
	Taxpayer            TaxpayerSummary      `json:"taxpayer"`
	FirstImportIntentOn string               `json:"first_import_intent_on,omitempty"`
	Risk                *RiskAssessment      `json:"risk,omitempty"`
	RiskDelivery        *RiskDelivery        `json:"risk_delivery,omitempty"`
	Segmentation        *SegmentationRecord  `json:"segmentation,omitempty"`
	EffectiveDate       string               `json:"effective_date,omitempty"`
	Archived            bool                 `json:"archived,omitempty"`
	ArchivedAt          string               `json:"archived_at,omitempty"`
	TerminalEventDate   string               `json:"terminal_event_date,omitempty"`
	RetentionYears      int                  `json:"retention_years,omitempty"`
	RetentionUntil      string               `json:"retention_until,omitempty"`
	ReadOnly            bool                 `json:"read_only,omitempty"`
	History             []audit.HistoryEntry `json:"history,omitempty"`
}

// SegmentationRecord is one immutable persisted segmentation decision tied to
// the exact party profile revision and pack edition that produced it.
type SegmentationRecord struct {
	Party           string `json:"party"`
	ProfileRevision int    `json:"profile_revision"`
	Application     string `json:"application,omitempty"`
	countrypack.SegmentationDecision
	RecordedAt time.Time `json:"recorded_at"`
}

// RiskAssessment is one immutable final risk outcome keyed to an exact party
// profile revision and pack edition. A light pass has no taxpayer yet, so the
// party reference is the subject.
type RiskAssessment struct {
	TrustedTrader       *TrustedTraderRisk `json:"trusted_trader,omitempty"`
	Subject             string             `json:"subject"`
	Revision            int                `json:"revision"`
	Application         string             `json:"application,omitempty"`
	ApplicationRevision int                `json:"application_revision,omitempty"`
	PackVersion         string             `json:"pack_version"`
	Band                string             `json:"band"`
	RuleID              string             `json:"rule_id"`
	Reasons             []string           `json:"reasons"`
	AssessedAt          time.Time          `json:"assessed_at"`
}

// IsReview reports whether the assessment requests joint review.
func (a RiskAssessment) IsReview() bool {
	return a.Band == countrypack.RiskOutcomeReview
}

// SegmentationView exposes the current segmentation result with its protected
// explanation and every preserved prior result to scoped staff.
type SegmentationView struct {
	Party           string               `json:"party"`
	Taxpayer        TaxpayerSummary      `json:"taxpayer"`
	ProfileRevision int                  `json:"profile_revision"`
	Current         SegmentationRecord   `json:"current"`
	History         []SegmentationRecord `json:"history"`
}

// SubmitRequest carries the expected revision of a submission and the
// verification material required by a profile amendment's effective tier.
type SubmitRequest struct {
	Office             *string               `json:"office,omitempty"`
	PassReason         string                `json:"pass_reason,omitempty"`
	Revision           *int                  `json:"revision"`
	OneTimeCode        string                `json:"one_time_code,omitempty"`
	StepUpProof        string                `json:"step_up_proof,omitempty"`
	EvidenceReferences []string              `json:"evidence_references,omitempty"`
	WalkIn             *WalkInRepresentative `json:"walk_in,omitempty"`
}

// ReasonRequest carries the expected revision and a required reason.
type ReasonRequest struct {
	Revision *int    `json:"revision"`
	Reason   *string `json:"reason"`
}

// ReviseRequest carries a draft correction.
type ReviseRequest struct {
	Revision   *int                     `json:"revision"`
	Reason     *string                  `json:"reason"`
	Profile    json.RawMessage          `json:"profile"`
	Selections *[]countrypack.TaxChoice `json:"selections"`
}

// EvaluateSelectionsRequest carries optional tax choices to evaluate. When
// absent, stored onboarding choices or every enabled type are evaluated.
type EvaluateSelectionsRequest struct {
	Selections *[]countrypack.TaxChoice `json:"selections"`
}

// TaxChoiceEvaluation is the safe eligibility and reasons returned for a
// selection batch at onboarding or for a later request.
type TaxChoiceEvaluation struct {
	CustomsReadiness *CustomsReadiness         `json:"customs_readiness,omitempty"`
	PackVersion      string                    `json:"pack_version"`
	Context          string                    `json:"context"`
	Eligibility      []countrypack.TaxDecision `json:"eligibility"`
}

// TypeRegistration is one persisted request for a taxpayer and tax type. It
// carries the requested start day, requester, contributor history and pack
// edition. Effective dates and filing fields are populated at activation.
type TypeRegistration struct {
	reviewChain    []string                         `json:"-"`
	DetailsVersion int                              `json:"details_version,omitempty"`
	DetailsStart   string                           `json:"details_start,omitempty"`
	DetailsEnd     string                           `json:"details_end,omitempty"`
	Details        *countrypack.RegistrationDetails `json:"details,omitempty"`
	Dormant        bool                             `json:"dormant"`
	Exempt         bool                             `json:"exempt"`

	FIN                string                   `json:"fin,omitempty"`
	BranchReference    string                   `json:"branch_reference,omitempty"`
	Provisional        bool                     `json:"provisional"`
	mandatory          bool                     `json:"-"`
	requestBatch       string                   `json:"-"`
	Reference          string                   `json:"reference"`
	Taxpayer           string                   `json:"taxpayer"`
	Type               string                   `json:"type"`
	State              string                   `json:"state"`
	RequestedStart     string                   `json:"requested_start"`
	Requester          string                   `json:"requester"`
	RequestedAt        time.Time                `json:"requested_at"`
	Voluntary          bool                     `json:"voluntary"`
	PackVersion        string                   `json:"pack_version"`
	SourceApplication  string                   `json:"source_application,omitempty"`
	Compulsory         *CompulsoryRegistration  `json:"compulsory,omitempty"`
	Revision           int                      `json:"revision"`
	EffectiveStart     string                   `json:"effective_start,omitempty"`
	EffectiveEnd       string                   `json:"effective_end,omitempty"`
	EffectiveDate      string                   `json:"effective_date,omitempty"`
	Archived           bool                     `json:"archived,omitempty"`
	ArchivedAt         string                   `json:"archived_at,omitempty"`
	TerminalEventDate  string                   `json:"terminal_event_date,omitempty"`
	RetentionYears     int                      `json:"retention_years,omitempty"`
	RetentionUntil     string                   `json:"retention_until,omitempty"`
	ReadOnly           bool                     `json:"read_only,omitempty"`
	Frequency          string                   `json:"frequency,omitempty"`
	FirstPeriodEnd     string                   `json:"first_period_end,omitempty"`
	FirstPeriodStart   string                   `json:"first_period_start,omitempty"`
	CreatedAt          time.Time                `json:"created_at"`
	UpdatedAt          time.Time                `json:"updated_at"`
	ParentState        string                   `json:"parent_state,omitempty"`
	EffectiveState     string                   `json:"effective_state,omitempty"`
	EffectiveReason    string                   `json:"effective_reason,omitempty"`
	Contributors       []string                 `json:"contributors,omitempty"`
	History            []audit.HistoryEntry     `json:"history,omitempty"`
	Decisions          []Decision               `json:"decisions,omitempty"`
	StatusRequests     []TypeStatusRequest      `json:"status_requests,omitempty"`
	Suspension         *SuspensionClearanceView `json:"suspension,omitempty"`
	compulsory         bool                     `json:"-"`
	compulsorySource   string                   `json:"-"`
	compulsoryEvidence string                   `json:"-"`
	statutoryStart     string                   `json:"-"`
	approvedBy         string                   `json:"-"`
	approvedAt         *time.Time               `json:"-"`
}

// TypeStatusRequest is one reasoned proposal to change a type registration
// state, decided independently by a checker.
type TypeStatusRequest struct {
	ClosureReview
	Reference           string              `json:"reference"`
	Registration        string              `json:"registration"`
	TargetRevision      int                 `json:"target_revision"`
	PreviousState       string              `json:"previous_state"`
	ProposedState       string              `json:"proposed_state"`
	Reason              string              `json:"reason"`
	SupportingReference string              `json:"supporting_reference,omitempty"`
	EventDate           string              `json:"event_date,omitempty"`
	ReasonCode          string              `json:"reason_code,omitempty"`
	EndDate             string              `json:"end_date,omitempty"`
	EvidenceReferences  []string            `json:"evidence_references,omitempty"`
	EffectiveDate       string              `json:"effective_date,omitempty"`
	Owner               string              `json:"owner,omitempty"`
	Maker               string              `json:"maker"`
	DecisionState       string              `json:"decision_state"`
	DecidedBy           string              `json:"decided_by,omitempty"`
	DecidedAt           *time.Time          `json:"decided_at,omitempty"`
	DecisionReason      string              `json:"decision_reason,omitempty"`
	VerificationState   string              `json:"verification_state,omitempty"`
	MissingProofs       []string            `json:"missing_proofs,omitempty"`
	TerminalOutcome     string              `json:"terminal_outcome,omitempty"`
	OutstandingReturns  []OutstandingReturn `json:"outstanding_returns,omitempty"`
	AcknowledgedAt      *time.Time          `json:"acknowledged_at,omitempty"`
	ReminderDueDate     string              `json:"reminder_due_date,omitempty"`
	CancelDueDate       string              `json:"cancel_due_date,omitempty"`
	ReminderSentAt      *time.Time          `json:"reminder_sent_at,omitempty"`
	CancellationSentAt  *time.Time          `json:"cancellation_sent_at,omitempty"`
	MonitorState        string              `json:"monitor_state,omitempty"`
	MonitorClosedAt     *time.Time          `json:"monitor_closed_at,omitempty"`
	CreatedAt           time.Time           `json:"created_at"`
	UpdatedAt           time.Time           `json:"updated_at"`
}

// TypeStatusProposalRequest asks a maker to propose a type status change.
type TypeStatusProposalRequest struct {
	Revision            *int                               `json:"revision"`
	ProposedState       *string                            `json:"proposed_state"`
	Reason              *string                            `json:"reason"`
	SupportingReference *string                            `json:"supporting_reference"`
	EventDate           *string                            `json:"event_date"`
	Verification        *DeregistrationVerificationRequest `json:"verification,omitempty"`
	// ReasonCode, EndDate and EvidenceReferences bind a suspension proposal
	// to a pack-configured reason and its expiry; they are refused on any
	// other proposed state.
	ReasonCode         *string  `json:"reason_code,omitempty"`
	EndDate            *string  `json:"end_date,omitempty"`
	EvidenceReferences []string `json:"evidence_references,omitempty"`
}

// TypeStatusDecisionRequest carries an independent checker decision.
type TypeStatusDecisionRequest struct {
	Revision *int    `json:"revision"`
	Reason   *string `json:"reason"`
}

// TypeRegistrationView is the dated membership read for one taxpayer. It
// exposes only registrations whose effective interval covers the day.
type TypeRegistrationView struct {
	Taxpayer      string             `json:"taxpayer"`
	TIN           string             `json:"tin"`
	Date          string             `json:"date"`
	Registrations []TypeRegistration `json:"registrations"`
}

// DueWorkRequest optionally names the day to process; it defaults to the
// clock's current day.
type DueWorkRequest struct {
	Date          string `json:"date,omitempty"`
	Day           string `json:"day,omitempty"`
	AsOf          string `json:"as_of,omitempty"`
	On            string `json:"on,omitempty"`
	EffectiveDate string `json:"effective_date,omitempty"`
}

// DueWorkResult reports the work applied by one daily due-work run.
type DueWorkResult struct {
	ExpiredPassCount                 int                 `json:"expired_pass_count"`
	Date                             string              `json:"date"`
	Day                              string              `json:"day"`
	Activated                        []TypeRegistration  `json:"activated"`
	Completed                        []TypeRegistration  `json:"completed"`
	ActivatedCount                   int                 `json:"activated_count"`
	BlockedCount                     int                 `json:"blocked_count"`
	Dormant                          []DormantTransition `json:"dormant"`
	DormantCount                     int                 `json:"dormant_count"`
	Exceptions                       []DormancyException `json:"exceptions"`
	ExceptionCount                   int                 `json:"exception_count"`
	SkippedActivity                  int                 `json:"skipped_activity"`
	SkippedPending                   int                 `json:"skipped_pending"`
	SkippedStale                     int                 `json:"skipped_stale"`
	SuspensionRemindersSent          int                 `json:"suspension_reminders_sent,omitempty"`
	SuspensionCancellations          int                 `json:"suspension_cancellations,omitempty"`
	SuspensionWarningsSent           int                 `json:"suspension_warnings_sent,omitempty"`
	SuspensionReviewTasksCreated     int                 `json:"suspension_review_tasks_created,omitempty"`
	SuspensionReviewFlagsRaised      int                 `json:"suspension_review_flags_raised,omitempty"`
	AccreditationExemptionsSuspended int                 `json:"accreditation_exemptions_suspended,omitempty"`
	AccreditationReviewTasksCreated  int                 `json:"accreditation_review_tasks_created,omitempty"`
	AlreadyRunning                   bool                `json:"already_running,omitempty"`
	CatchUp                          bool                `json:"catch_up,omitempty"`
	PreviousRunDay                   string              `json:"previous_run_day,omitempty"`
	Order                            []DailyWorkStep     `json:"order,omitempty"`
}

// DormantTransition reports one taxpayer Active to Dormant transition.
type DormantTransition struct {
	Taxpayer      string `json:"taxpayer"`
	TIN           string `json:"tin,omitempty"`
	PreviousState string `json:"previous_state"`
	NextState     string `json:"next_state"`
	ActivityDate  string `json:"activity_date"`
	InactiveDays  int    `json:"inactive_days"`
	EffectiveDate string `json:"effective_date"`
	Revision      int    `json:"revision,omitempty"`
}

// DormancyException is an explicit review exception when activity history is missing.
type DormancyException struct {
	Taxpayer string `json:"taxpayer"`
	Day      string `json:"day"`
	Reason   string `json:"reason"`
}

// DailyWorkStep records the deterministic pack order of applied work.
type DailyWorkStep struct {
	Stage     string `json:"stage"`
	Kind      string `json:"kind"`
	Target    string `json:"target"`
	Reference string `json:"reference,omitempty"`
}

// RequestTaxTypesRequest carries a later batch of tax type choices for an
// active taxpayer.
type RequestTaxTypesRequest struct {
	BackdateEvidence string                   `json:"backdate_evidence,omitempty"`
	Selections       *[]countrypack.TaxChoice `json:"selections"`
	Compulsory       *CompulsoryRegistration  `json:"compulsory"`
}

// TypeRegistrationBatch is the result of persisting a validated selection
// batch for one taxpayer.
type TypeRegistrationBatch struct {
	CustomsReadiness *CustomsReadiness  `json:"customs_readiness,omitempty"`
	Taxpayer         string             `json:"taxpayer"`
	TIN              string             `json:"tin"`
	Registrations    []TypeRegistration `json:"registrations"`
}

// ResolveRequest asks a checker to resolve one possible match.
type ResolveRequest struct {
	Revision   *int    `json:"revision"`
	Resolution *string `json:"resolution"`
	Reason     *string `json:"reason"`
}

// ApproveRequest asks a checker to approve a submitted revision.
type ApproveRequest struct {
	Revision                  *int     `json:"revision"`
	Reason                    *string  `json:"reason"`
	BankConfirmationReference string   `json:"bank_confirmation_reference,omitempty"`
	EffectiveDate             string   `json:"effective_date,omitempty"`
	EvidenceReferences        []string `json:"evidence_references,omitempty"`
	EvidenceReference         string   `json:"evidence_reference,omitempty"`
}

// CheckRequest identifies the frozen application revision for a check gate.
type CheckRequest struct {
	Application string
	Revision    int
	PackVersion string
	Actor       domain.PrincipalID
	Office      string
	RequestID   string
}

// CheckResult reports whether the gate allows the revision to proceed. An
// unclear result holds the application under the supplied safe reason codes.
type CheckResult struct {
	Clear   bool
	Reasons []string
}

// CheckGate supplies additional requirements alongside mandatory verification.
type CheckGate interface {
	Evaluate(ctx context.Context, tx pgx.Tx, req CheckRequest) (CheckResult, error)
}

// CheckGateFunc adapts a function to CheckGate.
type CheckGateFunc func(ctx context.Context, tx pgx.Tx, req CheckRequest) (CheckResult, error)

// Evaluate implements CheckGate.
func (f CheckGateFunc) Evaluate(ctx context.Context, tx pgx.Tx, req CheckRequest) (CheckResult, error) {
	return f(ctx, tx, req)
}

// NoChecks is the default check gate; it has no configured required checks.
type NoChecks struct{}

// Evaluate reports a clear result.
func (NoChecks) Evaluate(context.Context, pgx.Tx, CheckRequest) (CheckResult, error) {
	return CheckResult{Clear: true}, nil
}

type issueList []party.FieldIssue

func (l *issueList) add(pointer, reason, detail string) {
	*l = append(*l, party.FieldIssue{Pointer: pointer, Reason: reason, Detail: detail})
}

func validationError(issues issueList) error {
	return &party.ValidationError{Issues: []party.FieldIssue(issues)}
}

func parseApproveRequest(req ApproveRequest) (int, string, string, error) {
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	reason := parseOptionalReason(req.Reason, &issues)
	effectiveDate := strings.TrimSpace(req.EffectiveDate)
	if effectiveDate != "" && !validDay(effectiveDate) {
		issues.add(pointerEffectiveDate, reasonInvalidValue,
			"effective_date must be a date in YYYY-MM-DD format")
	}
	if len(issues) > 0 {
		return 0, "", "", validationError(issues)
	}
	return revision, reason, effectiveDate, nil
}

func parseRevisionValue(value *int, issues *issueList) int {
	if value == nil {
		issues.add(pointerRevision, reasonMissing, "revision is required")
		return 0
	}
	if *value < 1 {
		issues.add(pointerRevision, "invalid", "revision must be a positive integer")
		return 0
	}
	return *value
}

func parseRequiredReason(value *string, issues *issueList) string {
	if value == nil {
		issues.add(reasonPointer, reasonMissing, "reason is required")
		return ""
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		issues.add(reasonPointer, "blank", "reason must not be blank")
		return ""
	}
	if utf8.RuneCountInString(*value) > 500 {
		issues.add(reasonPointer, "too_long", "reason must be at most 500 characters")
		return ""
	}
	return *value
}

func parseOptionalReason(value *string, issues *issueList) string {
	if value == nil {
		return ""
	}
	if utf8.RuneCountInString(*value) > 500 {
		issues.add(reasonPointer, "too_long", "reason must be at most 500 characters")
		return ""
	}
	return *value
}

func holdList(open, confirmed int, gate CheckResult) []string {
	holds := make([]string, 0, 4)
	if open > 0 {
		holds = append(holds, HoldPossibleMatch)
	}
	if confirmed > 0 {
		holds = append(holds, HoldPossibleMatchConfirmed)
	}
	if !gate.Clear {
		reasons := gate.Reasons
		if len(reasons) == 0 {
			reasons = []string{HoldChecksPending}
		}
		holds = append(holds, reasons...)
	}
	return dedupeStrings(holds)
}

func candidateCounts(candidates []duplicate.Candidate) (open, confirmed int) {
	for _, candidate := range candidates {
		if !candidate.Blocks() {
			continue
		}
		switch candidate.Resolution {
		case duplicate.ResolutionOpen:
			open++
		case duplicate.ResolutionConfirmed:
			confirmed++
		default:
		}
	}
	return open, confirmed
}

func holdsFromCandidates(candidates []duplicate.Candidate, gate CheckResult) []string {
	open, confirmed := candidateCounts(candidates)
	for _, c := range candidates {
		if c.ContactSignal() {
			open++
		}
	}
	return holdList(open, confirmed, gate)
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func subjectFromProfile(kind string, profile party.Profile) (duplicate.Subject, error) {
	locality := physicalLocality(profile)
	switch kind {
	case duplicate.KindIndividual:
		id := profile.Identity
		if id == nil || id.IssuingCountry == nil || id.DocumentKind == nil || id.DocumentNumber == nil {
			return duplicate.Subject{}, domain.ErrInvalid
		}
		return duplicate.Subject{
			Kind:          duplicate.KindIndividual,
			Issuer:        *id.IssuingCountry,
			DocumentKind:  *id.DocumentKind,
			Number:        *id.DocumentNumber,
			OfficialName:  joinName(profile.GivenNames, profile.FamilyName),
			BirthDate:     stringValue(profile.BirthDate),
			Gender:        stringValue(profile.Gender),
			TradingNames:  profile.TradingNames,
			Locality:      locality,
			BankReference: stringValue(profile.BankReference),
		}, nil
	case duplicate.KindOrganisation:
		if profile.IncorporationCountry == nil || profile.CompanyNumber == nil {
			return duplicate.Subject{}, domain.ErrInvalid
		}
		return duplicate.Subject{
			Kind:          duplicate.KindOrganisation,
			Issuer:        *profile.IncorporationCountry,
			Number:        *profile.CompanyNumber,
			OfficialName:  stringValue(profile.RegisteredName),
			TradingName:   stringValue(profile.TradingName),
			TradeNumber:   stringValue(profile.TradeNumber),
			TradingNames:  profile.TradingNames,
			Locality:      locality,
			BankReference: stringValue(profile.BankReference),
			LEI:           stringValue(profile.LEI),
		}, nil
	default:
		return duplicate.Subject{}, domain.ErrInvalid
	}
}

func physicalLocality(profile party.Profile) string {
	for _, address := range profile.Addresses {
		if address.Use != nil && *address.Use == "physical" {
			return stringValue(address.Locality)
		}
	}
	return ""
}

func joinName(given, family *string) string {
	parts := make([]string, 0, 2)
	if value := strings.TrimSpace(stringValue(given)); value != "" {
		parts = append(parts, value)
	}
	if value := strings.TrimSpace(stringValue(family)); value != "" {
		parts = append(parts, value)
	}
	return strings.Join(parts, " ")
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func displayName(kind string, profile party.Profile) string {
	if kind == duplicate.KindOrganisation {
		name := strings.TrimSpace(stringValue(profile.RegisteredName))
		if name == "" {
			return strings.TrimSpace(stringValue(profile.TradingName))
		}
		return name
	}
	return joinName(profile.GivenNames, profile.FamilyName)
}

func changedProfileFields(oldProfile, newProfile party.Profile) []string {
	oldMap := profileFieldMap(oldProfile)
	newMap := profileFieldMap(newProfile)
	keys := make(map[string]struct{}, len(oldMap)+len(newMap))
	for key := range oldMap {
		keys[key] = struct{}{}
	}
	for key := range newMap {
		keys[key] = struct{}{}
	}
	sorted := make([]string, 0, len(keys))
	for key := range keys {
		sorted = append(sorted, key)
	}
	sort.Strings(sorted)
	changed := make([]string, 0)
	for _, key := range sorted {
		if string(oldMap[key]) != string(newMap[key]) {
			changed = append(changed, key)
		}
	}
	return changed
}

func profileFieldMap(profile party.Profile) map[string]json.RawMessage {
	data, _ := profile.StoredJSON()
	fields := make(map[string]json.RawMessage)
	_ = json.Unmarshal(data, &fields)
	return fields
}

func parseReasonAtRevision(req ReasonRequest, expected int) (string, error) {
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	reason := parseRequiredReason(req.Reason, &issues)
	if len(issues) > 0 {
		return "", validationError(issues)
	}
	if revision != expected {
		return "", ErrStaleRevision
	}
	return reason, nil
}
