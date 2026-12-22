package registration

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type groundVerificationPlan struct {
	catalogue      countrypack.EvidenceCatalogue
	Verification   DeregistrationGroundVerification
	EvidenceInputs []GroundEvidenceInput
	Officials      []GroundOfficial
	Confirmation   *GroundConfirmation
}

type approvalGroundDecision struct {
	Ground        string
	Outcome       string
	MissingProofs []string
	Rejected      bool
	Verification  *DeregistrationGroundVerification
	Officials     []GroundOfficial
	Confirmation  *GroundConfirmation
}

type groundContext struct {
	civilConfirmation *GroundConfirmation
	Data              parentActionContext
	StatusReq         TaxpayerStatusRequest
	ExistingEvidence  []GroundEvidence
	Actor             domain.PrincipalID
	Now               time.Time
	Today             string
	TypeClosure       bool
}

const groundEvidenceItemsPointer = "/evidence_items"

func evidenceInputVerified(input GroundEvidenceInput, today string) bool {
	if strings.TrimSpace(input.Kind) == "" || strings.TrimSpace(input.Reference) == "" ||
		strings.TrimSpace(input.Issuer) == "" || !validDay(input.IssueDate) {
		return false
	}
	return today == "" || input.IssueDate <= today
}

func evidenceRecordVerified(record GroundEvidence) bool {
	return record.Verified || record.State == EvidenceStateVerified
}

func verifiedEvidenceKinds(ground string, records []GroundEvidence, inputs []GroundEvidenceInput,
	today string) map[string]bool {
	verified := make(map[string]bool)
	for _, record := range records {
		if record.Ground != ground || !evidenceRecordVerified(record) {
			continue
		}
		verified[strings.ToLower(strings.TrimSpace(record.Kind))] = true
	}
	for _, input := range inputs {
		if evidenceInputVerified(input, today) {
			verified[strings.ToLower(strings.TrimSpace(input.Kind))] = true
		}
	}
	return verified
}

func missingRequiredProofs(ground string, verified map[string]bool) []string {
	missing := make([]string, 0)
	for _, required := range checklistForGround(ground) {
		if !verified[required.Code] {
			missing = append(missing, required.Code)
		}
	}
	sort.Strings(missing)
	return missing
}

func validateEvidenceInput(input GroundEvidenceInput, pointer, today string,
	issues *issueList) GroundEvidenceInput {
	kind := strings.ToLower(strings.TrimSpace(input.Kind))
	reference := strings.TrimSpace(input.Reference)
	issuer := strings.TrimSpace(input.Issuer)
	issueDate := strings.TrimSpace(input.IssueDate)
	if kind == "" {
		issues.add(pointer+"/kind", reasonMissing, "evidence kind is required")
	} else if utf8.RuneCountInString(kind) > verificationTokenLimit {
		issues.add(pointer+"/kind", "too_long", "evidence kind must be at most 160 characters")
	}
	if reference == "" {
		issues.add(pointer+"/reference", reasonMissing, "evidence reference is required")
	} else if utf8.RuneCountInString(reference) > verificationTokenLimit {
		issues.add(pointer+"/reference", "too_long", "evidence reference must be at most 160 characters")
	}
	if utf8.RuneCountInString(issuer) > verificationTokenLimit {
		issues.add(pointer+"/issuer", "too_long", "evidence issuer must be at most 160 characters")
	}
	switch {
	case issueDate == "":
	case !validDay(issueDate):
		issues.add(pointer+"/issue_date", reasonInvalidFormat, detailInvalidDate)
	case today != "" && issueDate > today:
		issues.add(pointer+"/issue_date", "future_date", "issue date cannot be in the future")
	}
	return GroundEvidenceInput{Kind: kind, Reference: reference, Issuer: issuer, IssueDate: issueDate}
}

