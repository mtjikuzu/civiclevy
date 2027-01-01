package payments

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Border check actions recorded in Payments history.
const (
	touristClaimAtBorderAction           = "tourist_claim_at_border"
	touristClaimExitCheckedAction        = "tourist_claim_exit_checked"
	touristClaimInspectionRecordedAction = "tourist_claim_inspection_recorded"
	touristClaimExpiredAction            = "tourist_claim_expired"
	borderCheckPurpose                   = "border_check"
)

// Inspection decisions recorded by a customs officer.
const (
	InspectionDecisionPassed   = "passed"
	InspectionDecisionRejected = "rejected"
)

const (
	verificationCodePointer     = "/verification_code"
	residencyRulePointer        = "/residency_rule"
	departurePointer            = "/departure"
	borderStatePointer          = "/state"
	inspectionDecisionPointer   = "/decision"
	inspectionReasonPointer     = "/reason"
	reasonVerificationCodeError = "verification_code_invalid"
	fieldReasonMissing          = "missing"
	fieldReasonInvalid          = "invalid"
	maxInspectionReasonRunes    = 500
)

// TouristExitCheckRequest opens a border check for a tourist claim.
type TouristExitCheckRequest struct {
	VerificationCode string `json:"verification_code"`
	ResidencyRule    string `json:"residency_rule"`
}

// TouristInspectionRequest records the inspection outcome of a claim at the border.
type TouristInspectionRequest struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

type borderValidationError struct {
	Issues []api.FieldError
}

func (e *borderValidationError) Error() string {
	return "border validation failed"
}

func newBorderValidationError(issues ...api.FieldError) error {
	if len(issues) == 0 {
		return nil
	}
	return &borderValidationError{Issues: issues}
}

func verificationCodeFieldError() api.FieldError {
	return api.FieldError{Pointer: verificationCodePointer, Reason: reasonVerificationCodeError,
		Detail: "Supply the claim's verification code."}
}

func normalizeExitCheckRequest(req TouristExitCheckRequest) (TouristExitCheckRequest, []api.FieldError) {
	req.VerificationCode = strings.TrimSpace(req.VerificationCode)
	req.ResidencyRule = strings.TrimSpace(req.ResidencyRule)
	var issues []api.FieldError
	if req.VerificationCode == "" {
		issues = append(issues, verificationCodeFieldError())
	}
	if req.ResidencyRule == "" {
		issues = append(issues, api.FieldError{Pointer: residencyRulePointer, Reason: fieldReasonMissing,
			Detail: "Supply the traveller's residency rule."})
	}
	return req, issues
}

type inspectionInput struct {
	Decision string
	Reason   string
}

func normalizeInspectionRequest(req TouristInspectionRequest) (inspectionInput, []api.FieldError) {
	decision := strings.TrimSpace(req.Decision)
	reason := strings.TrimSpace(req.Reason)
	var issues []api.FieldError
	switch decision {
	case InspectionDecisionPassed:
		if reason != "" {
			issues = append(issues, api.FieldError{Pointer: inspectionReasonPointer, Reason: fieldReasonInvalid,
				Detail: "Omit the reason when the inspection passes."})
		}
	case InspectionDecisionRejected:
		if issue := inspectionReasonIssue(reason); issue != nil {
			issues = append(issues, *issue)
		}
	default:
		issues = append(issues, api.FieldError{Pointer: inspectionDecisionPointer, Reason: fieldReasonInvalid,
			Detail: "Choose passed or rejected."})
	}
	return inspectionInput{Decision: decision, Reason: reason}, issues
}

func inspectionReasonIssue(reason string) *api.FieldError {
	if reason == "" {
		return &api.FieldError{Pointer: inspectionReasonPointer, Reason: fieldReasonMissing,
			Detail: "Supply a reason for the rejected inspection."}
	}
	tooLong := utf8.RuneCountInString(reason) > maxInspectionReasonRunes
	if tooLong || strings.IndexFunc(reason, isControlRune) >= 0 {
		return &api.FieldError{Pointer: inspectionReasonPointer, Reason: fieldReasonInvalid,
			Detail: "Use a plain reason without control characters."}
	}
	return nil
}

