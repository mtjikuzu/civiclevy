package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func documentReplacementReference() string {
	return documentReplacementRefPrefix + strings.ToLower(rand.Text())
}

func statutoryEventReference() string {
	return statutoryEventReferencePrefix + strings.ToLower(rand.Text())
}

func (s *Service) recordReplacementAudit(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	office, requestID, target, action, outcome, reason string) error {
	return s.audit.Write(ctx, tx, audit.Record{
		Actor:      actor.ID,
		Office:     officeOr(office, refusalOffice(actor)),
		RequestID:  requestID,
		Action:     action,
		Target:     target,
		Outcome:    outcome,
		Reason:     reason,
		Purpose:    purposeDocumentReplacement,
		Channel:    channelForActor(actor),
		TargetKind: refusalTargetDocumentReplacement,
	})
}

func (s *Service) writeReplacementHistory(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	office, target string, revision int, action, outcome, reason, basis, requestID string,
	changed []string) error {
	if changed == nil {
		changed = []string{}
	}
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target:               target,
		TargetKind:           refusalTargetDocumentReplacement,
		TargetRevision:       revision,
		Action:               action,
		Actor:                actor.ID,
		Office:               officeOr(office, refusalOffice(actor)),
		Outcome:              outcome,
		ChangedFields:        changed,
		Reason:               reason,
		Purpose:              purposeDocumentReplacement,
		BasisReference:       basis,
		Channel:              channelForActor(actor),
		CorrelationReference: requestID,
	})
}

func (s *Service) recordReplacementValidationFailure(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	office, target, requestID string, cause error) error {
	reason := refusalReason(cause)
	var validation *party.ValidationError
	if errors.As(cause, &validation) && len(validation.Issues) > 0 {
		if value := validation.Issues[0].Reason; value != "" {
			reason = value
		}
	}
	if err := s.recordReplacementAudit(ctx, tx, actor, office, requestID, target,
		ActionReplacementValidationFailed, audit.OutcomeFailed, reason); err != nil {
		return err
	}
	return s.writeReplacementHistory(ctx, tx, actor, office, target, 1,
		ActionReplacementValidationFailed, audit.OutcomeFailed, reason, "", requestID, nil)
}

func replacementResultOutcome(outcome string) string {
	if outcome == CheckOutcomePassed || outcome == ReplacementScreeningClear {
		return audit.OutcomeSuccess
	}
	return audit.OutcomeFailed
}

func (s *Service) recordReplacementScreening(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	office, target, requestID, reason string, outcome string) error {
	auditOutcome := replacementResultOutcome(outcome)
	if err := s.recordReplacementAudit(ctx, tx, actor, office, requestID, target,
		ActionReplacementScreened, auditOutcome, reason); err != nil {
		return err
	}
	return s.writeReplacementHistory(ctx, tx, actor, office, target, 1,
		ActionReplacementScreened, auditOutcome, reason, "", requestID, []string{"screening"})
}

func (s *Service) recordReplacementIdentityCheck(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	office, target, requestID string, reply checkReply) error {
	reason := reply.reason
	if reason == "" {
		reason = reply.outcome
	}
	auditOutcome := replacementResultOutcome(reply.outcome)
	if err := s.recordReplacementAudit(ctx, tx, actor, office, requestID, target,
		ActionReplacementIdentityChecked, auditOutcome, reason); err != nil {
		return err
	}
	return s.writeReplacementHistory(ctx, tx, actor, office, target, 1,
		ActionReplacementIdentityChecked, auditOutcome, reason, reply.basis, requestID,
		[]string{"identity_check"})
}

func replacementSubject(profile party.Profile, key duplicate.Key) duplicate.Subject {
	return duplicate.Subject{
		Kind:         key.Kind,
		Issuer:       key.Issuer,
		DocumentKind: key.DocumentKind,
		Number:       key.Number,
		OfficialName: joinName(profile.GivenNames, profile.FamilyName),
		BirthDate:    stringValue(profile.BirthDate),
		Locality:     physicalLocality(profile),
	}
}

func (s *Service) checkReplacementIdentity(ctx context.Context, actor auth.Principal, office, requestID,
	application string, profile party.Profile, key duplicate.Key) checkReply {
	proof := ""
	if profile.Evidence != nil {
		proof = stringValue(profile.Evidence.Reference)
	}
	check := verification{recipient: civil, purpose: "verify individual", required: true, proof: proof}
	if profile.GivenNames != nil && profile.FamilyName != nil {
		check.fields = map[string]string{
			"issuer":          key.Issuer,
			"document_kind":   key.DocumentKind,
			"document_number": key.Number,
			"official_name":   joinName(profile.GivenNames, profile.FamilyName),
			"birth_date":      stringValue(profile.BirthDate),
		}
	}
	if proof == "" {
		check.fields = nil
	}
	return s.dispatchCheck(ctx, check, CheckRequest{
		Application: application,
		Revision:    1,
		PackVersion: s.pack.Edition,
		Actor:       actor.ID,
		Office:      office,
		RequestID:   requestID,
	})
}