func legacyEvidenceInputs(statusReq TaxpayerStatusRequest, evidenceItems, evidenceRefs []string,
	today string, issues *issueList) []GroundEvidenceInput {
	if len(evidenceItems) == 0 && len(evidenceRefs) == 0 {
		return nil
	}
	if len(evidenceRefs) == 0 {
		issues.add(evidenceReferencesPointer, reasonMissing, "documentary evidence reference is required")
		return nil
	}
	if len(evidenceItems) == 0 {
		issues.add(groundEvidenceItemsPointer, reasonMissing, "documentary evidence kind is required")
		return nil
	}
	count := min(len(evidenceItems), len(evidenceRefs))
	if len(evidenceItems) != len(evidenceRefs) {
		issues.add(evidenceReferencesPointer, reasonMissing, "evidence items and references must match")
	}
	issueDate := today
	if validDay(statusReq.EventDate) && (today == "" || statusReq.EventDate <= today) {
		issueDate = statusReq.EventDate
	}
	inputs := make([]GroundEvidenceInput, 0, count)
	for index := 0; index < count; index++ {
		inputs = append(inputs, GroundEvidenceInput{
			Kind: evidenceItems[index], Reference: evidenceRefs[index],
			Issuer: "registry_document", IssueDate: issueDate,
		})
	}
	return inputs
}

func buildEvidenceInputs(req DeregistrationVerificationRequest, statusReq TaxpayerStatusRequest,
	evidenceItems, evidenceRefs []string, today string, issues *issueList) []GroundEvidenceInput {
	inputs := make([]GroundEvidenceInput, 0, len(req.Evidence)+len(evidenceItems))
	for index, raw := range req.Evidence {
		inputs = append(inputs, validateEvidenceInput(raw, fmt.Sprintf("/evidence/%d", index), today, issues))
	}
	legacy := legacyEvidenceInputs(statusReq, evidenceItems, evidenceRefs, today, issues)
	inputs = append(inputs, legacy...)
	return inputs
}

func groundAdapterQuery(data parentActionContext, statusReq TaxpayerStatusRequest,
	ground string) GroundVerificationQuery {
	return GroundVerificationQuery{
		Ground: ground, Taxpayer: statusReq.Taxpayer, TIN: data.taxpayer.TIN,
		PartyKind: data.partyInfo.Kind, PartyReference: data.partyInfo.Reference,
		EventDate: statusReq.EventDate,
	}
}

func callerFlagIssues(req DeregistrationVerificationRequest, issues *issueList) {
	if req.RegisterConfirmed != nil {
		issues.add("/register_confirmed", reasonNotAllowed,
			"caller-supplied confirmation is not accepted")
	}
}

func applyAdapterConfirmation(verification *DeregistrationGroundVerification, confirmation GroundConfirmation,
	executorReference string) {
	confirmed := true
	verification.Source = VerificationSourceRegister
	verification.Outcome = VerificationOutcomeConfirmed
	verification.MissingProofs = []string{}
	verification.MissingProofDetails = nil
	verification.RegisterReference = confirmation.ExternalReference
	verification.RegisterConfirmed = &confirmed
	verification.ConfirmationIssuer = confirmation.Issuer
	verification.ConfirmationReference = confirmation.ExternalReference
	verification.ConfirmationDate = confirmation.ConfirmedOn
	if confirmation.EventDate != "" {
		verification.EventDate = confirmation.EventDate
	}
	if executorReference != "" {
		verification.ExecutorReference = executorReference
	}
}

func evaluateDocumentaryGround(verification *DeregistrationGroundVerification, ground string,
	existingEvidence []GroundEvidence, inputs []GroundEvidenceInput, today string) {
	verification.Source = VerificationSourceDocumentary
	verified := verifiedEvidenceKinds(ground, existingEvidence, inputs, today)
	missing := missingRequiredProofs(ground, verified)
	verification.MissingProofs = missing
	verification.MissingProofDetails = missingProofDetails(missing)
	if len(missing) > 0 {
		verification.Outcome = VerificationOutcomeBlockedMissingProof
		verification.Reason = "missing mandatory proof: " + strings.Join(missing, ", ")
		return
	}
	verification.Outcome = VerificationOutcomeConfirmed
	verification.Reason = "documentary evidence verified"
}