func isControlRune(r rune) bool {
	return r < 0x20 || r == 0x7f
}

func residencyRuleAllowed(rule string, kinds []string) bool {
	return slices.Contains(kinds, strings.TrimSpace(rule))
}

func exitWithinWindow(purchaseDay, departureDay string, windowDays int) bool {
	purchase, err := time.Parse(time.DateOnly, purchaseDay)
	if err != nil {
		return false
	}
	departure, err := time.Parse(time.DateOnly, departureDay)
	if err != nil || departure.Before(purchase) {
		return false
	}
	return int(departure.Sub(purchase)/(24*time.Hour)) <= windowDays
}

type exitCheckFacts struct {
	TotalSpendMinor      int64
	InspectionValueMinor int64
	EarliestInvoiceDay   string
	DepartureDay         string
	WindowDays           int
	ResidencyRule        string
	ResidencyRuleKinds   []string
}

type exitDecision struct {
	State    string
	Reason   string
	Conflict domain.Code
}

func decideExitCheck(facts exitCheckFacts) exitDecision {
	if !exitWithinWindow(facts.EarliestInvoiceDay, facts.DepartureDay, facts.WindowDays) {
		return exitDecision{State: TouristClaimStateRejectedBorder,
			Reason: string(domain.ReasonDepartureOutsideWindow), Conflict: domain.ReasonDepartureOutsideWindow}
	}
	if !residencyRuleAllowed(facts.ResidencyRule, facts.ResidencyRuleKinds) {
		return exitDecision{State: TouristClaimStateRejectedBorder,
			Reason: string(domain.ReasonResidencyRuleFailed), Conflict: domain.ReasonResidencyRuleFailed}
	}
	if facts.TotalSpendMinor < facts.InspectionValueMinor {
		return exitDecision{State: TouristClaimStateExitValidated}
	}
	return exitDecision{State: TouristClaimStateInspectionRequired}
}

func (d exitDecision) refusal() error {
	switch d.Conflict {
	case domain.ReasonDepartureOutsideWindow:
		return domain.NewConflict(d.Conflict, departurePointer, "The purchase falls outside the pack's exit window.")
	case domain.ReasonResidencyRuleFailed:
		return domain.NewConflict(d.Conflict, residencyRulePointer, "The traveller does not meet the pack's residency rule.")
	default:
		return nil
	}
}

var touristClaimMoves = map[string][]string{
	TouristClaimStateIssued: {TouristClaimStateAtBorder, TouristClaimStateExpired},
	TouristClaimStateAtBorder: {
		TouristClaimStateExitValidated, TouristClaimStateInspectionRequired,
		TouristClaimStateRejectedBorder, TouristClaimStateExpired,
	},
	TouristClaimStateInspectionRequired: {TouristClaimStateExitValidated, TouristClaimStateRejectedBorder, TouristClaimStateExpired},
	TouristClaimStateExitValidated:      {TouristClaimStatePayoutQueued, TouristClaimStatePaid},
	TouristClaimStatePayoutQueued:       {TouristClaimStatePaid, TouristClaimStateExitValidated},
	TouristClaimStatePaid:               {TouristClaimStateExitValidated},
}

func touristClaimCanMove(from, to string) bool {
	return slices.Contains(touristClaimMoves[from], to)
}

// exitWindowCutoff returns the first purchase day that is already past the
// pack's exit window on the statutory day of now.
func exitWindowCutoff(pack *countrypack.Pack, now time.Time) string {
	window := 0
	if pack != nil {
		window = pack.Payments.TouristRefunds.ExitWindowDays
	}
	return countrypack.StatutoryDayPlus(pack, now, -window)
}