func (s *Service) screenReplacementCandidate(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, application, partyRef, office string, subject duplicate.Subject) (string, int, error) {
	if err := s.duplicate.RecheckTx(ctx, tx, duplicate.CheckCommand{
		Application: application, Revision: 1, Subject: subject,
		Actor: actor.ID, Office: office, RequestID: requestID,
	}); err != nil {
		if !errors.Is(err, duplicate.ErrDuplicateIdentity) {
			return "", 0, err
		}
		if auditErr := s.recordReplacementScreening(ctx, tx, actor, office, application,
			requestID, "duplicate_identity", ReplacementScreeningBlocked); auditErr != nil {
			return "", 0, auditErr
		}
		return ReplacementScreeningBlocked, 0, refuse(refusalTargetDocumentReplacement, office, err)
	}
	screening, err := s.duplicate.ScreenTx(ctx, tx, duplicate.ScreeningCommand{
		Application: application, Revision: 1, Lineage: application,
		ExcludeParty: partyRef, Subject: subject,
		Actor: actor.ID, Office: office, RequestID: requestID,
	})
	if err != nil {
		return "", 0, err
	}
	blocking := 0
	for _, candidate := range screening.Candidates {
		if candidate.Resolution == duplicate.ResolutionOpen ||
			candidate.Resolution == duplicate.ResolutionConfirmed {
			blocking++
		}
	}
	if blocking > 0 {
		if auditErr := s.recordReplacementScreening(ctx, tx, actor, office, application,
			requestID, "possible_match", ReplacementScreeningBlocked); auditErr != nil {
			return "", blocking, auditErr
		}
		return ReplacementScreeningBlocked, blocking,
			refuse(refusalTargetDocumentReplacement, office,
				domain.NewError(domain.CodeConflict, "replacement document requires duplicate review"))
	}
	if err := s.recordReplacementScreening(ctx, tx, actor, office, application,
		requestID, "clear", ReplacementScreeningClear); err != nil {
		return "", 0, err
	}
	return ReplacementScreeningClear, 0, nil
}

func createReplacementSavepoint(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "SAVEPOINT replacement_document_request"); err != nil {
		return fmt.Errorf("create replacement savepoint: %w", err)
	}
	return nil
}

func releaseReplacementSavepoint(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT replacement_document_request"); err != nil {
		return fmt.Errorf("release replacement savepoint: %w", err)
	}
	return nil
}

func rollbackReplacementSavepoint(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT replacement_document_request"); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "RELEASE SAVEPOINT replacement_document_request")
	return err
}

func replacementPersistenceError(err error) error {
	if errors.Is(err, duplicate.ErrDuplicateIdentity) {
		return err
	}
	if isUniqueViolation(err) {
		return domain.NewError(domain.CodeConflict, "a document replacement request is already pending")
	}
	return nil
}

func (s *Service) replacementValidation(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	office, target, requestID string, cause error) error {
	if err := s.recordReplacementValidationFailure(ctx, tx, actor, office, target, requestID, cause); err != nil {
		return err
	}
	return refuse(refusalTargetDocumentReplacement, office, cause)
}

func (s *Service) loadReplacementRequestTarget(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	tin, reference, requestID string) (partyRecord, TaxpayerSummary, error) {
	if !s.pack.TINRule().ValidTIN(tin) {
		cause := validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}})
		return partyRecord{}, TaxpayerSummary{}, s.replacementValidation(ctx, tx, actor,
			refusalOffice(actor), reference, requestID, cause)
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, err
	}
	if !found {
		return partyRecord{}, TaxpayerSummary{}, refuse(refusalTargetDocumentReplacement, "", domain.ErrNotFound)
	}
	if partyInfo.Kind != duplicate.KindIndividual {
		cause := validationError(issueList{{
			Pointer: "/kind", Reason: reasonNotAllowed,
			Detail: "document replacement applies only to individuals",
		}})
		return partyRecord{}, TaxpayerSummary{}, s.replacementValidation(ctx, tx, actor,
			partyInfo.Office, reference, requestID, cause)
	}
	if err := s.authorizeTypeStatusMaker(actor, partyInfo); err != nil {
		return partyRecord{}, TaxpayerSummary{}, refuse(partyInfo.Reference, partyInfo.Office, err)
	}
	if taxpayer.Status != TaxpayerStatusActive {
		cause := domain.NewError(domain.CodeConflict, "taxpayer is not active")
		return partyRecord{}, TaxpayerSummary{}, s.replacementValidation(ctx, tx, actor,
			partyInfo.Office, reference, requestID, cause)
	}
	locked, found, err := loadPartyByReference(ctx, tx, partyInfo.Reference, true)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, err
	}
	if !found {
		return partyRecord{}, TaxpayerSummary{}, refuse(refusalTargetDocumentReplacement, "", domain.ErrNotFound)
	}
	return locked, taxpayer, nil
}

func validateReplacementPartyRevision(input *int, current int) error {
	if input == nil {
		return nil
	}
	if *input < 1 {
		return validationError(issueList{{Pointer: "/revision", Reason: reasonInvalidValue,
			Detail: "revision must be a positive integer"}})
	}
	if *input != current {
		return ErrStaleRevision
	}
	return nil
}