func confirmationExecutorReference(confirmation GroundConfirmation) string {
	for _, official := range confirmation.Officials {
		if strings.EqualFold(strings.TrimSpace(official.Role), LinkedPartyRoleExecutor) {
			if identifier := strings.TrimSpace(official.Identifier); identifier != "" {
				return identifier
			}
		}
	}
	for _, official := range confirmation.Officials {
		if identifier := strings.TrimSpace(official.Identifier); identifier != "" {
			return identifier
		}
	}
	return ""
}

type groundVerificationInput struct {
	ground        string
	evidenceItems []string
	evidenceRefs  []string
	eventDate     string
	executorRef   string
	registerRef   string
	reason        string
	inputs        []GroundEvidenceInput
}

func parseGroundVerificationInput(eval groundContext, req DeregistrationVerificationRequest,
	existing *DeregistrationGroundVerification) (groundVerificationInput, error) {
	issues := issueList{}
	callerFlagIssues(req, &issues)
	groundInput := pointerValue(req.Ground)
	if strings.TrimSpace(groundInput) == "" && existing != nil && existing.Ground != "" {
		groundInput = existing.Ground
	}
	parsed := groundVerificationInput{
		ground: resolveVerificationGroundForContext(eval, groundInput, &issues),
	}
	_ = resolveVerificationSource(pointerValue(req.Source), req, &issues)
	parsed.evidenceItems = normalizeVerificationTokens(req.EvidenceItems, groundEvidenceItemsPointer, true, &issues)
	parsed.evidenceRefs = normalizeVerificationTokens(req.EvidenceReferences, evidenceReferencesPointer, false, &issues)
	parsed.eventDate = parseVerificationEventDate(pointerValue(req.EventDate),
		eval.StatusReq.EventDate, eval.Today, &issues)
	parsed.executorRef = parseOptionalVerificationText(req.ExecutorReference,
		verificationTokenLimit, "/executor_reference", "executor reference", &issues)
	parsed.registerRef = parseOptionalVerificationText(req.RegisterReference,
		verificationTokenLimit, "/register_reference", "register reference", &issues)
	parsed.reason = parseOptionalVerificationText(req.Reason,
		verificationReasonLimit, "/reason", "reason", &issues)
	if parsed.reason == "" {
		parsed.reason = strings.TrimSpace(eval.StatusReq.Reason)
	}
	parsed.inputs = buildEvidenceInputs(req, eval.StatusReq, parsed.evidenceItems,
		parsed.evidenceRefs, eval.Today, &issues)
	if len(issues) > 0 {
		return groundVerificationInput{}, validationError(issues)
	}
	return parsed, nil
}

func parseOptionalVerificationText(value *string, limit int, pointer, label string,
	issues *issueList) string {
	parsed, ok := parseVerificationText(value, limit)
	if !ok {
		issues.add(pointer, "too_long", fmt.Sprintf("%s must be at most %d characters", label, limit))
	}
	return parsed
}

func (s *Service) applyPlannedGroundOutcome(ctx context.Context, tx pgx.Tx, eval groundContext,
	req DeregistrationVerificationRequest, parsed groundVerificationInput,
	verification *DeregistrationGroundVerification, plan *groundVerificationPlan) error {
	if req.Rejected != nil && *req.Rejected {
		verification.Outcome = VerificationOutcomeRejected
		if verification.Reason == "" {
			verification.Reason = "ground verification rejected"
		}
		plan.Verification = *verification
		return nil
	}
	if localClosureGround(parsed.ground) {
		verification.Outcome = VerificationOutcomeConfirmed
		plan.Verification = *verification
		return nil
	}
	result, err := s.verifyCaseGround(ctx, tx, eval, parsed.ground)
	if err != nil {
		return fmt.Errorf("verify %s ground: %w", parsed.ground, err)
	}
	verification.AdapterStatus = string(result.Status)
	if result.Status == GroundConfirmationConfirmed {
		if result.Confirmation == nil {
			return fmt.Errorf("ground verification adapter confirmed %s without a confirmation record", parsed.ground)
		}
		applyAdapterConfirmation(verification, *result.Confirmation,
			confirmationExecutorReference(*result.Confirmation))
		plan.Officials = append([]GroundOfficial(nil), result.Confirmation.Officials...)
		plan.Confirmation = result.Confirmation
		plan.Verification = *verification
		return nil
	}
	if verification.Reason == "" {
		verification.Reason = result.Reason
	}
	evaluateDocumentaryGround(verification, parsed.ground, eval.ExistingEvidence, parsed.inputs, eval.Today)
	if result.Reason != "" && len(verification.MissingProofs) > 0 {
		verification.Reason = strings.TrimSpace(result.Reason + "; " + verification.Reason)
	}
	plan.Verification = *verification
	return nil
}

