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
	PlansPath          = "/api/v1/taxpayer-accounts/{account}/plans"
	PlanPath           = "/api/v1/plans/{plan}"
	PlanSubmissionPath = "/api/v1/plans/{plan}/submission"
	PlanDecisionPath   = "/api/v1/plans/{plan}/decision"
	PlanWithdrawalPath = "/api/v1/plans/{plan}/withdrawal"
)

// Plan lifecycle states, decisions and event identifiers.
const (
	PlanStateDraft           = "draft"
	PlanStatePendingApproval = "pending_approval"
	PlanStateApproved        = "approved"
	PlanStateRejected        = "rejected"
	PlanStateWithdrawn       = "withdrawn"

	PlanDecisionApprove = "approve"
	PlanDecisionReject  = "reject"

	PlanApprovedAction = "plan_approved"
	PlanApprovedType   = paymentcontract.TypePrefix + PlanApprovedAction
	SchemaPlanApproved = "PlanApproved"
	PlanRejectedAction = "plan_rejected"
	PlanRejectedType   = paymentcontract.TypePrefix + PlanRejectedAction
	SchemaPlanRejected = "PlanRejected"

	planApprovalKind    = "plan"
	planTargetKind      = planApprovalKind
	planPurpose         = "plan_request"
	planReferencePrefix = "plan-"
)

// JSON Pointers, validation reasons and history actions used by plan requests.
const (
	planAcceptedTermsPointer = "/accepted_terms"
	planDecisionPointer      = "/decision"
	planReasonPointer        = "/reason"
	planRevisionPointer      = "/revision"
	planStatePointer         = "/state"
	planMakerPointer         = "/maker"
	planRolesPointer         = "/roles"
	planApprovalPointer      = "/approval"
	planReadReason           = "plan_detail"
	planReasonTermsRequired  = "terms_not_accepted"
	planReasonField          = "invalid"
	planReasonRequired       = "reason_required"
	planReasonInvalidState   = "The plan is not in a state that accepts this action."
	planReasonMakerApprover  = "The maker cannot decide this plan."
	planReasonReasonRequired = "Supply a reason for the rejection."
	planReasonRevision       = "Supply a non-negative revision."
	planReasonDecision       = "Choose approve or reject."

	planActionRequested = "plan_requested"
	planActionSubmitted = "plan_submitted"
	planActionApproved  = "plan_approved"
	planActionRejected  = "plan_rejected"
	planActionWithdrawn = "plan_withdrawn"
	planActionVoted     = "plan_review_voted"
)

// Plan history field names.
const (
	planFieldState           = "state"
	planFieldRevision        = "revision"
	planFieldDecidedBy       = "decided_by"
	planFieldApprovedSystem  = "approved_by_system"
	planFieldRejectionReason = "rejection_reason"
	planFieldApproval        = "approval"
	planFieldTermsSHA256     = "terms_sha256"
	planFieldAcceptance      = "acceptance"
	planFieldCover           = "cover"
	planFieldSchedule        = "schedule"
)

// PlanRequest asks to save a plan simulation as a draft request.
type PlanRequest struct {
	Track         string `json:"track"`
	Instalments   int    `json:"instalments"`
	Method        string `json:"method"`
	DownPayment   string `json:"down_payment"`
	AcceptedTerms bool   `json:"accepted_terms"`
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
	Reference             string             `json:"reference"`
	AccountReference      string             `json:"account_reference"`
	RegistrationReference string             `json:"registration_reference"`
	TaxpayerReference     string             `json:"taxpayer_reference"`
	TaxType               string             `json:"tax_type"`
	Currency              string             `json:"currency"`
	Track                 string             `json:"track"`
	Instalments           int                `json:"instalments"`
	Method                string             `json:"method"`
	Arrears               string             `json:"arrears"`
	DownPayment           string             `json:"down_payment"`
	NotYetDue             string             `json:"not_yet_due"`
	AcceptedTerms         bool               `json:"accepted_terms"`
	TermsSHA256           string             `json:"terms_sha256"`
	State                 string             `json:"state"`
	Maker                 domain.PrincipalID `json:"maker"`
	ApprovedBySystem      bool               `json:"approved_by_system"`
	DecidedBy             domain.PrincipalID `json:"decided_by,omitempty"`
	RejectionReason       string             `json:"rejection_reason,omitempty"`
	CoveredLiabilities    []PlanCover        `json:"covered_liabilities"`
	Schedule              []PlanInstalment   `json:"schedule"`
	Revision              int                `json:"revision"`
	CreatedAt             time.Time          `json:"created_at"`
	UpdatedAt             time.Time          `json:"updated_at"`
}

// PlanCover is one pinned covered liability with its share of the down payment.
type PlanCover struct {
	LiabilityReference string            `json:"liability_reference"`
	DueDate            string            `json:"due_date"`
	Amount             string            `json:"amount"`
	DownPayment        string            `json:"down_payment"`
	OpenByComponent    map[string]string `json:"open_by_component"`
}

// PlanInstalment is one pinned instalment of a saved schedule.
type PlanInstalment struct {
	Number   int    `json:"number"`
	DueDate  string `json:"due_date"`
	Capital  string `json:"capital"`
	Interest string `json:"interest"`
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

// validatePlanRequest checks the accepted terms and the simulation fields.
func validatePlanRequest(pack *countrypack.Pack, req PlanRequest) (planSimulationInput, error) {
	input, simErr := validatePlanSimulation(pack, PlanSimulationRequest{
		Track: req.Track, Instalments: req.Instalments, Method: req.Method, DownPayment: req.DownPayment,
	})
	var issues []api.FieldError
	if !req.AcceptedTerms {
		issues = append(issues, api.FieldError{Pointer: planAcceptedTermsPointer,
			Reason: planReasonTermsRequired, Detail: "Accept the plan terms shown before requesting a plan."})
	}
	if simErr != nil {
		var validation *planValidationError
		if !errors.As(simErr, &validation) {
			return planSimulationInput{}, simErr
		}
		issues = append(issues, validation.Issues...)
	}
	if len(issues) > 0 {
		return planSimulationInput{}, newPlanValidationError(issues...)
	}
	return input, nil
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

func planStateTransition(state, action string) (string, error) {
	switch action {
	case planActionSubmitted:
		if state != PlanStateDraft {
			return "", planInvalidState()
		}
		return PlanStatePendingApproval, nil
	case planActionWithdrawn:
		if state != PlanStateDraft && state != PlanStatePendingApproval {
			return "", planInvalidState()
		}
		return PlanStateWithdrawn, nil
	case planActionApproved, planActionRejected:
		if state != PlanStatePendingApproval {
			return "", planInvalidState()
		}
		if action == planActionRejected {
			return PlanStateRejected, nil
		}
		return PlanStateApproved, nil
	default:
		return "", planInvalidState()
	}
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