func (s *Service) loadReplacementProposalContext(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string, partyInfo partyRecord, input DocumentReplacementProposalRequest,
	today string) (party.Profile, parsedDocumentReplacement, duplicate.Reservation, error) {
	if err := validateReplacementPartyRevision(input.Revision, partyInfo.Revision); err != nil {
		return party.Profile{}, parsedDocumentReplacement{}, duplicate.Reservation{},
			s.replacementValidation(ctx, tx, actor, partyInfo.Office, reference, requestID, err)
	}
	profile, found, err := loadPartyProfile(ctx, tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return party.Profile{}, parsedDocumentReplacement{}, duplicate.Reservation{}, err
	}
	if !found {
		return party.Profile{}, parsedDocumentReplacement{}, duplicate.Reservation{},
			fmt.Errorf("party profile missing for %s revision %d", partyInfo.Reference, partyInfo.Revision)
	}
	active, found, err := s.duplicate.ActivePartyIdentityTx(ctx, tx, partyInfo.Reference, true)
	if err != nil {
		return party.Profile{}, parsedDocumentReplacement{}, duplicate.Reservation{}, err
	}
	if !found || active.State != duplicate.StateActive || active.Key.Kind != duplicate.KindIndividual {
		cause := domain.NewError(domain.CodeConflict, "active verified identity document not found")
		return party.Profile{}, parsedDocumentReplacement{}, duplicate.Reservation{},
			s.replacementValidation(ctx, tx, actor, partyInfo.Office, reference, requestID, cause)
	}
	pending, err := pendingDocumentReplacement(ctx, tx, partyInfo.Reference)
	if err != nil {
		return party.Profile{}, parsedDocumentReplacement{}, duplicate.Reservation{}, err
	}
	if pending {
		cause := domain.NewError(domain.CodeConflict, "a document replacement request is already pending")
		return party.Profile{}, parsedDocumentReplacement{}, duplicate.Reservation{},
			s.replacementValidation(ctx, tx, actor, partyInfo.Office, reference, requestID, cause)
	}
	parsed, err := validReplacementProposal(input, s.pack, today, profile)
	if err != nil {
		return party.Profile{}, parsedDocumentReplacement{}, duplicate.Reservation{},
			s.replacementValidation(ctx, tx, actor, partyInfo.Office, reference, requestID, err)
	}
	if parsed.Key == active.Key {
		cause := validationError(issueList{{
			Pointer: candidatePointer, Reason: reasonNotAllowed,
			Detail: "candidate document must differ from the current verified document",
		}})
		return party.Profile{}, parsedDocumentReplacement{}, duplicate.Reservation{},
			s.replacementValidation(ctx, tx, actor, partyInfo.Office, reference, requestID, cause)
	}
	return profile, parsed, active, nil
}

func (s *Service) checkAndScreenReplacement(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string, partyInfo partyRecord, parsed parsedDocumentReplacement) (string, int, checkReply, error) {
	subject := replacementSubject(parsed.Profile, parsed.Key)
	outcome, count, err := s.screenReplacementCandidate(ctx, tx, actor, requestID,
		reference, partyInfo.Reference, partyInfo.Office, subject)
	if err != nil {
		return "", 0, checkReply{}, err
	}
	reply := s.checkReplacementIdentity(ctx, actor, partyInfo.Office, requestID, reference,
		parsed.Profile, parsed.Key)
	if err := s.recordReplacementIdentityCheck(ctx, tx, actor, partyInfo.Office, reference, requestID, reply); err != nil {
		return "", 0, checkReply{}, err
	}
	if reply.outcome != CheckOutcomePassed {
		cause := domain.NewError(domain.CodeConflict, "replacement identity verification did not pass")
		return "", 0, reply, s.replacementValidation(ctx, tx, actor, partyInfo.Office,
			reference, requestID, cause)
	}
	return outcome, count, reply, nil
}

func (s *Service) persistReplacementRows(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string, partyInfo partyRecord, taxpayer TaxpayerSummary,
	subject duplicate.Subject, event StatutoryEvent, request DocumentReplacementRequest) error {
	if _, err := s.duplicate.ReserveTx(ctx, tx, duplicate.ReservationCommand{
		Application: reference, Revision: 1, Lineage: reference,
		Party: partyInfo.Reference, Subject: subject,
		Actor: actor.ID, Office: partyInfo.Office, RequestID: requestID,
	}); err != nil {
		return err
	}
	if err := insertStatutoryEvent(ctx, tx, event, taxpayer.Reference, partyInfo.Office, s.pack.Edition); err != nil {
		return err
	}
	return insertDocumentReplacement(ctx, tx, request)
}