func (s *Service) planGroundVerification(ctx context.Context, tx pgx.Tx, eval groundContext,
	req DeregistrationVerificationRequest,
	existing *DeregistrationGroundVerification) (groundVerificationPlan, error) {
	parsed, err := parseGroundVerificationInput(eval, req, existing)
	if err != nil {
		return groundVerificationPlan{}, err
	}
	verification := DeregistrationGroundVerification{
		Reference: newGroundVerificationReference(), CaseReference: eval.StatusReq.Reference,
		Taxpayer: eval.StatusReq.Taxpayer, TIN: eval.Data.taxpayer.TIN, Ground: parsed.ground,
		Source: VerificationSourceDocumentary, EvidenceItems: parsed.evidenceItems,
		EvidenceReferences: parsed.evidenceRefs, EventDate: parsed.eventDate,
		ExecutorReference: parsed.executorRef, Reason: parsed.reason,
		RegisterReference: parsed.registerRef, VerifiedBy: string(eval.Actor),
		TerminalOutcome: terminalOutcomeForGround(parsed.ground), CreatedAt: eval.Now, UpdatedAt: eval.Now,
	}
	if existing != nil {
		verification.Reference = existing.Reference
		verification.CreatedAt = existing.CreatedAt
	}
	if err := validateLocalGround(ctx, tx, &verification, req); err != nil {
		return groundVerificationPlan{}, err
	}
	plan := groundVerificationPlan{EvidenceInputs: parsed.inputs}
	if err := s.applyPlannedGroundOutcome(ctx, tx, eval, req, parsed, &verification, &plan); err != nil {
		return groundVerificationPlan{}, err
	}
	return plan, nil
}

func evidenceSummary(records []GroundEvidence, ground string) (items, references []string) {
	seenKinds := make(map[string]bool)
	seenRefs := make(map[string]bool)
	for _, record := range records {
		if record.Ground != ground {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(record.Kind))
		if kind != "" && !seenKinds[kind] {
			seenKinds[kind] = true
			items = append(items, kind)
		}
		ref := strings.TrimSpace(record.Reference)
		if ref != "" && !seenRefs[ref] {
			seenRefs[ref] = true
			references = append(references, ref)
		}
	}
	sort.Strings(items)
	sort.Strings(references)
	if items == nil {
		items = []string{}
	}
	if references == nil {
		references = []string{}
	}
	return items, references
}

func approvalGround(eval groundContext, existing *DeregistrationGroundVerification) string {
	if existing != nil && existing.Ground != "" {
		return normalizeVerificationGround(existing.Ground)
	}
	if len(eval.ExistingEvidence) > 0 && eval.ExistingEvidence[0].Ground != "" {
		return normalizeVerificationGround(eval.ExistingEvidence[0].Ground)
	}
	if eval.TypeClosure {
		return GroundClosure
	}
	return defaultGroundForTerminal(eval.Data.partyInfo.Kind, eval.StatusReq.ProposedState)
}

func approvalVerification(eval groundContext, existing *DeregistrationGroundVerification,
	ground string) DeregistrationGroundVerification {
	if existing != nil {
		verification := *existing
		verification.Ground = ground
		return verification
	}
	items, references := evidenceSummary(eval.ExistingEvidence, ground)
	return DeregistrationGroundVerification{
		Reference: newGroundVerificationReference(), CaseReference: eval.StatusReq.Reference,
		Taxpayer: eval.StatusReq.Taxpayer, TIN: eval.Data.taxpayer.TIN, Ground: ground,
		Source: VerificationSourceDocumentary, EvidenceItems: items,
		EvidenceReferences: references, EventDate: eval.StatusReq.EventDate,
		Reason: strings.TrimSpace(eval.StatusReq.Reason), VerifiedBy: string(eval.Actor),
		TerminalOutcome: terminalOutcomeForGround(ground), CreatedAt: eval.Now, UpdatedAt: eval.Now,
	}
}

