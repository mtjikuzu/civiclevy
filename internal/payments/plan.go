package payments

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Plan request API paths.
const (
	PlansPath                   = "/api/v1/taxpayer-accounts/{account}/plans"
	TaxpayerPlansPath           = "/api/v1/taxpayers/{taxpayer_reference}/plans"
	PlanPath                    = "/api/v1/plans/{plan}"
	PlanSubmissionPath          = "/api/v1/plans/{plan}/submission"
	PlanDecisionPath            = "/api/v1/plans/{plan}/decision"
	PlanWithdrawalPath          = "/api/v1/plans/{plan}/withdrawal"
	PlanTerminationsPath        = "/api/v1/plans/{plan}/terminations"
	PlanTerminationDecisionPath = "/api/v1/plan-terminations/{termination}/decision"
)

// Plan lifecycle states, decisions and event identifiers.
const (
	PlanStateDraft               = "draft"
	PlanStatePendingApproval     = "pending_approval"
	PlanStateApproved            = "approved"
	PlanStateAwaitingDownPayment = "awaiting_down_payment"
	PlanStateActivating          = "activating"
	PlanStateActive              = "active"
	PlanStateInGrace             = "in_grace"
	PlanStateTerminating         = "terminating"
	PlanStateCompleted           = "completed"
	PlanStateTerminated          = "terminated"
	PlanStateLapsed              = "lapsed"
	PlanStateRejected            = "rejected"
	PlanStateWithdrawn           = "withdrawn"

	PlanDecisionApprove = "approve"
	PlanDecisionReject  = "reject"

	PlanApprovedAction  = "plan_approved"
	PlanApprovedType    = paymentcontract.TypePrefix + PlanApprovedAction
	SchemaPlanApproved  = "PlanApproved"
	PlanRejectedAction  = "plan_rejected"
	PlanRejectedType    = paymentcontract.TypePrefix + PlanRejectedAction
	SchemaPlanRejected  = "PlanRejected"
	PlanCompletedAction = "plan_completed"
	PlanCompletedType   = paymentcontract.TypePrefix + PlanCompletedAction
	SchemaPlanCompleted = "PlanCompleted"

	PlanActivatedAction = "plan_activated"
	SchemaPlanActivated = "PlanActivated"
	PlanBookedAction    = "plan_booked"
	SchemaPlanBooked    = "PlanBooked"
	PlanSettledAction   = "plan_settled"
	SchemaPlanSettled   = "PlanSettled"
	PlanUnwoundAction   = "plan_unwound"
	SchemaPlanUnwound   = "PlanUnwound"

	PlanTerminatedAction    = "plan_terminated"
	SchemaPlanTerminated    = "PlanTerminated"
	PlanDefaultedAction     = "plan_defaulted"
	PlanDefaultedType       = paymentcontract.TypePrefix + PlanDefaultedAction
	SchemaPlanDefaulted     = "PlanDefaulted"
	PlanTerminationProposed = "proposed"
	PlanTerminationApproved = "approved"
	PlanTerminationRejected = "rejected"
	PlanTerminationCancel   = "cancelled"

	PlanInstalmentReminderAction = "plan_instalment_reminder"
	PlanInstalmentReminderType   = paymentcontract.TypePrefix + PlanInstalmentReminderAction
	SchemaPlanInstalmentReminder = "PlanInstalmentReminder"
	PlanInGraceAction            = "plan_in_grace"
	PlanInGraceType              = paymentcontract.TypePrefix + PlanInGraceAction
	SchemaPlanInGrace            = "PlanInGrace"
	PlanReducedAction            = "plan_reduced"
	PlanReducedType              = paymentcontract.TypePrefix + PlanReducedAction
	SchemaPlanReduced            = "PlanReduced"

	planApprovalKind    = "plan"
	planTargetKind      = planApprovalKind
	planPurpose         = "plan_request"
	planReferencePrefix = "plan-"
)