func (s *Service) storeReplacementRequest(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string, partyInfo partyRecord, taxpayer TaxpayerSummary,
	subject duplicate.Subject, event StatutoryEvent, request DocumentReplacementRequest) error {
	if err := createReplacementSavepoint(ctx, tx); err != nil {
		return err
	}
	err := s.persistReplacementRows(ctx, tx, actor, requestID, reference, partyInfo, taxpayer,
		subject, event, request)
	if err != nil {
		if rbErr := rollbackReplacementSavepoint(ctx, tx); rbErr != nil {
			return errors.Join(err, rbErr)
		}
		businessErr := replacementPersistenceError(err)
		if businessErr == nil {
			return err
		}
		return s.replacementValidation(ctx, tx, actor, partyInfo.Office, reference, requestID, businessErr)
	}
	if err := releaseReplacementSavepoint(ctx, tx); err != nil {
		return err
	}
	if err := s.recordReplacementAudit(ctx, tx, actor, partyInfo.Office, requestID,
		reference, ActionReplacementRequested, audit.OutcomeSuccess, request.Reason); err != nil {
		return err
	}
	return s.writeReplacementHistory(ctx, tx, actor, partyInfo.Office, reference, 1,
		ActionReplacementRequested, audit.OutcomeSuccess, request.Reason, event.Reference, requestID,
		[]string{"statutory_event", "candidate_document"})
}

func (s *Service) requestDocumentReplacementCore(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, tin string, input DocumentReplacementProposalRequest, now time.Time, today string) (DocumentReplacementRequest, error) {
	reference := documentReplacementReference()
	if actor.ID == "" {
		return DocumentReplacementRequest{}, refuse(refusalTargetDocumentReplacement, "", domain.ErrForbidden)
	}
	partyInfo, taxpayer, err := s.loadReplacementRequestTarget(ctx, tx, actor, tin, reference, requestID)
	if err != nil {
		return DocumentReplacementRequest{}, err
	}
	profile, parsed, active, err := s.loadReplacementProposalContext(ctx, tx, actor, requestID, reference,
		partyInfo, input, today)
	if err != nil {
		return DocumentReplacementRequest{}, err
	}
	outcome, count, reply, err := s.checkAndScreenReplacement(ctx, tx, actor, requestID, reference,
		partyInfo, parsed)
	if err != nil {
		return DocumentReplacementRequest{}, err
	}
	event := StatutoryEvent{
		Reference: statutoryEventReference(), Party: partyInfo.Reference,
		Type: parsed.Event.Type, Reason: parsed.Event.Reason, EventDate: parsed.Event.EventDate,
		EvidenceReferences: parsed.Event.EvidenceReferences,
		AuthenticatedBy:    string(actor.ID), RecordedAt: now,
	}
	request := DocumentReplacementRequest{
		Reference: reference, Party: partyInfo.Reference, Taxpayer: taxpayer.Reference, TIN: tin,
		StatutoryEvent: event, PreviousIdentity: active.Reference,
		PreviousDocument: documentKeyFromDuplicate(active.Key, ""),
		CandidateDocument: DocumentKey{
			Kind: parsed.Key.Kind, Issuer: parsed.Key.Issuer,
			DocumentKind: parsed.Key.DocumentKind, Number: parsed.Key.Number,
			DocumentExpiry: parsed.Expiry,
		},
		OfficialName: joinName(profile.GivenNames, profile.FamilyName),
		BirthDate:    stringValue(profile.BirthDate), Locality: physicalLocality(profile),
		Revision: 1, TargetPartyRevision: partyInfo.Revision, Reason: parsed.Reason,
		Requester: string(actor.ID), Office: partyInfo.Office,
		DecisionState: DocumentReplacementPending,
		Screening:     DocumentScreening{Outcome: outcome, Candidates: count},
		IdentityCheck: DocumentIdentityCheck{
			Outcome: reply.outcome, Reason: reply.reason, BasisReference: reply.basis,
		},
		CreatedAt: now, UpdatedAt: now,
	}
	subject := replacementSubject(parsed.Profile, parsed.Key)
	if err := s.storeReplacementRequest(ctx, tx, actor, requestID, reference, partyInfo, taxpayer,
		subject, event, request); err != nil {
		return DocumentReplacementRequest{}, err
	}
	return request, nil
}

// RequestDocumentReplacement records an authenticated statutory event and a
// pending candidate document replacement. The active key is not changed until
// an independent checker approves the request.
func (s *Service) RequestDocumentReplacement(ctx context.Context, actor auth.Principal, requestID, tin string,
	input DocumentReplacementProposalRequest) (DocumentReplacementRequest, error) {
	now := s.clock.Now().UTC()
	today := now.Format(time.DateOnly)
	var out DocumentReplacementRequest
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		req, err := s.requestDocumentReplacementCore(ctx, tx, actor, requestID, tin, input, now, today)
		if err == nil {
			out = req
			return nil
		}
		var ref refusal
		if !errors.As(err, &ref) {
			return err
		}
		if !ref.skipAudit {
			office := ref.office
			if office == "" {
				office = refusalOffice(actor)
			}
			if auditErr := s.recordActionFailedChannel(ctx, tx, actor.ID, channelForActor(actor),
				office, requestID, purposeDocumentReplacement, refusalTargetDocumentReplacement,
				refusalReason(ref.cause)); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return DocumentReplacementRequest{}, err
	}
	if outcomeErr != nil {
		return DocumentReplacementRequest{}, outcomeErr
	}
	return out, nil
}

