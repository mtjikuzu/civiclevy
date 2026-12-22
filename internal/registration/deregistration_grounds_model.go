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
	GroundDuplicateRecord       = "duplicate_record"
	GroundAdministrativeClosure = "administrative_closure"
	GroundDeath                 = "death"
	GroundLiquidation           = "liquidation"
	GroundClosure               = "closure"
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
	ProofDissolutionEvidence   = "dissolution_evidence"
	ProofPermanentEmigration   = "emigration_evidence"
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
	SurvivingTIN          string             `json:"surviving_tin,omitempty"`
	DecisionReference     string             `json:"decision_reference,omitempty"`
	Reference             string             `json:"reference"`
	CaseReference         string             `json:"case_reference"`
	Taxpayer              string             `json:"taxpayer"`
	TIN                   string             `json:"tin"`
	Ground                string             `json:"ground"`
	Source                string             `json:"source"`
	Outcome               string             `json:"outcome"`
	EvidenceItems         []string           `json:"evidence_items,omitempty"`
	EvidenceReferences    []string           `json:"evidence_references,omitempty"`
	MissingProofs         []string           `json:"missing_proofs,omitempty"`
	MissingProofDetails   []ProofRequirement `json:"missing_proof_details,omitempty"`
	RegisterReference     string             `json:"register_reference,omitempty"`
	RegisterConfirmed     *bool              `json:"register_confirmed,omitempty"`
	AdapterStatus         string             `json:"adapter_status,omitempty"`
	ConfirmationIssuer    string             `json:"confirmation_issuer,omitempty"`
	ConfirmationReference string             `json:"confirmation_reference,omitempty"`
	ConfirmationDate      string             `json:"confirmation_date,omitempty"`
	TerminalOutcome       string             `json:"terminal_outcome,omitempty"`
	EventDate             string             `json:"event_date,omitempty"`
	ExecutorReference     string             `json:"executor_reference,omitempty"`
	Reason                string             `json:"reason,omitempty"`
	Evidence              []GroundEvidence   `json:"evidence,omitempty"`
	LinkedParties         []CasePartyLink    `json:"linked_parties,omitempty"`
	VerifiedBy            string             `json:"verified_by"`
	CreatedAt             time.Time          `json:"created_at"`
	UpdatedAt             time.Time          `json:"updated_at"`
}