func approvalConfirmedDecision(eval groundContext, existing *DeregistrationGroundVerification,
	ground string, result GroundVerificationResult) (approvalGroundDecision, error) {
	if result.Confirmation == nil {
		return approvalGroundDecision{}, fmt.Errorf(
			"ground verification adapter confirmed %s without a confirmation record", ground)
	}
	verification := approvalVerification(eval, existing, ground)
	verification.TerminalOutcome = terminalOutcomeForGround(ground)
	verification.AdapterStatus = string(result.Status)
	verification.Reason = "authoritative confirmation"
	verification.VerifiedBy = string(eval.Actor)
	verification.UpdatedAt = eval.Now
	applyAdapterConfirmation(&verification, *result.Confirmation,
		confirmationExecutorReference(*result.Confirmation))
	return approvalGroundDecision{
		Ground: ground, Outcome: VerificationOutcomeConfirmed,
		Verification: &verification, Confirmation: result.Confirmation,
		Officials: append([]GroundOfficial(nil), result.Confirmation.Officials...),
	}, nil
}

func approvalDocumentaryDecision(eval groundContext, existing *DeregistrationGroundVerification,
	ground string, result GroundVerificationResult) approvalGroundDecision {
	missing := missingRequiredProofs(ground,
		verifiedEvidenceKinds(ground, eval.ExistingEvidence, nil, eval.Today))
	decision := approvalGroundDecision{
		Ground: ground, MissingProofs: missing,
		Outcome: VerificationOutcomeBlockedMissingProof,
	}
	if len(missing) > 0 {
		if existing != nil && existing.Outcome == VerificationOutcomeRejected {
			decision.Outcome = VerificationOutcomeRejected
			decision.Rejected = true
		}
		return decision
	}
	verification := approvalVerification(eval, existing, ground)
	verification.Source = VerificationSourceDocumentary
	verification.Outcome = VerificationOutcomeConfirmed
	verification.AdapterStatus = string(result.Status)
	verification.MissingProofs = []string{}
	verification.MissingProofDetails = nil
	verification.TerminalOutcome = terminalOutcomeForGround(ground)
	verification.Reason = "documentary evidence verified"
	verification.VerifiedBy = string(eval.Actor)
	verification.UpdatedAt = eval.Now
	items, refs := evidenceSummary(eval.ExistingEvidence, ground)
	verification.EvidenceItems = items
	verification.EvidenceReferences = refs
	decision.Outcome = VerificationOutcomeConfirmed
	decision.MissingProofs = nil
	decision.Verification = &verification
	return decision
}

func (s *Service) evaluateGroundForApproval(ctx context.Context, tx pgx.Tx, eval groundContext,
	existing *DeregistrationGroundVerification) (approvalGroundDecision, error) {
	ground := approvalGround(eval, existing)
	if localClosureGround(ground) {
		if existing == nil || existing.Outcome != VerificationOutcomeConfirmed {
			return approvalGroundDecision{Ground: ground, Rejected: true}, nil
		}
		if ground == GroundDuplicateRecord {
			ok, err := hasSurvivor(ctx, tx, *existing)
			if err != nil {
				return approvalGroundDecision{}, err
			}
			if !ok {
				return approvalGroundDecision{Ground: ground, Rejected: true}, nil
			}
		}
		return approvalGroundDecision{Ground: ground, Outcome: existing.Outcome}, nil
	}
	result, err := s.verifyCaseGround(ctx, tx, eval, ground)
	if err != nil {
		return approvalGroundDecision{}, fmt.Errorf("verify %s ground: %w", ground, err)
	}
	if result.Status == GroundConfirmationConfirmed {
		return approvalConfirmedDecision(eval, existing, ground, result)
	}
	return approvalDocumentaryDecision(eval, existing, ground, result), nil
}