func (s *Service) loadReplacementDecisionContext(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	actorOffice, tin, reference string) (partyRecord, DocumentReplacementRequest, error) {
	if !s.pack.TINRule().ValidTIN(tin) {
		return partyRecord{}, DocumentReplacementRequest{},
			refuse(refusalTargetDocumentReplacement, actorOffice,
				validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}))
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return partyRecord{}, DocumentReplacementRequest{}, err
	}
	if !found {
		return partyRecord{}, DocumentReplacementRequest{},
			refuse(refusalTargetDocumentReplacement, actorOffice, domain.ErrNotFound)
	}
	partyInfo, found, err = loadPartyByReference(ctx, tx, partyInfo.Reference, true)
	if err != nil {
		return partyRecord{}, DocumentReplacementRequest{}, err
	}
	if !found {
		return partyRecord{}, DocumentReplacementRequest{},
			refuse(refusalTargetDocumentReplacement, actorOffice, domain.ErrNotFound)
	}
	req, found, err := loadDocumentReplacement(ctx, tx, reference, true)
	if err != nil {
		return partyRecord{}, DocumentReplacementRequest{}, err
	}
	if !found || req.Party != partyInfo.Reference || req.Taxpayer != taxpayer.Reference {
		return partyRecord{}, DocumentReplacementRequest{},
			refuse(refusalTargetDocumentReplacement, partyInfo.Office, domain.ErrNotFound)
	}
	if err := s.authorizeChecker(actor, Application{Office: partyInfo.Office},
		[]domain.PrincipalID{domain.PrincipalID(req.Requester)}); err != nil {
		return partyRecord{}, DocumentReplacementRequest{},
			refuse(partyInfo.Reference, partyInfo.Office, err)
	}
	return partyInfo, req, nil
}

func parseReplacementDecision(input DocumentReplacementDecisionRequest, req DocumentReplacementRequest) (string, error) {
	issues := issueList{}
	if input.Revision != nil {
		if *input.Revision < 1 {
			issues.add("/revision", reasonInvalidValue, "revision must be a positive integer")
		} else if *input.Revision != req.Revision {
			return "", ErrStaleRevision
		}
	}
	reason := parseRequiredReason(input.Reason, &issues)
	if len(issues) > 0 {
		return "", validationError(issues)
	}
	return reason, nil
}

func (s *Service) rejectDocumentReplacementCore(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, partyInfo partyRecord, req DocumentReplacementRequest, reason string,
	now time.Time) (DocumentReplacementRequest, error) {
	if req.DecisionState != DocumentReplacementPending {
		return DocumentReplacementRequest{}, refuse(refusalTargetDocumentReplacement,
			partyInfo.Office, ErrStateConflict)
	}
	if _, err := s.duplicate.ReleaseApplicationTx(ctx, tx, duplicate.TransitionCommand{
		Application: req.Reference, Revision: req.Revision, Reason: reason,
		Actor: actor.ID, Office: partyInfo.Office, RequestID: requestID,
	}); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return DocumentReplacementRequest{}, err
	}
	req.DecisionState = DocumentReplacementRejected
	req.DecidedBy = string(actor.ID)
	req.DecidedAt = &now
	req.DecisionReason = reason
	req.UpdatedAt = now
	updated, err := saveDocumentReplacement(ctx, tx, req, now)
	if err != nil {
		return DocumentReplacementRequest{}, err
	}
	if !updated {
		return DocumentReplacementRequest{}, refuse(refusalTargetDocumentReplacement,
			partyInfo.Office, ErrStateConflict)
	}
	if err := s.recordReplacementAudit(ctx, tx, actor, partyInfo.Office, requestID,
		req.Reference, ActionReplacementRejected, audit.OutcomeSuccess, reason); err != nil {
		return DocumentReplacementRequest{}, err
	}
	if err := s.writeReplacementHistory(ctx, tx, actor, partyInfo.Office, req.Reference, req.Revision,
		ActionReplacementRejected, audit.OutcomeSuccess, reason, req.StatutoryEvent.Reference,
		requestID, []string{"decision_state"}); err != nil {
		return DocumentReplacementRequest{}, err
	}
	return req, nil
}

func (s *Service) validateApprovalPreviousIdentity(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, partyInfo partyRecord, req DocumentReplacementRequest) error {
	active, found, err := s.duplicate.ActivePartyIdentityTx(ctx, tx, partyInfo.Reference, true)
	if err != nil {
		return err
	}
	previousKey := duplicate.Key{
		Kind: req.PreviousDocument.Kind, Issuer: req.PreviousDocument.Issuer,
		DocumentKind: req.PreviousDocument.DocumentKind, Number: req.PreviousDocument.Number,
	}
	if found && active.Reference == req.PreviousIdentity && active.Key == previousKey {
		return nil
	}
	cause := domain.NewError(domain.CodeConflict, "active verified document changed before approval")
	return s.replacementValidation(ctx, tx, actor, partyInfo.Office, req.Reference, requestID, cause)
}