// JSON Pointers, validation reasons and history actions used by plan requests.
const (
	planAcceptedTermsPointer      = "/accepted_terms"
	planAcceptanceEvidencePointer = "/acceptance_evidence_sha256"
	planDecisionPointer           = "/decision"
	planReasonPointer             = "/reason"
	planRevisionPointer           = "/revision"
	planStatePointer              = "/state"
	planMakerPointer              = "/maker"
	planRolesPointer              = "/roles"
	planApprovalPointer           = "/approval"
	planReadReason                = "plan_detail"
	planReasonTermsRequired       = "terms_not_accepted"
	planReasonEvidenceRequired    = "evidence_required"
	planReasonField               = "invalid"
	planReasonRequired            = "reason_required"
	planReasonInvalidState        = "The plan is not in a state that accepts this action."
	planReasonMakerApprover       = "The maker cannot decide this plan."
	planReasonReasonRequired      = "Supply a reason for the rejection."
	planReasonRevision            = "Supply a non-negative revision."
	planReasonDecision            = "Choose approve or reject."
	planEvidenceDetail            = "Supply the 64-digit hexadecimal SHA-256 hash of the taxpayer's acceptance evidence."

	planActionRequested           = "plan_requested"
	planActionSubmitted           = "plan_submitted"
	planActionApproved            = "plan_approved"
	planActionRejected            = "plan_rejected"
	planActionWithdrawn           = "plan_withdrawn"
	planActionVoted               = "plan_review_voted"
	planActionAwaitingDownPayment = "plan_awaiting_down_payment"
	planActionActivating          = "plan_activating"
	planActionDownPaymentCleared  = "plan_down_payment_cleared"
	planActionActivated           = PlanActivatedAction
	planActionFailed              = "plan_activation_refused"
	planActionCompleted           = PlanCompletedAction
	planActionAdopted             = "plan_adopted"
	planActionInGrace             = PlanInGraceAction
	planActionGraceCleared        = "plan_grace_cleared"
	planActionLapsed              = "plan_lapsed"

	planActionTerminating          = "plan_terminating"
	planActionTerminated           = PlanTerminatedAction
	planActionTerminationCancelled = "plan_termination_cancelled"
	planActionTerminationProposed  = "plan_termination_proposed"
	planActionTerminationApproved  = "plan_termination_approved"
	planActionTerminationRejected  = "plan_termination_rejected"
	planActionTerminationVoted     = "plan_termination_voted"
)

// Plan history field names.
const (
	planFieldState              = "state"
	planFieldRevision           = "revision"
	planFieldDecidedBy          = "decided_by"
	planFieldApprovedSystem     = "approved_by_system"
	planFieldRejectionReason    = "rejection_reason"
	planFieldRefusal            = "refusal_reason"
	planFieldReferences         = "instalment_liability_references"
	planFieldApproval           = "approval"
	planFieldTermsSHA256        = "terms_sha256"
	planFieldAcceptance         = "acceptance"
	planFieldAcceptanceEvidence = "acceptance_evidence_sha256"
	planFieldCover              = "cover"
	planFieldSchedule           = "schedule"
	planFieldAccelerated        = "accelerated_amount"
)

// PlanRequest asks to save a plan simulation as a draft request.
type PlanRequest struct {
	Track                    string `json:"track"`
	Instalments              int    `json:"instalments"`
	Method                   string `json:"method"`
	DownPayment              string `json:"down_payment"`
	AcceptedTerms            bool   `json:"accepted_terms"`
	AcceptanceEvidenceSHA256 string `json:"acceptance_evidence_sha256,omitempty"`
}

// PlanSubmissionRequest submits a draft plan for self-service approval or review.
type PlanSubmissionRequest struct {
	Revision int `json:"revision,omitempty"`
}

