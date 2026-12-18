package registration

import (
	"crypto/rand"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

// Deregistration and death grounds verified before a terminal closure.
const (
	GroundDeath       = "death"
	GroundLiquidation = "liquidation"
	GroundClosure     = "closure"
)

// Confirmation sources for a deregistration ground.
const (
	VerificationSourceRegister    = "local_register_check"
	VerificationSourceDocumentary = "documentary_evidence"
)

// Verification outcomes recorded for a deregistration ground.
const (
	VerificationOutcomeConfirmed           = "confirmed"
	VerificationOutcomePending             = "pending"
	VerificationOutcomeRejected            = "rejected"
	VerificationOutcomeBlockedMissingProof = "blocked_missing_proof"
)

// Checklist item codes for mandatory documentary evidence.
const (
	ProofDeathCertificate      = "death_certificate"
	ProofLiquidatorCertificate = "liquidator_certificate"
	ProofClosureEvidence       = "closure_evidence"
)

const (
	groundVerificationPrefix = "groundverify-"
	verificationReasonLimit  = 500
	verificationTokenLimit   = 160
)

// Verification sentinel errors. MissingProofError also unwraps to
// domain.ErrConflict so transport layers map it to a conflict problem.
var (
	ErrDeregistrationProofMissing         = errors.New("deregistration proof missing")
	ErrDeregistrationVerificationPending  = errors.New("deregistration verification pending")
	ErrDeregistrationVerificationRejected = errors.New("deregistration verification rejected")
)

// ProofRequirement is one mandatory documentary evidence item for a ground.
type ProofRequirement struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// MissingProofError reports that a terminal deregistration case cannot proceed
// because mandatory documentary proof is absent and no register confirmation
// exists.
type MissingProofError struct {
	CaseReference string   `json:"case_reference"`
	Ground        string   `json:"ground"`
	MissingProofs []string `json:"missing_proofs"`
}

// Error implements the error interface.
func (e *MissingProofError) Error() string {
	if len(e.MissingProofs) == 0 {
		return "deregistration blocked: mandatory proof is missing"
	}
	return "deregistration blocked: missing mandatory proof: " + strings.Join(e.MissingProofs, ", ")
}

// Unwrap exposes both the domain conflict code and the missing-proof sentinel.
func (e *MissingProofError) Unwrap() []error {
	return []error{domain.ErrConflict, ErrDeregistrationProofMissing}
}

// Is matches another MissingProofError and the missing-proof sentinel.
func (e *MissingProofError) Is(target error) bool {
	if target == ErrDeregistrationProofMissing {
		return true
	}
	_, ok := target.(*MissingProofError)
	return ok
}

// VerificationOutcomeError reports a pending or rejected ground verification
// that blocks the terminal transition.
type VerificationOutcomeError struct {
	CaseReference string `json:"case_reference"`
	Outcome       string `json:"outcome"`
}

// Error implements the error interface.
func (e *VerificationOutcomeError) Error() string {
	return "deregistration ground verification is " + e.Outcome
}

// Unwrap exposes the domain conflict code and the outcome sentinel.
func (e *VerificationOutcomeError) Unwrap() []error {
	cause := ErrDeregistrationVerificationRejected
	if e.Outcome == VerificationOutcomePending {
		cause = ErrDeregistrationVerificationPending
	}
	return []error{domain.ErrConflict, cause}
}

// DeregistrationGroundVerification is one recorded verification of the grounds
// for a terminal deregistration or death case.
type DeregistrationGroundVerification struct {
	Reference           string             `json:"reference"`
	CaseReference       string             `json:"case_reference"`
	Taxpayer            string             `json:"taxpayer"`
	TIN                 string             `json:"tin"`
	Ground              string             `json:"ground"`
	Source              string             `json:"source"`
	Outcome             string             `json:"outcome"`
	EvidenceItems       []string           `json:"evidence_items,omitempty"`
	EvidenceReferences  []string           `json:"evidence_references,omitempty"`
	MissingProofs       []string           `json:"missing_proofs,omitempty"`
	MissingProofDetails []ProofRequirement `json:"missing_proof_details,omitempty"`
	RegisterReference   string             `json:"register_reference,omitempty"`
	RegisterConfirmed   *bool              `json:"register_confirmed,omitempty"`
	EventDate           string             `json:"event_date,omitempty"`
	ExecutorReference   string             `json:"executor_reference,omitempty"`
	Reason              string             `json:"reason,omitempty"`
	VerifiedBy          string             `json:"verified_by"`
	CreatedAt           time.Time          `json:"created_at"`
	UpdatedAt           time.Time          `json:"updated_at"`
}

// DeregistrationVerificationRequest carries the confirmation source, evidence
// and terminal event metadata to verify against a deregistration case.
type DeregistrationVerificationRequest struct {
	Revision           *int     `json:"revision,omitempty"`
	Ground             *string  `json:"ground,omitempty"`
	Source             *string  `json:"source,omitempty"`
	EvidenceItems      []string `json:"evidence_items,omitempty"`
	EvidenceReferences []string `json:"evidence_references,omitempty"`
	RegisterReference  *string  `json:"register_reference,omitempty"`
	RegisterConfirmed  *bool    `json:"register_confirmed,omitempty"`
	Rejected           *bool    `json:"rejected,omitempty"`
	EventDate          *string  `json:"event_date,omitempty"`
	ExecutorReference  *string  `json:"executor_reference,omitempty"`
	Reason             *string  `json:"reason,omitempty"`
}

// checklistForGround returns the mandatory documentary evidence checklist for
// each supported terminal ground in deterministic order.
func checklistForGround(ground string) []ProofRequirement {
	switch ground {
	case GroundDeath:
		return []ProofRequirement{{Code: ProofDeathCertificate, Name: "death certificate"}}
	case GroundLiquidation:
		return []ProofRequirement{{Code: ProofLiquidatorCertificate, Name: "liquidator certificate"}}
	case GroundClosure:
		return []ProofRequirement{{Code: ProofClosureEvidence, Name: "closure evidence"}}
	default:
		return nil
	}
}

// RequiredProofsForGround returns a copy of the mandatory documentary evidence
// checklist for ground. Unknown grounds return an empty list.
func RequiredProofsForGround(ground string) []ProofRequirement {
	return append([]ProofRequirement(nil), checklistForGround(ground)...)
}

func missingProofDetails(codes []string) []ProofRequirement {
	if len(codes) == 0 {
		return nil
	}
	labels := make(map[string]string)
	for _, ground := range []string{GroundDeath, GroundLiquidation, GroundClosure} {
		for _, item := range checklistForGround(ground) {
			labels[item.Code] = item.Name
		}
	}
	out := make([]ProofRequirement, 0, len(codes))
	for _, code := range codes {
		name := labels[code]
		if name == "" {
			name = code
		}
		out = append(out, ProofRequirement{Code: code, Name: name})
	}
	return out
}

func proofDisplayName(code string) string {
	details := missingProofDetails([]string{code})
	if len(details) == 0 {
		return code
	}
	return details[0].Name
}

func defaultGroundForTerminal(partyKind, proposedState string) string {
	if proposedState == TaxpayerStatusDeceased {
		return GroundDeath
	}
	if partyKind == duplicate.KindIndividual {
		return GroundClosure
	}
	return GroundLiquidation
}

func resolveVerificationGround(raw, partyKind, proposedState string, issues *issueList) string {
	ground := strings.ToLower(strings.TrimSpace(raw))
	if ground == "" {
		ground = defaultGroundForTerminal(partyKind, proposedState)
	}
	switch ground {
	case GroundDeath:
		if proposedState != TaxpayerStatusDeceased || partyKind != duplicate.KindIndividual {
			issues.add("/ground", reasonNotAllowed, "death applies only to a deceased individual")
		}
	case GroundLiquidation:
		if proposedState != TaxpayerStatusDeregistered || partyKind == duplicate.KindIndividual {
			issues.add("/ground", reasonNotAllowed, "liquidation applies only to an entity deregistration")
		}
	case GroundClosure:
		if proposedState != TaxpayerStatusDeregistered || partyKind != duplicate.KindIndividual {
			issues.add("/ground", reasonNotAllowed, "closure applies only to an individual deregistration")
		}
	default:
		issues.add("/ground", "unknown_code", "ground must be death, liquidation or closure")
	}
	return ground
}

func resolveVerificationSource(raw string, req DeregistrationVerificationRequest, issues *issueList) string {
	source := strings.ToLower(strings.TrimSpace(raw))
	if source == "" {
		if req.RegisterConfirmed != nil || strings.TrimSpace(pointerValue(req.RegisterReference)) != "" {
			source = VerificationSourceRegister
		} else {
			source = VerificationSourceDocumentary
		}
	}
	switch source {
	case VerificationSourceRegister, VerificationSourceDocumentary:
	default:
		issues.add("/source", "unknown_code", "source must be local_register_check or documentary_evidence")
	}
	return source
}

func pointerValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func normalizeVerificationTokens(values []string, pointer string, lower bool, issues *issueList) []string {
	if len(values) == 0 {
		return []string{}
	}
	set := make(map[string]struct{}, len(values))
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		if lower {
			value = strings.ToLower(value)
		}
		switch {
		case value == "":
			issues.add(pointer, "blank", "values must not be blank")
			continue
		case utf8.RuneCountInString(value) > verificationTokenLimit:
			issues.add(pointer, "too_long", "values must be at most 160 characters")
			continue
		}
		set[value] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func parseVerificationText(value *string, limit int) (string, bool) {
	if value == nil {
		return "", true
	}
	trimmed := strings.TrimSpace(*value)
	if utf8.RuneCountInString(trimmed) > limit {
		return trimmed, false
	}
	return trimmed, true
}

func parseVerificationEventDate(reqValue, stored, today string, issues *issueList) string {
	eventDate := strings.TrimSpace(reqValue)
	if eventDate == "" {
		eventDate = stored
	}
	if eventDate == "" {
		return ""
	}
	switch {
	case !validDay(eventDate):
		issues.add("/event_date", reasonInvalidFormat, detailInvalidDate)
	case eventDate > today:
		issues.add("/event_date", "future_date", "event date cannot be in the future")
	}
	return eventDate
}

func evaluateVerificationOutcome(req DeregistrationVerificationRequest, source, ground, registerRef string,
	evidenceItems, evidenceRefs []string, storedReason string, issues *issueList) (outcome, reason string, missing []string) {
	reason = storedReason
	isRejected := req.Rejected != nil && *req.Rejected
	switch {
	case isRejected:
		outcome = VerificationOutcomeRejected
		if reason == "" {
			reason = "ground verification rejected"
		}
	case source == VerificationSourceRegister:
		outcome, reason = evaluateRegisterOutcome(req.RegisterConfirmed, registerRef, reason, issues)
	default:
		outcome, reason, missing = evaluateDocumentaryOutcome(ground, evidenceItems, evidenceRefs, reason, issues)
	}
	return outcome, reason, missing
}

func evaluateRegisterOutcome(confirmed *bool, registerRef, reason string, issues *issueList) (string, string) {
	switch {
	case confirmed == nil:
		if reason == "" {
			reason = "register confirmation pending"
		}
		return VerificationOutcomePending, reason
	case !*confirmed:
		if reason == "" {
			reason = "register did not confirm the ground"
		}
		return VerificationOutcomeRejected, reason
	default:
		if registerRef == "" {
			issues.add("/register_reference", reasonMissing, "register reference is required for a confirmed register check")
		}
		return VerificationOutcomeConfirmed, reason
	}
}

func evaluateDocumentaryOutcome(ground string, evidenceItems, evidenceRefs []string, reason string, issues *issueList) (string, string, []string) {
	present := make(map[string]struct{}, len(evidenceItems))
	for _, item := range evidenceItems {
		present[item] = struct{}{}
	}
	missing := make([]string, 0)
	for _, required := range checklistForGround(ground) {
		if _, ok := present[required.Code]; !ok {
			missing = append(missing, required.Code)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		if reason == "" {
			reason = "missing mandatory proof: " + strings.Join(missing, ", ")
		}
		return VerificationOutcomeBlockedMissingProof, reason, missing
	}
	if len(evidenceRefs) == 0 {
		issues.add("/evidence_references", reasonMissing, "documentary evidence reference is required")
	}
	if reason == "" {
		reason = "documentary evidence verified"
	}
	return VerificationOutcomeConfirmed, reason, missing
}

func legacyVerificationRequest(data parentActionContext, statusReq TaxpayerStatusRequest) DeregistrationVerificationRequest {
	source := VerificationSourceDocumentary
	reason := statusReq.Reason
	eventDate := statusReq.EventDate
	supporting := strings.TrimSpace(statusReq.SupportingReference)
	req := DeregistrationVerificationRequest{
		Source:    &source,
		EventDate: &eventDate,
		Reason:    &reason,
	}
	if supporting != "" {
		req.EvidenceReferences = []string{supporting}
	}
	ground := defaultGroundForTerminal(data.partyInfo.Kind, statusReq.ProposedState)
	if ground != GroundLiquidation && len(req.EvidenceReferences) > 0 {
		if required := checklistForGround(ground); len(required) == 1 {
			req.EvidenceItems = []string{required[0].Code}
		}
	}
	return req
}

func planDeregistrationVerification(data parentActionContext, statusReq TaxpayerStatusRequest,
	req DeregistrationVerificationRequest, actor domain.PrincipalID, now time.Time, today string,
	existing *DeregistrationGroundVerification) (DeregistrationGroundVerification, error) {
	issues := issueList{}
	ground := resolveVerificationGround(pointerValue(req.Ground), data.partyInfo.Kind, statusReq.ProposedState, &issues)
	source := resolveVerificationSource(pointerValue(req.Source), req, &issues)
	evidenceItems := normalizeVerificationTokens(req.EvidenceItems, "/evidence_items", true, &issues)
	evidenceRefs := normalizeVerificationTokens(req.EvidenceReferences, "/evidence_references", false, &issues)
	eventDate := parseVerificationEventDate(pointerValue(req.EventDate), statusReq.EventDate, today, &issues)
	executorRef, ok := parseVerificationText(req.ExecutorReference, verificationTokenLimit)
	if !ok {
		issues.add("/executor_reference", "too_long", "executor reference must be at most 160 characters")
	}
	registerRef, ok := parseVerificationText(req.RegisterReference, verificationTokenLimit)
	if !ok {
		issues.add("/register_reference", "too_long", "register reference must be at most 160 characters")
	}
	reason, ok := parseVerificationText(req.Reason, verificationReasonLimit)
	if !ok {
		issues.add("/reason", "too_long", "reason must be at most 500 characters")
	}
	if reason == "" {
		reason = strings.TrimSpace(statusReq.Reason)
	}
	outcome, reason, missing := evaluateVerificationOutcome(req, source, ground, registerRef,
		evidenceItems, evidenceRefs, reason, &issues)
	if len(issues) > 0 {
		return DeregistrationGroundVerification{}, validationError(issues)
	}
	reference := groundVerificationPrefix + strings.ToLower(rand.Text())
	createdAt := now
	if existing != nil {
		reference = existing.Reference
		createdAt = existing.CreatedAt
	}
	if missing == nil {
		missing = []string{}
	}
	return DeregistrationGroundVerification{
		Reference:           reference,
		CaseReference:       statusReq.Reference,
		Taxpayer:            statusReq.Taxpayer,
		TIN:                 data.taxpayer.TIN,
		Ground:              ground,
		Source:              source,
		Outcome:             outcome,
		EvidenceItems:       evidenceItems,
		EvidenceReferences:  evidenceRefs,
		MissingProofs:       missing,
		MissingProofDetails: missingProofDetails(missing),
		RegisterReference:   registerRef,
		RegisterConfirmed:   req.RegisterConfirmed,
		EventDate:           eventDate,
		ExecutorReference:   executorRef,
		Reason:              reason,
		VerifiedBy:          string(actor),
		CreatedAt:           createdAt,
		UpdatedAt:           now,
	}, nil
}

// GroundsBlocked reports whether the case is persisted in the blocked
// missing-proof state.
func (r TaxpayerStatusRequest) GroundsBlocked() bool {
	return r.VerificationState == VerificationOutcomeBlockedMissingProof
}

// GroundsCanProceed reports whether a terminal case has confirmed grounds and
// therefore may proceed to the terminal transition.
func (r TaxpayerStatusRequest) GroundsCanProceed() bool {
	if !isTerminalTaxpayerStatus(r.ProposedState) {
		return true
	}
	return r.VerificationState == VerificationOutcomeConfirmed
}
