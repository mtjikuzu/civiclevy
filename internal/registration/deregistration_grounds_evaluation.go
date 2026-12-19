package registration

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type groundVerificationPlan struct {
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

func validateEvidenceInput(input GroundEvidenceInput, pointer string, today string,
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
		issues.add("/evidence_references", reasonMissing, "documentary evidence reference is required")
		return nil
	}
	if len(evidenceItems) == 0 {
		issues.add("/evidence_items", reasonMissing, "documentary evidence kind is required")
		return nil
	}
	count := min(len(evidenceItems), len(evidenceRefs))
	if len(evidenceItems) != len(evidenceRefs) {
		issues.add("/evidence_references", reasonMissing, "evidence items and references must match")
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

func parseGroundVerificationInput(data parentActionContext, statusReq TaxpayerStatusRequest,
	req DeregistrationVerificationRequest, existing *DeregistrationGroundVerification,
	today string) (groundVerificationInput, error) {
	issues := issueList{}
	callerFlagIssues(req, &issues)
	groundInput := pointerValue(req.Ground)
	if strings.TrimSpace(groundInput) == "" && existing != nil && existing.Ground != "" {
		groundInput = existing.Ground
	}
	parsed := groundVerificationInput{
		ground: resolveVerificationGround(groundInput, data.partyInfo.Kind,
			statusReq.ProposedState, &issues),
	}
	_ = resolveVerificationSource(pointerValue(req.Source), req, &issues)
	parsed.evidenceItems = normalizeVerificationTokens(req.EvidenceItems, "/evidence_items", true, &issues)
	parsed.evidenceRefs = normalizeVerificationTokens(req.EvidenceReferences, "/evidence_references", false, &issues)
	parsed.eventDate = parseVerificationEventDate(pointerValue(req.EventDate), statusReq.EventDate, today, &issues)
	parsed.executorRef = parseOptionalVerificationText(req.ExecutorReference,
		verificationTokenLimit, "/executor_reference", "executor reference", &issues)
	parsed.registerRef = parseOptionalVerificationText(req.RegisterReference,
		verificationTokenLimit, "/register_reference", "register reference", &issues)
	parsed.reason = parseOptionalVerificationText(req.Reason,
		verificationReasonLimit, "/reason", "reason", &issues)
	if parsed.reason == "" {
		parsed.reason = strings.TrimSpace(statusReq.Reason)
	}
	parsed.inputs = buildEvidenceInputs(req, statusReq, parsed.evidenceItems,
		parsed.evidenceRefs, today, &issues)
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

func (s *Service) applyPlannedGroundOutcome(ctx context.Context, data parentActionContext,
	statusReq TaxpayerStatusRequest, req DeregistrationVerificationRequest,
	parsed groundVerificationInput, existingEvidence []GroundEvidence, today string,
	verification *DeregistrationGroundVerification, plan *groundVerificationPlan) error {
	if req.Rejected != nil && *req.Rejected {
		verification.Outcome = VerificationOutcomeRejected
		if verification.Reason == "" {
			verification.Reason = "ground verification rejected"
		}
		plan.Verification = *verification
		return nil
	}
	result, err := s.groundVerification.VerifyGround(ctx, groundAdapterQuery(data, statusReq, parsed.ground))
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
	evaluateDocumentaryGround(verification, parsed.ground, existingEvidence, parsed.inputs, today)
	if result.Reason != "" && len(verification.MissingProofs) > 0 {
		verification.Reason = strings.TrimSpace(result.Reason + "; " + verification.Reason)
	}
	plan.Verification = *verification
	return nil
}

func (s *Service) planGroundVerification(ctx context.Context, data parentActionContext,
	statusReq TaxpayerStatusRequest, req DeregistrationVerificationRequest,
	existingEvidence []GroundEvidence, actor domain.PrincipalID, now time.Time,
	today string, existing *DeregistrationGroundVerification) (groundVerificationPlan, error) {
	parsed, err := parseGroundVerificationInput(data, statusReq, req, existing, today)
	if err != nil {
		return groundVerificationPlan{}, err
	}
	verification := DeregistrationGroundVerification{
		Reference: newGroundVerificationReference(), CaseReference: statusReq.Reference,
		Taxpayer: statusReq.Taxpayer, TIN: data.taxpayer.TIN, Ground: parsed.ground,
		Source: VerificationSourceDocumentary, EvidenceItems: parsed.evidenceItems,
		EvidenceReferences: parsed.evidenceRefs, EventDate: parsed.eventDate,
		ExecutorReference: parsed.executorRef, Reason: parsed.reason,
		RegisterReference: parsed.registerRef, VerifiedBy: string(actor),
		TerminalOutcome: terminalOutcomeForGround(parsed.ground), CreatedAt: now, UpdatedAt: now,
	}
	if existing != nil {
		verification.Reference = existing.Reference
		verification.CreatedAt = existing.CreatedAt
	}
	plan := groundVerificationPlan{EvidenceInputs: parsed.inputs}
	if err := s.applyPlannedGroundOutcome(ctx, data, statusReq, req, parsed,
		existingEvidence, today, &verification, &plan); err != nil {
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

func newApprovalVerification(statusReq TaxpayerStatusRequest, data parentActionContext, ground string,
	actor domain.PrincipalID, now time.Time, evidence []GroundEvidence) DeregistrationGroundVerification {
	items, references := evidenceSummary(evidence, ground)
	return DeregistrationGroundVerification{
		Reference: newGroundVerificationReference(), CaseReference: statusReq.Reference,
		Taxpayer: statusReq.Taxpayer, TIN: data.taxpayer.TIN, Ground: ground,
		Source: VerificationSourceDocumentary, EvidenceItems: items,
		EvidenceReferences: references, EventDate: statusReq.EventDate,
		Reason: strings.TrimSpace(statusReq.Reason), VerifiedBy: string(actor),
		TerminalOutcome: terminalOutcomeForGround(ground), CreatedAt: now, UpdatedAt: now,
	}
}

func (s *Service) evaluateGroundForApproval(ctx context.Context, data parentActionContext,
	statusReq TaxpayerStatusRequest, existing *DeregistrationGroundVerification,
	existingEvidence []GroundEvidence, actor domain.PrincipalID, now time.Time,
	today string) (approvalGroundDecision, error) {
	ground := defaultGroundForTerminal(data.partyInfo.Kind, statusReq.ProposedState)
	if existing != nil && existing.Ground != "" {
		ground = normalizeVerificationGround(existing.Ground)
	} else if len(existingEvidence) > 0 && existingEvidence[0].Ground != "" {
		ground = normalizeVerificationGround(existingEvidence[0].Ground)
	}
	decision := approvalGroundDecision{Ground: ground}
	result, err := s.groundVerification.VerifyGround(ctx, groundAdapterQuery(data, statusReq, ground))
	if err != nil {
		return approvalGroundDecision{}, fmt.Errorf("verify %s ground: %w", ground, err)
	}
	if result.Status == GroundConfirmationConfirmed {
		if result.Confirmation == nil {
			return approvalGroundDecision{}, fmt.Errorf(
				"ground verification adapter confirmed %s without a confirmation record", ground)
		}
		var verification DeregistrationGroundVerification
		if existing != nil {
			verification = *existing
		} else {
			verification = newApprovalVerification(statusReq, data, ground, actor, now, existingEvidence)
		}
		verification.Ground = ground
		verification.TerminalOutcome = terminalOutcomeForGround(ground)
		verification.AdapterStatus = string(result.Status)
		verification.Reason = "authoritative confirmation"
		verification.VerifiedBy = string(actor)
		verification.UpdatedAt = now
		applyAdapterConfirmation(&verification, *result.Confirmation,
			confirmationExecutorReference(*result.Confirmation))
		decision.Outcome = VerificationOutcomeConfirmed
		decision.Verification = &verification
		decision.Confirmation = result.Confirmation
		decision.Officials = append([]GroundOfficial(nil), result.Confirmation.Officials...)
		return decision, nil
	}
	verified := verifiedEvidenceKinds(ground, existingEvidence, nil, today)
	missing := missingRequiredProofs(ground, verified)
	if len(missing) == 0 {
		var verification DeregistrationGroundVerification
		if existing != nil {
			verification = *existing
		} else {
			verification = newApprovalVerification(statusReq, data, ground, actor, now, existingEvidence)
		}
		verification.Ground = ground
		verification.Source = VerificationSourceDocumentary
		verification.Outcome = VerificationOutcomeConfirmed
		verification.AdapterStatus = string(result.Status)
		verification.MissingProofs = []string{}
		verification.MissingProofDetails = nil
		verification.TerminalOutcome = terminalOutcomeForGround(ground)
		verification.Reason = "documentary evidence verified"
		verification.VerifiedBy = string(actor)
		verification.UpdatedAt = now
		items, refs := evidenceSummary(existingEvidence, ground)
		verification.EvidenceItems = items
		verification.EvidenceReferences = refs
		decision.Outcome = VerificationOutcomeConfirmed
		decision.Verification = &verification
		return decision, nil
	}
	decision.MissingProofs = missing
	decision.Outcome = VerificationOutcomeBlockedMissingProof
	if existing != nil && existing.Outcome == VerificationOutcomeRejected {
		decision.Outcome = VerificationOutcomeRejected
		decision.Rejected = true
	}
	return decision, nil
}