// PlanDecisionRequest approves or rejects a plan awaiting banded review.
type PlanDecisionRequest struct {
	Revision int    `json:"revision,omitempty"`
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// PlanWithdrawalRequest withdraws a draft or a plan awaiting review.
type PlanWithdrawalRequest struct {
	Revision int    `json:"revision,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Plan is a saved instalment plan with its pinned cover and schedule.
type Plan struct {
	Reference                     string             `json:"reference"`
	AccountReference              string             `json:"account_reference"`
	RegistrationReference         string             `json:"registration_reference"`
	TaxpayerReference             string             `json:"taxpayer_reference"`
	TaxType                       string             `json:"tax_type"`
	Currency                      string             `json:"currency"`
	Track                         string             `json:"track"`
	Instalments                   int                `json:"instalments"`
	Method                        string             `json:"method"`
	Arrears                       string             `json:"arrears"`
	DownPayment                   string             `json:"down_payment"`
	NotYetDue                     string             `json:"not_yet_due"`
	AcceptedTerms                 bool               `json:"accepted_terms"`
	AcceptanceEvidenceSHA256      string             `json:"acceptance_evidence_sha256,omitempty"`
	TermsSHA256                   string             `json:"terms_sha256"`
	State                         string             `json:"state"`
	Maker                         domain.PrincipalID `json:"maker"`
	ApprovedBySystem              bool               `json:"approved_by_system"`
	DecidedBy                     domain.PrincipalID `json:"decided_by,omitempty"`
	RejectionReason               string             `json:"rejection_reason,omitempty"`
	RefusalReason                 string             `json:"refusal_reason,omitempty"`
	AcceleratedAmount             string             `json:"accelerated_amount,omitempty"`
	CoveredLiabilities            []PlanCover        `json:"covered_liabilities"`
	Schedule                      []PlanInstalment   `json:"schedule"`
	InstalmentLiabilityReferences []string           `json:"instalment_liability_references,omitempty"`
	Revision                      int                `json:"revision"`
	CreatedAt                     time.Time          `json:"created_at"`
	UpdatedAt                     time.Time          `json:"updated_at"`
}

// PlanCover is one pinned covered liability with its share of the down payment.
type PlanCover struct {
	LiabilityReference string            `json:"liability_reference"`
	DueDate            string            `json:"due_date"`
	Amount             string            `json:"amount"`
	DownPayment        string            `json:"down_payment"`
	OpenByComponent    map[string]string `json:"open_by_component"`
}

// PlanInstalment is one pinned instalment of a saved schedule. The Liability
// reference and settlement State are filled on plan reads once booked.
type PlanInstalment struct {
	Number             int    `json:"number"`
	DueDate            string `json:"due_date"`
	Capital            string `json:"capital"`
	Interest           string `json:"interest"`
	LiabilityReference string `json:"liability_reference,omitempty"`
	State              string `json:"state,omitempty"`
}

// PlanApproved announces a plan contract with its pinned cover and schedule.
type PlanApproved struct {
	domain.PayloadSchema
	Reference             string           `json:"reference"`
	AccountReference      string           `json:"account_reference"`
	RegistrationReference string           `json:"registration_reference"`
	TaxpayerReference     string           `json:"taxpayer_reference"`
	TaxType               string           `json:"tax_type"`
	Currency              string           `json:"currency"`
	Track                 string           `json:"track"`
	Instalments           int              `json:"instalments"`
	Method                string           `json:"method"`
	Arrears               string           `json:"arrears"`
	DownPayment           string           `json:"down_payment"`
	TermsSHA256           string           `json:"terms_sha256"`
	CoveredLiabilities    []PlanCover      `json:"covered_liabilities"`
	Schedule              []PlanInstalment `json:"schedule"`
}

// PlanRejected announces that a plan was rejected and why.
type PlanRejected struct {
	domain.PayloadSchema
	Reference         string `json:"reference"`
	AccountReference  string `json:"account_reference"`
	TaxpayerReference string `json:"taxpayer_reference"`
	Reason            string `json:"reason"`
}

// PlanCompleted announces that a plan settled and completed.
type PlanCompleted struct {
	domain.PayloadSchema
	Reference             string `json:"reference"`
	AccountReference      string `json:"account_reference"`
	RegistrationReference string `json:"registration_reference"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	TaxType               string `json:"tax_type"`
	Currency              string `json:"currency"`
}

// PlanInstalmentReminder announces an upcoming unsettled instalment.
type PlanInstalmentReminder struct {
	domain.PayloadSchema
	Reference         string `json:"reference"`
	AccountReference  string `json:"account_reference"`
	TaxpayerReference string `json:"taxpayer_reference"`
	Currency          string `json:"currency"`
	InstalmentNumber  int    `json:"instalment_number"`
	DueDate           string `json:"due_date"`
	Amount            string `json:"amount"`
}

// PlanInGrace warns that a plan has an unsettled instalment past its due day.
type PlanInGrace struct {
	domain.PayloadSchema
	Reference         string `json:"reference"`
	AccountReference  string `json:"account_reference"`
	TaxpayerReference string `json:"taxpayer_reference"`
	Currency          string `json:"currency"`
	InstalmentNumber  int    `json:"instalment_number"`
	DueDate           string `json:"due_date"`
	Amount            string `json:"amount"`
	GraceUntil        string `json:"grace_until"`
}

// PlanReduced announces that a set-off settled tail instalments and the
// remaining instalments were reduced without changing their due days.
type PlanReduced struct {
	domain.PayloadSchema
	Reference          string           `json:"reference"`
	AccountReference   string           `json:"account_reference"`
	TaxpayerReference  string           `json:"taxpayer_reference"`
	Currency           string           `json:"currency"`
	LastDueDay         string           `json:"last_due_day"`
	SettledInstalments []int            `json:"settled_instalments"`
	Instalments        []PlanInstalment `json:"instalments"`
}

// PlanDefaulted announces that a plan passed grace with an unsettled
// instalment and a termination opened.
type PlanDefaulted struct {
	domain.PayloadSchema
	Reference             string `json:"reference"`
	AccountReference      string `json:"account_reference"`
	RegistrationReference string `json:"registration_reference"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	TaxType               string `json:"tax_type"`
	Currency              string `json:"currency"`
	InstalmentNumber      int    `json:"instalment_number"`
	DueDate               string `json:"due_date"`
	Amount                string `json:"amount"`
	GraceUntil            string `json:"grace_until"`
	DefaultedOn           string `json:"defaulted_on"`
}

type validatedPlanRequest struct {
	input                    planSimulationInput
	acceptanceEvidenceSHA256 string
}

// validatePlanRequest checks the accepted terms and the simulation fields
// for a taxpayer self-service request.
func validatePlanRequest(pack *countrypack.Pack, req PlanRequest) (planSimulationInput, error) {
	values, err := validatePlanRequestFor(pack, req, false)
	return values.input, err
}

// validatePlanRequestFor checks the simulation fields and the acceptance.
// An officer request must carry evidence of the taxpayer's acceptance and
// does not rely on the accepted_terms flag; a self-service request still
// requires accepted_terms and may optionally record acceptance evidence.
func validatePlanRequestFor(pack *countrypack.Pack, req PlanRequest,
	officer bool,
) (validatedPlanRequest, error) {
	input, simErr := validatePlanSimulation(pack, PlanSimulationRequest{
		Track: req.Track, Instalments: req.Instalments, Method: req.Method, DownPayment: req.DownPayment,
	})
	var issues []api.FieldError
	evidence, evidenceOK := normalizeSHA256(req.AcceptanceEvidenceSHA256)
	hasEvidence := strings.TrimSpace(req.AcceptanceEvidenceSHA256) != ""
	if officer || hasEvidence {
		if !evidenceOK {
			issues = append(issues, api.FieldError{Pointer: planAcceptanceEvidencePointer,
				Reason: planReasonEvidenceRequired, Detail: planEvidenceDetail})
		}
	}
	if !officer && !req.AcceptedTerms {
		issues = append(issues, api.FieldError{Pointer: planAcceptedTermsPointer,
			Reason: planReasonTermsRequired, Detail: "Accept the plan terms shown before requesting a plan."})
	}
	if simErr != nil {
		var validation *planValidationError
		if !errors.As(simErr, &validation) {
			return validatedPlanRequest{}, simErr
		}
		issues = append(issues, validation.Issues...)
	}
	if len(issues) > 0 {
		return validatedPlanRequest{}, newPlanValidationError(issues...)
	}
	return validatedPlanRequest{input: input, acceptanceEvidenceSHA256: evidence}, nil
}

// planRequiresReview reports whether a plan always needs officer review
// whatever the amount and term band: every non-standard track, including
// hardship, and every plan requested by an officer with acceptance evidence.
func planRequiresReview(track, acceptanceEvidenceSHA256 string) bool {
	return track != countrypack.PlanTrackStandard || acceptanceEvidenceSHA256 != ""
}

// planSelfServiceBand reports whether it is inside the pack's self-service limit.
func planSelfServiceBand(pack *countrypack.Pack, arrearsMinor int64, termMonths int) (bool, error) {
	limit, err := pack.MoneyMinor(pack.Payments.Plans.SelfService.MaxArrears)
	if err != nil {
		return false, err
	}
	return arrearsMinor <= limit && termMonths <= pack.Payments.Plans.SelfService.MaxTermMonths, nil
}

type planCoverAmount struct {
	liabilityReference string
	dueDate            string
	amountMinor        int64
	downPaymentMinor   int64
	openByComponent    map[string]string
}

// planAllocateCover orders covered liabilities oldest due day first and
// allocates the down payment across them in that order.
func planAllocateCover(covered []PlanCoveredLiability, downPaymentMinor int64,
	scale int,
) ([]planCoverAmount, error) {
	items := make([]planCoverAmount, 0, len(covered))
	for _, item := range covered {
		minor, err := planMoneyMinor(item.Amount, scale)
		if err != nil {
			return nil, err
		}
		items = append(items, planCoverAmount{
			liabilityReference: item.LiabilityReference, dueDate: item.DueDate,
			amountMinor: minor, openByComponent: maps.Clone(item.OpenByComponent),
		})
	}
	slices.SortFunc(items, func(left, right planCoverAmount) int {
		return cmp.Or(cmp.Compare(left.dueDate, right.dueDate),
			cmp.Compare(left.liabilityReference, right.liabilityReference))
	})
	remaining := downPaymentMinor
	for index := range items {
		share := min(remaining, items[index].amountMinor)
		if share < 0 {
			share = 0
		}
		items[index].downPaymentMinor = share
		remaining -= share
	}
	if remaining != 0 {
		return nil, domain.NewError(domain.CodeInvalid, "down payment exceeds covered arrears")
	}
	return items, nil
}

func planMoneyMinor(raw string, scale int) (int64, error) {
	_, minor, err := domain.ParseMoneyInput(raw, scale)
	return minor, err
}

type planTerms struct {
	Track              string           `json:"track"`
	Instalments        int              `json:"instalments"`
	Method             string           `json:"method"`
	Arrears            string           `json:"arrears"`
	DownPayment        string           `json:"down_payment"`
	NotYetDue          string           `json:"not_yet_due"`
	CoveredLiabilities []PlanCover      `json:"covered_liabilities"`
	Schedule           []PlanInstalment `json:"schedule"`
}

// planTermsDigest hashes the terms shown to the taxpayer for the saved request.
func planTermsDigest(terms planTerms) (string, error) {
	data, err := json.Marshal(terms)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

type planTransition struct {
	from string
	to   string
}

var planSimpleTransitions = map[string]planTransition{
	planActionSubmitted:           {PlanStateDraft, PlanStatePendingApproval},
	planActionApproved:            {PlanStatePendingApproval, PlanStateApproved},
	planActionRejected:            {PlanStatePendingApproval, PlanStateRejected},
	planActionAwaitingDownPayment: {PlanStateApproved, PlanStateAwaitingDownPayment},
	planActionActivating:          {PlanStateApproved, PlanStateActivating},
	planActionDownPaymentCleared:  {PlanStateAwaitingDownPayment, PlanStateActivating},
	planActionActivated:           {PlanStateActivating, PlanStateActive},
	planActionFailed:              {PlanStateActivating, PlanStateDraft},
	planActionInGrace:             {PlanStateActive, PlanStateInGrace},
	planActionGraceCleared:        {PlanStateInGrace, PlanStateActive},
	planActionLapsed:              {PlanStateAwaitingDownPayment, PlanStateLapsed},
}

func planStateTransition(state, action string) (string, error) {
	if transition, ok := planSimpleTransitions[action]; ok {
		return planNextState(state, transition.from, transition.to)
	}
	switch action {
	case planActionWithdrawn:
		return planStateOneOf(state, PlanStateWithdrawn, PlanStateDraft, PlanStatePendingApproval)
	case planActionCompleted:
		return planStateOneOf(state, PlanStateCompleted, PlanStateActive, PlanStateInGrace)
	case planActionTerminating:
		return planStateOneOf(state, PlanStateTerminating, PlanStateActive, PlanStateInGrace)
	case planActionTerminationCancelled:
		return planStateOneOf(state, PlanStateActive, PlanStateTerminating)
	case planActionTerminated:
		return planStateOneOf(state, PlanStateTerminated, PlanStateTerminating)
	default:
		return "", planInvalidState()
	}
}

func planStateOneOf(state, next string, allowed ...string) (string, error) {
	if !slices.Contains(allowed, state) {
		return "", planInvalidState()
	}
	return next, nil
}

func planNextState(state, from, to string) (string, error) {
	if state != from {
		return "", planInvalidState()
	}
	return to, nil
}

func planInvalidState() error {
	return domain.NewConflict(domain.ReasonInvalidState, planStatePointer, planReasonInvalidState)
}

func planRevisionConflict() error {
	return domain.NewConflict(domain.ReasonRevisionConflict, planRevisionPointer, "The plan changed.")
}

func planRevisionValidation() error {
	return newPlanValidationError(api.FieldError{Pointer: planRevisionPointer,
		Reason: planReasonField, Detail: planReasonRevision})
}

func planApprovedPayload(plan Plan) PlanApproved {
	return PlanApproved{
		PayloadSchema: domain.VersionOne(SchemaPlanApproved),
		Reference:     plan.Reference, AccountReference: plan.AccountReference,
		RegistrationReference: plan.RegistrationReference,
		TaxpayerReference:     plan.TaxpayerReference, TaxType: plan.TaxType,
		Currency: plan.Currency, Track: plan.Track, Instalments: plan.Instalments,
		Method: plan.Method, Arrears: plan.Arrears, DownPayment: plan.DownPayment,
		TermsSHA256: plan.TermsSHA256, CoveredLiabilities: plan.CoveredLiabilities,
		Schedule: plan.Schedule,
	}
}

func planRejectedPayload(plan Plan) PlanRejected {
	return PlanRejected{
		PayloadSchema: domain.VersionOne(SchemaPlanRejected),
		Reference:     plan.Reference, AccountReference: plan.AccountReference,
		TaxpayerReference: plan.TaxpayerReference, Reason: plan.RejectionReason,
	}
}

func planCompletedPayload(plan Plan) PlanCompleted {
	return PlanCompleted{
		PayloadSchema: domain.VersionOne(SchemaPlanCompleted),
		Reference:     plan.Reference, AccountReference: plan.AccountReference,
		RegistrationReference: plan.RegistrationReference,
		TaxpayerReference:     plan.TaxpayerReference, TaxType: plan.TaxType, Currency: plan.Currency,
	}
}

// planActivatedPayload announces the pinned debts and instalment schedule to
// the ledger when a plan starts activation. A covered liability's down payment
// share has already been paid and is left out of the amount the plan re-books.
func planActivatedPayload(plan Plan, scale int) (*paymentcontract.PlanActivated, error) {
	in := &paymentcontract.PlanActivated{
		PlanReference: plan.Reference, AccountReference: plan.AccountReference,
	}
	*in.Marker() = domain.VersionOne(SchemaPlanActivated)
	for _, cover := range plan.CoveredLiabilities {
		amount, err := planFinancedCoverAmount(plan.Currency, scale, cover)
		if err != nil {
			return nil, err
		}
		in.CoveredLiabilities = append(in.CoveredLiabilities, paymentcontract.LiabilityAmount{
			LiabilityReference: cover.LiabilityReference, Amount: amount,
		})
	}
	for _, item := range plan.Schedule {
		in.Instalments = append(in.Instalments, paymentcontract.Instalment{
			Number: item.Number, DueDate: item.DueDate,
			Capital: item.Capital, Interest: item.Interest,
		})
	}
	return in, nil
}

func planFinancedCoverAmount(currency string, scale int, cover PlanCover) (string, error) {
	amountMinor, err := planMoneyMinor(cover.Amount, scale)
	if err != nil {
		return "", err
	}
	var downMinor int64
	if strings.TrimSpace(cover.DownPayment) != "" {
		if downMinor, err = planMoneyMinor(cover.DownPayment, scale); err != nil {
			return "", err
		}
	}
	if downMinor < 0 || downMinor > amountMinor {
		return "", domain.NewError(domain.CodeInvalid, "plan cover down payment exceeds amount")
	}
	money, err := domain.NewMoney(currency, scale, amountMinor-downMinor)
	if err != nil {
		return "", err
	}
	return money.String(), nil
}

// planApplyActivationAnswer records the ledger's answer on a plan that is
// activating. A plan outside that state is unchanged, so a repeated answer
// cannot move it again.
func planApplyActivationAnswer(plan Plan, answer InstructionAnswer) (Plan, bool, error) {
	if plan.State != PlanStateActivating {
		return plan, false, nil
	}
	if answer.Reference != plan.Reference {
		return plan, false, domain.ErrConflict
	}
	switch answer.Outcome {
	case InstructionStateAnswered:
		if len(answer.InstalmentLiabilityReferences) != len(plan.Schedule) ||
			!planLiabilityReferencesValid(answer.InstalmentLiabilityReferences) {
			return plan, false, domain.ErrMalformedPayload
		}
		plan.State = PlanStateActive
		plan.InstalmentLiabilityReferences = slices.Clone(answer.InstalmentLiabilityReferences)
		plan.RefusalReason = ""
	case InstructionStateRefused:
		reason := strings.TrimSpace(answer.Reason)
		if reason == "" {
			return plan, false, domain.ErrMalformedPayload
		}
		plan.State = PlanStateDraft
		plan.RefusalReason = reason
		plan.ApprovedBySystem = false
		plan.DecidedBy = ""
		plan.RejectionReason = ""
	default:
		return plan, false, domain.ErrMalformedPayload
	}
	plan.Revision++
	return plan, true, nil
}

func planLiabilityReferencesValid(references []string) bool {
	if len(references) == 0 {
		return false
	}
	seen := make(map[string]bool, len(references))
	for _, reference := range references {
		if strings.TrimSpace(reference) == "" || seen[reference] {
			return false
		}
		seen[reference] = true
	}
	return true
}

func planDecisionIssue(req PlanDecisionRequest) error {
	decision := strings.TrimSpace(req.Decision)
	if decision != PlanDecisionApprove && decision != PlanDecisionReject {
		return newPlanValidationError(api.FieldError{Pointer: planDecisionPointer,
			Reason: planReasonField, Detail: planReasonDecision})
	}
	if decision == PlanDecisionReject && strings.TrimSpace(req.Reason) == "" {
		return newPlanValidationError(api.FieldError{Pointer: planReasonPointer,
			Reason: planReasonRequired, Detail: planReasonReasonRequired})
	}
	return nil
}