// DeregistrationVerificationRequest carries the confirmation source, evidence
// and terminal event metadata to verify against a deregistration case.
type DeregistrationVerificationRequest struct {
	SurvivingTIN       *string               `json:"surviving_tin,omitempty"`
	DecisionReference  *string               `json:"decision_reference,omitempty"`
	Revision           *int                  `json:"revision,omitempty"`
	Ground             *string               `json:"ground,omitempty"`
	Source             *string               `json:"source,omitempty"`
	EvidenceItems      []string              `json:"evidence_items,omitempty"`
	EvidenceReferences []string              `json:"evidence_references,omitempty"`
	RegisterReference  *string               `json:"register_reference,omitempty"`
	RegisterConfirmed  *bool                 `json:"register_confirmed,omitempty"`
	Rejected           *bool                 `json:"rejected,omitempty"`
	EventDate          *string               `json:"event_date,omitempty"`
	ExecutorReference  *string               `json:"executor_reference,omitempty"`
	Reason             *string               `json:"reason,omitempty"`
	Evidence           []GroundEvidenceInput `json:"evidence,omitempty"`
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
	case GroundDissolution:
		return []ProofRequirement{{Code: ProofDissolutionEvidence, Name: "dissolution certificate"}}
	case GroundPermanentEmigration:
		return []ProofRequirement{{Code: ProofPermanentEmigration, Name: "emigration or exit proof"}}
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
	for _, ground := range []string{GroundDeath, GroundLiquidation, GroundClosure, GroundDissolution, GroundPermanentEmigration} {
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

func normalizeVerificationGround(raw string) string {
	ground := strings.ToLower(strings.TrimSpace(raw))
	switch ground {
	case GroundAliasEmigration:
		return GroundPermanentEmigration
	case GroundAliasCessation:
		return GroundClosure
	}
	return ground
}

func terminalOutcomeForGround(ground string) string {
	switch ground {
	case GroundDeath:
		return TerminalOutcomeDeath
	case GroundLiquidation:
		return TerminalOutcomeLiquidated
	case GroundClosure, GroundDissolution, GroundPermanentEmigration, GroundDuplicateRecord, GroundAdministrativeClosure:
		return TerminalOutcomeClosure
	default:
		return ""
	}
}

func groundProposalDisallowed(ground, partyKind, proposedState string) (string, bool) {
	deregistered := proposedState == TaxpayerStatusDeregistered
	individual := partyKind == duplicate.KindIndividual
	switch ground {
	case GroundDeath:
		return "death applies only to a deceased individual",
			proposedState != TaxpayerStatusDeceased || !individual
	case GroundLiquidation:
		return "liquidation applies only to an entity deregistration", !deregistered || individual
	case GroundClosure, GroundDuplicateRecord, GroundAdministrativeClosure:
		return "closure applies only to a deregistration", !deregistered
	case GroundDissolution:
		return "dissolution applies only to a company deregistration", !deregistered || individual
	case GroundPermanentEmigration:
		return "permanent emigration applies only to an individual deregistration",
			!deregistered || !individual
	default:
		return "unknown closure ground", true
	}
}

func validateGroundForProposal(ground, partyKind, proposedState string, issues *issueList) {
	detail, disallowed := groundProposalDisallowed(ground, partyKind, proposedState)
	if !disallowed {
		return
	}
	reason := reasonNotAllowed
	if ground != GroundDeath && ground != GroundLiquidation && ground != GroundClosure &&
		ground != GroundDissolution && ground != GroundPermanentEmigration && !localClosureGround(ground) {
		reason = reasonUnknownCode
	}
	issues.add("/ground", reason, detail)
}

func resolveVerificationGround(raw, partyKind, proposedState string, issues *issueList) string {
	ground := normalizeVerificationGround(raw)
	if ground == "" {
		ground = defaultGroundForTerminal(partyKind, proposedState)
	}
	validateGroundForProposal(ground, partyKind, proposedState, issues)
	return ground
}

func resolveVerificationGroundForContext(eval groundContext, raw string, issues *issueList) string {
	if !eval.TypeClosure {
		return resolveVerificationGround(raw, eval.Data.partyInfo.Kind, eval.StatusReq.ProposedState, issues)
	}
	ground := normalizeVerificationGround(raw)
	if ground == "" {
		ground = GroundClosure
	}
	if ground != GroundClosure && !localClosureGround(ground) {
		reason := reasonNotAllowed
		switch ground {
		case GroundDeath, GroundLiquidation, GroundDissolution, GroundPermanentEmigration:
		default:
			reason = reasonUnknownCode
		}
		issues.add("/ground", reason, "unsupported ground for a single tax type closure")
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
		issues.add("/source", reasonUnknownCode, "source must be local_register_check or documentary_evidence")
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

func newGroundVerificationReference() string {
	return groundVerificationPrefix + strings.ToLower(rand.Text())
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

func localClosureGround(ground string) bool {
	return ground == GroundDuplicateRecord || ground == GroundAdministrativeClosure
}

func (v *DeregistrationGroundVerification) parseLocalReferences(req DeregistrationVerificationRequest, issues *issueList) {
	const decisionPointer = "/decision_reference"
	v.DecisionReference = parseOptionalVerificationText(req.DecisionReference, verificationTokenLimit, decisionPointer, "decision reference", issues)
	v.SurvivingTIN = strings.TrimSpace(pointerValue(req.SurvivingTIN))
	if v.Ground != GroundDuplicateRecord && v.SurvivingTIN != "" {
		issues.add("/surviving_tin", reasonNotAllowed, "only a duplicate record names a survivor")
	}
	if v.Ground == GroundAdministrativeClosure && v.DecisionReference == "" {
		issues.add(decisionPointer, reasonMissing, "decision reference is required")
	} else if v.Ground != GroundAdministrativeClosure && v.DecisionReference != "" {
		issues.add(decisionPointer, reasonNotAllowed, "only administrative closure takes a decision reference")
	}
}