func storedReplacementProposalInput(req DocumentReplacementRequest) DocumentReplacementProposalRequest {
	input := DocumentReplacementProposalRequest{
		StatutoryEvent: &StatutoryEventProposal{
			Type: &req.StatutoryEvent.Type, EvidenceReferences: req.StatutoryEvent.EvidenceReferences,
			EventDate: &req.StatutoryEvent.EventDate, Reason: &req.StatutoryEvent.Reason,
		},
		Candidate: &party.Identity{
			DocumentKind:   &req.CandidateDocument.DocumentKind,
			IssuingCountry: &req.CandidateDocument.Issuer,
			DocumentNumber: &req.CandidateDocument.Number,
		},
		Reason: &req.Reason,
	}
	if req.CandidateDocument.DocumentExpiry != "" {
		input.Candidate.DocumentExpiry = &req.CandidateDocument.DocumentExpiry
	}
	return input
}

func (s *Service) validateStoredCandidate(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, partyInfo partyRecord, req DocumentReplacementRequest,
	today string) (parsedDocumentReplacement, error) {
	profile, found, err := loadPartyProfile(ctx, tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return parsedDocumentReplacement{}, err
	}
	if !found {
		return parsedDocumentReplacement{}, fmt.Errorf("party profile missing for %s revision %d",
			partyInfo.Reference, partyInfo.Revision)
	}
	parsed, err := validReplacementProposal(storedReplacementProposalInput(req), s.pack, today, profile)
	if err != nil {
		return parsedDocumentReplacement{}, s.replacementValidation(ctx, tx, actor,
			partyInfo.Office, req.Reference, requestID, err)
	}
	active, found, err := s.duplicate.ActivePartyIdentityTx(ctx, tx, partyInfo.Reference, false)
	if err != nil {
		return parsedDocumentReplacement{}, err
	}
	if found && parsed.Key == active.Key {
		cause := validationError(issueList{{
			Pointer: candidatePointer, Reason: reasonNotAllowed,
			Detail: "candidate document must differ from the current verified document",
		}})
		return parsedDocumentReplacement{}, s.replacementValidation(ctx, tx, actor,
			partyInfo.Office, req.Reference, requestID, cause)
	}
	storedKey := duplicate.Key{
		Kind: req.CandidateDocument.Kind, Issuer: req.CandidateDocument.Issuer,
		DocumentKind: req.CandidateDocument.DocumentKind, Number: req.CandidateDocument.Number,
	}
	if parsed.Key != storedKey {
		cause := domain.NewError(domain.CodeConflict, "stored candidate document does not match request")
		return parsedDocumentReplacement{}, s.replacementValidation(ctx, tx, actor,
			partyInfo.Office, req.Reference, requestID, cause)
	}
	return parsed, nil
}

func (s *Service) validateReplacementApproval(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, partyInfo partyRecord, req DocumentReplacementRequest,
	today string) (parsedDocumentReplacement, error) {
	if err := validateStoredStatutoryEvent(req.StatutoryEvent, partyInfo.Reference, s.pack); err != nil {
		return parsedDocumentReplacement{}, s.replacementValidation(ctx, tx, actor,
			partyInfo.Office, req.Reference, requestID, err)
	}
	if err := s.validateApprovalPreviousIdentity(ctx, tx, actor, requestID, partyInfo, req); err != nil {
		return parsedDocumentReplacement{}, err
	}
	return s.validateStoredCandidate(ctx, tx, actor, requestID, partyInfo, req, today)
}

func (s *Service) rerunReplacementChecks(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, partyInfo partyRecord, req *DocumentReplacementRequest,
	parsed parsedDocumentReplacement, now time.Time) error {
	subject := replacementSubject(parsed.Profile, parsed.Key)
	outcome, count, screenErr := s.screenReplacementCandidate(ctx, tx, actor, requestID,
		req.Reference, partyInfo.Reference, partyInfo.Office, subject)
	if outcome != "" {
		req.Screening = DocumentScreening{Outcome: outcome, Candidates: count}
	}
	if screenErr != nil {
		if outcome == "" {
			return screenErr
		}
		if _, saveErr := saveDocumentReplacement(ctx, tx, *req, now); saveErr != nil {
			return saveErr
		}
		return screenErr
	}
	reply := s.checkReplacementIdentity(ctx, actor, partyInfo.Office, requestID, req.Reference,
		parsed.Profile, parsed.Key)
	req.IdentityCheck = DocumentIdentityCheck{
		Outcome: reply.outcome, Reason: reply.reason, BasisReference: reply.basis,
	}
	if err := s.recordReplacementIdentityCheck(ctx, tx, actor, partyInfo.Office, req.Reference,
		requestID, reply); err != nil {
		return err
	}
	if reply.outcome == CheckOutcomePassed {
		return nil
	}
	if _, saveErr := saveDocumentReplacement(ctx, tx, *req, now); saveErr != nil {
		return saveErr
	}
	cause := domain.NewError(domain.CodeConflict, "replacement identity verification did not pass")
	return s.replacementValidation(ctx, tx, actor, partyInfo.Office, req.Reference, requestID, cause)
}

