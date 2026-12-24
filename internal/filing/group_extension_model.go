package filing

import (
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Group extension request constants introduced by F5k.
const (
	RequestKindGroupExtension      = "group_extension"
	RequestSubjectGroupExtension   = "group_extension"
	GroupEligibilityEligible       = "eligible"
	GroupEligibilityIneligible     = "ineligible"
	GroupReasonNoObligation        = "no_obligation"
	GroupReasonAlreadyFiled        = "already_filed"
	GroupReasonCancelled           = "cancelled"
	GroupReasonExtensionLimit      = "extension_limit_reached"
	GroupReasonOutsideScope        = "outside_scope"
	groupExtensionPointerMembers   = "/members"
	groupExtensionPointerReturnTyp = "/return_type"
	groupExtensionPointerPeriod    = "/period_start"
	groupExtensionPointerNewDue    = "/new_due_date"
)

// GroupExtensionRequestInput is the body of POST /api/v1/group-extension-requests.
type GroupExtensionRequestInput struct {
	ReturnType  string                      `json:"return_type"`
	PeriodStart string                      `json:"period_start"`
	Period      string                      `json:"period,omitempty"`
	NewDueDate  string                      `json:"new_due_date"`
	Reason      string                      `json:"reason"`
	Members     []GroupExtensionMemberInput `json:"members"`
}

// GroupExtensionMemberInput is one TIN in a group extension proposal.
type GroupExtensionMemberInput struct {
	Tin string `json:"tin"`
}

// GroupExtensionPayload is the stored payload of a group extension request.
type GroupExtensionPayload struct {
	ReturnType  string `json:"return_type"`
	PeriodStart string `json:"period_start"`
	NewDueDate  string `json:"new_due_date"`
}

// GroupExtensionMemberView is the served shape of one member's proposal
// eligibility.
type GroupExtensionMemberView struct {
	Tin             string `json:"tin"`
	Obligation      string `json:"obligation"`
	Eligibility     string `json:"eligibility"`
	Reason          string `json:"reason"`
	PreviousDueDate string `json:"previous_due_date"`
	NewDueDate      string `json:"new_due_date"`
}

// GroupExtensionMemberRow is one stored group_extension_member row.
type GroupExtensionMemberRow struct {
	Tin             string
	Obligation      string
	Eligibility     string
	Reason          string
	PreviousDueDate string
	NewDueDate      string
}

type normalizedGroupExtension struct {
	returnType  string
	periodStart string
	newDueDate  string
	reason      string
	members     []string
}

func validateGroupExtensionInput(in GroupExtensionRequestInput,
	pack *countrypack.Pack,
) (normalizedGroupExtension, error) {
	var issues []RequestIssue
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		issues = append(issues, RequestIssue{
			Pointer: requestPointerReason, Reason: reasonFieldReasonRequired,
			Detail: "a reason is required to request a group extension",
		})
	} else if len(reason) > requestReasonMaxLength {
		issues = append(issues, RequestIssue{
			Pointer: requestPointerReason, Reason: reasonTooLong,
			Detail: detailReasonTooLong,
		})
	}
	returnType := strings.TrimSpace(in.ReturnType)
	if returnType == "" {
		issues = append(issues, RequestIssue{
			Pointer: groupExtensionPointerReturnTyp, Reason: reasonFieldRequired,
			Detail: "a return type is required",
		})
	} else if _, found := pack.ReturnType(returnType); !found {
		issues = append(issues, RequestIssue{
			Pointer: groupExtensionPointerReturnTyp, Reason: "unknown_code",
			Detail: "return_type must be a configured return type",
		})
	}
	periodStart, periodIssue := groupExtensionPeriod(in.PeriodStart, in.Period)
	if periodIssue != nil {
		issues = append(issues, *periodIssue)
	}
	newDue := strings.TrimSpace(in.NewDueDate)
	if newDue == "" {
		issues = append(issues, RequestIssue{
			Pointer: groupExtensionPointerNewDue, Reason: reasonFieldRequired,
			Detail: "a new due date is required",
		})
	} else if _, err := parseStatutoryDay(newDue); err != nil {
		issues = append(issues, RequestIssue{
			Pointer: groupExtensionPointerNewDue, Reason: reasonObligationInvalidFormat,
			Detail: "new_due_date must be a date in YYYY-MM-DD form",
		})
	}
	members, memberIssues := validateGroupExtensionMembers(in.Members, pack)
	issues = append(issues, memberIssues...)
	if len(issues) > 0 {
		return normalizedGroupExtension{}, &RequestValidationError{Issues: issues}
	}
	return normalizedGroupExtension{
		returnType: returnType, periodStart: periodStart,
		newDueDate: newDue, reason: reason, members: members,
	}, nil
}

func groupExtensionPeriod(periodStart, period string) (string, *RequestIssue) {
	canonical := strings.TrimSpace(periodStart)
	alias := strings.TrimSpace(period)
	if canonical == "" {
		canonical = alias
	} else if alias != "" && alias != canonical {
		return "", &RequestIssue{
			Pointer: "/period", Reason: "mismatch",
			Detail: "period must match period_start",
		}
	}
	if canonical == "" {
		return "", &RequestIssue{
			Pointer: groupExtensionPointerPeriod, Reason: reasonFieldRequired,
			Detail: "a period start is required",
		}
	}
	if _, err := parseStatutoryDay(canonical); err != nil {
		return "", &RequestIssue{
			Pointer: groupExtensionPointerPeriod, Reason: reasonObligationInvalidFormat,
			Detail: "period_start must be a date in YYYY-MM-DD form",
		}
	}
	return canonical, nil
}

func validateGroupExtensionMembers(in []GroupExtensionMemberInput,
	pack *countrypack.Pack,
) ([]string, []RequestIssue) {
	if len(in) == 0 {
		return nil, []RequestIssue{{
			Pointer: groupExtensionPointerMembers, Reason: "member_list_empty",
			Detail: "at least one member TIN is required",
		}}
	}
	limit := pack.Filing.Extensions.GroupMaxMembers
	if limit > 0 && len(in) > limit {
		return nil, []RequestIssue{{
			Pointer: groupExtensionPointerMembers, Reason: "member_list_too_large",
			Detail: fmt.Sprintf("at most %d member TINs may be proposed in one group extension", limit),
		}}
	}
	tins := make([]string, 0, len(in))
	seen := make(map[string]int, len(in))
	var issues []RequestIssue
	for index, member := range in {
		tin := strings.TrimSpace(member.Tin)
		pointer := fmt.Sprintf("/members/%d/tin", index)
		if tin == "" {
			issues = append(issues, RequestIssue{
				Pointer: pointer, Reason: reasonFieldRequired,
				Detail: "a TIN is required for every member",
			})
			tins = append(tins, tin)
			continue
		}
		if !pack.TINRule().ValidTIN(tin) {
			issues = append(issues, RequestIssue{
				Pointer: pointer, Reason: "invalid_tin",
				Detail: "member TIN does not satisfy the pack format",
			})
		}
		if first, duplicate := seen[tin]; duplicate {
			issues = append(issues, RequestIssue{
				Pointer: pointer, Reason: "mismatch",
				Detail: fmt.Sprintf("duplicate TIN also listed at /members/%d/tin", first),
			})
		} else {
			seen[tin] = index
		}
		tins = append(tins, tin)
	}
	return tins, issues
}
