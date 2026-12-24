package registration

import (
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Reason-coded suspension catalogue codes for the reference pack and the
// machine-checkable validation reasons returned for suspended expiry rules.
const (
	SuspensionReasonStudyLeave   = "study_leave"
	SuspensionReasonSeasonalHalt = "seasonal_halt"

	SuspensionValidationDurationExceeded     = "duration_exceeded"
	SuspensionValidationEvidenceRequired     = "evidence_required"
	SuspensionValidationReasonUnknown        = "unknown_reason"
	SuspensionValidationEndDateNotAfterStart = "not_after_start"
	SuspensionValidationExtensionNotLater    = "not_extended"

	SuspensionDestinationCaseOfficer = "case_officer"
	SuspensionTaskActionExpiryReview = "suspension_expiry_review"

	SuspensionExpiryNoticeOwnerWarning  = "owner_warning"
	SuspensionExpiryNoticeOfficerReview = "case_officer_review"

	ActionTypeSuspensionExtended       = "type_suspension_extended"
	ActionTypeSuspensionReviewFlagged  = "type_suspension_review_flagged"
	ActionTypeSuspensionReferred       = "type_suspension_referred"
	suspensionReferralDefaultReason    = "officer_referral"
	defaultSuspensionExpiryWarningDays = 30
	suspensionExpiryWarningReason      = "suspension_expiry_warning"
	suspensionExpiryReviewReason       = "suspension_expiry_review"
	suspensionEvidencePointer          = "/evidence_references"
	suspensionTermsOnlyDetail          = "applies only to a suspension proposal"
)

// suspensionToday returns the calendar day for now in the pack's timezone.
// Every suspension expiry date calculation and day-level comparison in this
// package goes through these day helpers so timezone ambiguity is confined to
// one place.
func suspensionToday(now time.Time, packs ...*countrypack.Pack) string {
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	return localDay(pack, now)
}

func addSuspensionDays(day string, days int) (string, error) {
	parsed, err := parseDay(day)
	if err != nil {
		return "", err
	}
	return parsed.AddDate(0, 0, days).Format(isoDateLayout), nil
}

func addSuspensionMonths(day string, months int) (string, error) {
	parsed, err := parseDay(day)
	if err != nil {
		return "", err
	}
	return parsed.AddDate(0, months, 0).Format(isoDateLayout), nil
}

func compareSuspensionDays(left, right string) (int, error) {
	l, err := parseDay(left)
	if err != nil {
		return 0, err
	}
	r, err := parseDay(right)
	if err != nil {
		return 0, err
	}
	switch {
	case l.Before(r):
		return -1, nil
	case l.After(r):
		return 1, nil
	default:
		return 0, nil
	}
}

// validateSuspensionDurationForReason appends an issue when endDay falls
// outside the reason's inclusive maximum duration from startDay. The boundary
// exactly at the limit is accepted and anything beyond it is refused.
func validateSuspensionDurationForReason(reason countrypack.SuspensionReason, startDay, endDay string,
	issues *issueList) {
	if !validDay(startDay) {
		issues.add("/start_date", reasonInvalidFormat, detailInvalidDate)
		return
	}
	if endDay == "" {
		issues.add(suspensionEndDatePointer, reasonMissing, "end date is required")
		return
	}
	if !validDay(endDay) {
		issues.add(suspensionEndDatePointer, reasonInvalidFormat, detailInvalidDate)
		return
	}
	cmp, err := compareSuspensionDays(endDay, startDay)
	if err != nil || cmp <= 0 {
		issues.add(suspensionEndDatePointer, SuspensionValidationEndDateNotAfterStart, "end date must be after start date")
		return
	}
	maxEnd, err := addSuspensionMonths(startDay, reason.MaxMonths)
	if err != nil {
		issues.add(suspensionEndDatePointer, SuspensionValidationDurationExceeded, "end date exceeds reason maximum duration")
		return
	}
	cmp, err = compareSuspensionDays(endDay, maxEnd)
	if err != nil || cmp > 0 {
		issues.add(suspensionEndDatePointer, SuspensionValidationDurationExceeded, "end date exceeds reason maximum duration")
	}
}

func validateSuspensionEndDateReason(pack *countrypack.Pack, reasonCode, startDay, endDay string,
	issues *issueList) {
	if reasonCode == "" {
		issues.add(suspensionReasonCodePointer, reasonMissing, "reason code is required")
		return
	}
	reason, ok := pack.SuspensionReason(reasonCode)
	if !ok {
		issues.add(suspensionReasonCodePointer, SuspensionValidationReasonUnknown, suspensionReasonNotConfigured)
		return
	}
	validateSuspensionDurationForReason(reason, startDay, endDay, issues)
}

// ValidateSuspensionEndDate validates a reason-coded suspension start and end
// day against the pack's reason duration ceiling. It returns a
// *party.ValidationError with a stable machine-checkable reason.
func ValidateSuspensionEndDate(pack *countrypack.Pack, reasonCode, startDay, endDay string) error {
	issues := issueList{}
	validateSuspensionEndDateReason(pack, reasonCode, startDay, endDay, &issues)
	if len(issues) > 0 {
		return validationError(issues)
	}
	return nil
}

func validateSuspensionExtension(pack *countrypack.Pack, reasonCode, startDay, currentEndDay, newEndDay string,
	evidence []string, issues *issueList) {
	if !validDay(startDay) {
		startDay = ""
	}
	if reasonCode == "" {
		issues.add(suspensionReasonCodePointer, reasonMissing, "suspension has no reason code")
		if newEndDay == "" {
			issues.add(suspensionEndDatePointer, reasonMissing, "end date is required")
		}
		return
	}
	reason, ok := pack.SuspensionReason(reasonCode)
	if !ok {
		issues.add(suspensionReasonCodePointer, SuspensionValidationReasonUnknown, suspensionReasonNotConfigured)
		return
	}
	validateSuspensionDurationForReason(reason, startDay, newEndDay, issues)
	if validDay(currentEndDay) && validDay(newEndDay) {
		if cmp, err := compareSuspensionDays(newEndDay, currentEndDay); err == nil && cmp <= 0 {
			issues.add(suspensionEndDatePointer, SuspensionValidationExtensionNotLater,
				"extension end date must be after the current end date")
		}
	}
	if len(normalizeEvidenceReferences(evidence)) == 0 {
		issues.add(suspensionEvidencePointer, SuspensionValidationEvidenceRequired,
			"fresh evidence is required for an extension")
	}
}

// ValidateSuspensionExtension validates an extension request against the
// reason's duration ceiling, the current end day and the reason's evidence
// requirement. It returns a *party.ValidationError with stable reasons.
func ValidateSuspensionExtension(pack *countrypack.Pack, reasonCode, startDay, currentEndDay, newEndDay string,
	evidence []string) error {
	issues := issueList{}
	validateSuspensionExtension(pack, reasonCode, startDay, currentEndDay, newEndDay, evidence, &issues)
	if len(issues) > 0 {
		return validationError(issues)
	}
	return nil
}

// suspensionTerms are the optional reason code, end date and evidence a
// suspension proposal carries into its pending case.
type suspensionTerms struct {
	ReasonCode         string
	EndDate            string
	EvidenceReferences []string
}

// parseSuspensionTerms validates the reason-coded terms of a status proposal.
// They apply only to a suspension. A time-bound suspension needs a configured
// reason code and an end date within that reason's ceiling from its start;
// omitting both keeps the unbounded reason-only suspension.
func parseSuspensionTerms(req TypeStatusProposalRequest, proposed, startDay string,
	pack *countrypack.Pack) (suspensionTerms, error) {
	issues := issueList{}
	terms := suspensionTerms{
		ReasonCode:         trimmedOptional(req.ReasonCode),
		EndDate:            trimmedOptional(req.EndDate),
		EvidenceReferences: normalizeEvidenceReferences(req.EvidenceReferences),
	}
	switch {
	case proposed != TypeStatusProposalSuspended:
		if req.ReasonCode != nil {
			issues.add(suspensionReasonCodePointer, reasonNotAllowed, suspensionTermsOnlyDetail)
		}
		if req.EndDate != nil {
			issues.add(suspensionEndDatePointer, reasonNotAllowed, suspensionTermsOnlyDetail)
		}
		if len(req.EvidenceReferences) > 0 {
			issues.add(suspensionEvidencePointer, reasonNotAllowed, suspensionTermsOnlyDetail)
		}
	case terms.ReasonCode != "":
		validateSuspensionEndDateReason(pack, terms.ReasonCode, startDay, terms.EndDate, &issues)
	case terms.EndDate != "":
		issues.add(suspensionReasonCodePointer, reasonMissing, "reason code is required for a time-bound suspension")
	}
	if len(issues) > 0 {
		return suspensionTerms{}, validationError(issues)
	}
	if len(terms.EvidenceReferences) == 0 {
		terms.EvidenceReferences = nil
	}
	return terms, nil
}

func trimmedOptional(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

func parseSuspensionExtensionRequest(req SuspensionExtensionRequest, c SuspensionCase,
	pack *countrypack.Pack) (endDate string, evidence []string, reason string, err error) {
	issues := issueList{}
	if req.EndDate != nil {
		endDate = strings.TrimSpace(*req.EndDate)
	}
	evidence = normalizeEvidenceReferences(req.EvidenceReferences)
	reason = strings.TrimSpace(parseOptionalReason(req.Reason, &issues))
	startDay := c.StartDate
	if !validDay(startDay) && c.ExecutedAt != nil {
		startDay = suspensionToday(*c.ExecutedAt, pack)
	}
	validateSuspensionExtension(pack, c.ReasonCode, startDay, c.EndDate, endDate, evidence, &issues)
	if len(evidence) > 0 && !hasFreshEvidence(evidence, c.EvidenceReferences) {
		issues.add(suspensionEvidencePointer, SuspensionValidationEvidenceRequired,
			"extension evidence must include a fresh reference")
	}
	if len(issues) > 0 {
		return "", nil, "", validationError(issues)
	}
	return endDate, evidence, reason, nil
}

func hasFreshEvidence(submitted, existing []string) bool {
	known := make(map[string]struct{}, len(existing))
	for _, reference := range normalizeEvidenceReferences(existing) {
		known[reference] = struct{}{}
	}
	for _, reference := range submitted {
		if _, ok := known[reference]; !ok {
			return true
		}
	}
	return false
}