func (s *Service) swapActiveIdentity(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, partyInfo partyRecord, req DocumentReplacementRequest,
	parsed parsedDocumentReplacement, reason string, now time.Time) (string, string, int, error) {
	archived, err := s.duplicate.ArchivePartyTx(ctx, tx, duplicate.TransitionCommand{
		Party: partyInfo.Reference, Reason: reason, Actor: actor.ID,
		Office: partyInfo.Office, RequestID: requestID,
	})
	if err != nil {
		return "", "", 0, err
	}
	confirmed, err := s.duplicate.ConfirmPartyTx(ctx, tx, duplicate.PartyCommand{
		Application: req.Reference, Revision: req.Revision, Party: partyInfo.Reference,
		Actor: actor.ID, Office: partyInfo.Office, RequestID: requestID,
	})
	if err != nil {
		return "", "", 0, err
	}
	nextRevision := partyInfo.Revision + 1
	if err := insertPartyProfile(ctx, tx, partyInfo.Reference, nextRevision, parsed.Profile, now); err != nil {
		return "", "", 0, err
	}
	updated, err := updatePartyProfileRevision(ctx, tx, partyInfo.Reference, partyInfo.Revision,
		nextRevision, partyInfo.DisplayName, "", now)
	if err != nil {
		return "", "", 0, err
	}
	if !updated {
		return "", "", 0, ErrProfileSuperseded
	}
	return archived.Reference, confirmed.Reference, nextRevision, nil
}

func (s *Service) recordReplacementApproval(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, partyInfo partyRecord, req DocumentReplacementRequest, reason string,
	nextRevision int) error {
	if err := s.recordReplacementAudit(ctx, tx, actor, partyInfo.Office, requestID,
		req.Reference, ActionReplacementApproved, audit.OutcomeSuccess, reason); err != nil {
		return err
	}
	if err := s.writeReplacementHistory(ctx, tx, actor, partyInfo.Office, req.Reference, req.Revision,
		ActionReplacementApproved, audit.OutcomeSuccess, reason, req.StatutoryEvent.Reference,
		requestID, []string{"decision_state"}); err != nil {
		return err
	}
	if err := s.recordReplacementAudit(ctx, tx, actor, partyInfo.Office, requestID,
		partyInfo.Reference, ActionReplacementKeySwapped, audit.OutcomeSuccess, reason); err != nil {
		return err
	}
	return s.writeReplacementHistory(ctx, tx, actor, partyInfo.Office, partyInfo.Reference,
		nextRevision, ActionReplacementKeySwapped, audit.OutcomeSuccess, reason,
		req.StatutoryEvent.Reference, requestID, []string{"identity"})
}

func (s *Service) approveDocumentReplacementCore(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, partyInfo partyRecord, req DocumentReplacementRequest, reason string,
	now time.Time, today string) (DocumentReplacementRequest, error) {
	if req.DecisionState != DocumentReplacementPending {
		return DocumentReplacementRequest{}, refuse(refusalTargetDocumentReplacement,
			partyInfo.Office, ErrStateConflict)
	}
	parsed, err := s.validateReplacementApproval(ctx, tx, actor, requestID, partyInfo, req, today)
	if err != nil {
		return DocumentReplacementRequest{}, err
	}
	if err := s.rerunReplacementChecks(ctx, tx, actor, requestID, partyInfo, &req, parsed, now); err != nil {
		return DocumentReplacementRequest{}, err
	}
	archivedRef, swappedRef, nextRevision, err := s.swapActiveIdentity(ctx, tx, actor, requestID,
		partyInfo, req, parsed, reason, now)
	if err != nil {
		return DocumentReplacementRequest{}, err
	}
	req.DecisionState = DocumentReplacementApproved
	req.DecidedBy = string(actor.ID)
	req.DecidedAt = &now
	req.DecisionReason = reason
	req.SwappedIdentity = swappedRef
	req.ArchivedIdentity = archivedRef
	req.UpdatedAt = now
	saved, err := saveDocumentReplacement(ctx, tx, req, now)
	if err != nil {
		return DocumentReplacementRequest{}, err
	}
	if !saved {
		return DocumentReplacementRequest{}, ErrStateConflict
	}
	if err := s.recordReplacementApproval(ctx, tx, actor, requestID, partyInfo, req, reason, nextRevision); err != nil {
		return DocumentReplacementRequest{}, err
	}
	return req, nil
}

func validateStoredStatutoryEvent(event StatutoryEvent, partyRef string, pack *countrypack.Pack) error {
	issues := issueList{}
	if event.Reference == "" || event.Party != partyRef {
		issues.add(statutoryEventPointer, reasonNotAllowed, "statutory event does not belong to this individual")
	}
	if !isAllowedStatutoryEventType(event.Type) {
		issues.add(statutoryEventPointer+"/type", "unknown_code", "must be a supported statutory event type")
	}
	if strings.TrimSpace(event.AuthenticatedBy) == "" {
		issues.add(statutoryEventPointer, reasonMissing, "statutory event must be authenticated")
	}
	if len(event.EvidenceReferences) == 0 {
		issues.add(statutoryEvidencePointer, reasonMissing, "statutory event evidence is required")
	}
	for _, evidence := range event.EvidenceReferences {
		if !validEvidenceReference(strings.TrimSpace(evidence), pack) {
			issues.add(statutoryEvidencePointer, reasonInvalidFormat,
				"evidence references must be 8 to 32 letters or digits")
			break
		}
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	return nil
}

func (s *Service) executeDocumentReplacementDecision(ctx context.Context, actor auth.Principal, requestID string,
	fn func(context.Context, pgx.Tx) (DocumentReplacementRequest, error)) (DocumentReplacementRequest, error) {
	var out DocumentReplacementRequest
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		req, err := fn(ctx, tx)
		if err == nil {
			out = req
			return nil
		}
		var ref refusal
		if !errors.As(err, &ref) {
			return err
		}
		if !ref.skipAudit {
			office := ref.office
			if office == "" {
				office = refusalOffice(actor)
			}
			if auditErr := s.recordActionFailedChannel(ctx, tx, actor.ID, channelForActor(actor),
				office, requestID, purposeDocumentReplacement, refusalTargetDocumentReplacement,
				refusalReason(ref.cause)); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return DocumentReplacementRequest{}, err
	}
	if outcomeErr != nil {
		return DocumentReplacementRequest{}, outcomeErr
	}
	return out, nil
}

func (s *Service) decideDocumentReplacement(ctx context.Context, actor auth.Principal, requestID,
	tin, reference string, input DocumentReplacementDecisionRequest, approve bool) (DocumentReplacementRequest, error) {
	now := s.clock.Now().UTC()
	today := now.Format(time.DateOnly)
	return s.executeDocumentReplacementDecision(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (DocumentReplacementRequest, error) {
		partyInfo, req, err := s.loadReplacementDecisionContext(ctx, tx, actor, refusalOffice(actor), tin, reference)
		if err != nil {
			return DocumentReplacementRequest{}, err
		}
		reason, err := parseReplacementDecision(input, req)
		if err != nil {
			return DocumentReplacementRequest{}, s.replacementValidation(ctx, tx, actor,
				partyInfo.Office, req.Reference, requestID, err)
		}
		if !approve {
			return s.rejectDocumentReplacementCore(ctx, tx, actor, requestID, partyInfo, req, reason, now)
		}
		return s.approveDocumentReplacementCore(ctx, tx, actor, requestID, partyInfo, req, reason, now, today)
	})
}

// ApproveDocumentReplacement reruns duplicate screening and identity checks,
// then swaps the active verified key and archives the previous document.
func (s *Service) ApproveDocumentReplacement(ctx context.Context, actor auth.Principal, requestID, tin, reference string,
	input DocumentReplacementDecisionRequest) (DocumentReplacementRequest, error) {
	return s.decideDocumentReplacement(ctx, actor, requestID, tin, reference, input, true)
}

// RejectDocumentReplacement records an independent checker rejection and
// releases the pending candidate reservation without changing the active key.
func (s *Service) RejectDocumentReplacement(ctx context.Context, actor auth.Principal, requestID, tin, reference string,
	input DocumentReplacementDecisionRequest) (DocumentReplacementRequest, error) {
	return s.decideDocumentReplacement(ctx, actor, requestID, tin, reference, input, false)
}

func (s *Service) authorizeReplacementRead(actor auth.Principal, partyInfo partyRecord) error {
	if partyInfo.Owner != "" && actor.ID == domain.PrincipalID(partyInfo.Owner) {
		return nil
	}
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if actor.HasRole(auth.RoleApplicant) {
		return domain.ErrNotFound
	}
	if !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) || !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if string(actor.Office) != partyInfo.Office {
		return domain.ErrNotFound
	}
	return nil
}

// ListDocumentReplacements returns the replacement requests for a party to an
// owner or scoped staff in the serving office.
func (s *Service) ListDocumentReplacements(ctx context.Context, actor auth.Principal, requestID, tin string) ([]DocumentReplacementRequest, error) {
	var out []DocumentReplacementRequest
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !s.pack.TINRule().ValidTIN(tin) {
			outcomeErr = validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}})
			return s.recordReadDenied(ctx, tx, actor, refusalOffice(actor), requestID,
				audit.PurposeReadDetail, refusalTargetDocumentReplacement, "validation_failed")
		}
		partyInfo, _, found, err := loadPartyByTIN(ctx, tx, tin)
		if err != nil {
			return err
		}
		if !found {
			outcomeErr = domain.ErrNotFound
			return s.recordReadDenied(ctx, tx, actor, refusalOffice(actor), requestID,
				audit.PurposeReadDetail, refusalTargetDocumentReplacement, "not_found")
		}
		if err := s.authorizeReplacementRead(actor, partyInfo); err != nil {
			outcomeErr = err
			return s.recordReadDenied(ctx, tx, actor, officeOr(partyInfo.Office, refusalOffice(actor)),
				requestID, audit.PurposeReadDetail, refusalTargetDocumentReplacement, refusalReason(err))
		}
		list, err := listDocumentReplacements(ctx, tx, partyInfo.Reference)
		if err != nil {
			return err
		}
		if err := s.recordRead(ctx, tx, actor, partyInfo.Office, requestID, audit.PurposeReadDetail,
			refusalTargetDocumentReplacement, partyInfo.Reference, "document_replacement_read"); err != nil {
			return err
		}
		out = list
		return nil
	})
	if err != nil {
		return nil, err
	}
	if outcomeErr != nil {
		return nil, outcomeErr
	}
	return out, nil
}
