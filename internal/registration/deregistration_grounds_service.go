package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

const deregistrationVerificationReadReason = "deregistration_verification_read"

type groundVerificationCall struct {
	RequestID       string
	Actor           auth.Principal
	TIN             string
	StatusReference string
	Request         DeregistrationVerificationRequest
	Now             time.Time
	Today           string
}

type groundVerificationState struct {
	Data        parentActionContext
	StatusReq   TaxpayerStatusRequest
	Existing    *DeregistrationGroundVerification
	Evidence    []GroundEvidence
	TypeClosure bool
}

func (s *Service) loadVerificationCase(ctx context.Context, tx pgx.Tx, data parentActionContext,
	statusReference string, forUpdate bool) (TaxpayerStatusRequest, error) {
	statusReq, found, err := loadTaxpayerStatusRequest(ctx, tx, statusReference, forUpdate)
	if err != nil {
		return TaxpayerStatusRequest{}, err
	}
	if !found || statusReq.Taxpayer != data.taxpayer.Reference {
		return TaxpayerStatusRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
	}
	return statusReq, nil
}

// VerifyDeregistrationGrounds captures the confirming source and evidence for
// a pending terminal deregistration or death case, returning the persisted
// verification result and any missing-proof checklist entries.
func (s *Service) VerifyDeregistrationGrounds(ctx context.Context, actor auth.Principal, requestID, tin, statusReference string,
	req DeregistrationVerificationRequest) (DeregistrationGroundVerification, error) {
	now := s.clock.Now().UTC()
	today := now.Format("2006-01-02")
	var out DeregistrationGroundVerification
	call := groundVerificationCall{
		Actor: actor, RequestID: requestID, TIN: tin, StatusReference: statusReference,
		Request: req, Now: now, Today: today,
	}
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		verification, err := s.verifyGroundsCore(ctx, tx, call)
		if err != nil {
			return err
		}
		out = verification
		return nil
	})
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	return out, nil
}

func (s *Service) verifyGroundsCore(ctx context.Context, tx pgx.Tx,
	call groundVerificationCall) (DeregistrationGroundVerification, error) {
	state, err := s.loadVerificationState(ctx, tx, call)
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	if state.StatusReq.Channel == ownerClosureChannel && state.StatusReq.Maker == string(call.Actor.ID) {
		return DeregistrationGroundVerification{}, refuse(state.Data.partyInfo.Reference, state.Data.partyInfo.Office, domain.ErrForbidden)
	}
	eval := groundContext{
		Data: state.Data, StatusReq: state.StatusReq, ExistingEvidence: state.Evidence,
		Actor: call.Actor.ID, Now: call.Now, Today: call.Today,
		TypeClosure: state.TypeClosure,
	}
	plan, err := s.planGroundVerification(ctx, tx, eval, call.Request, state.Existing)
	if err != nil {
		return DeregistrationGroundVerification{}, refuse(state.Data.partyInfo.Reference,
			state.Data.partyInfo.Office, err)
	}
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, call.Actor), call.RequestID)
	saved, err := s.persistGroundPlan(ctx, tx, eval, plan, state.Existing)
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	if state.StatusReq.Channel == ownerClosureChannel {
		if err := s.confirmOwnerClosure(ctx, tx, state, call); err != nil {
			return DeregistrationGroundVerification{}, err
		}
	}
	if err := s.hydrateVerificationArtifacts(ctx, tx, &saved); err != nil {
		return DeregistrationGroundVerification{}, err
	}
	return saved, nil
}

func (s *Service) loadVerificationState(ctx context.Context, tx pgx.Tx,
	call groundVerificationCall) (groundVerificationState, error) {
	if call.Actor.ID == "" {
		return groundVerificationState{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrForbidden)
	}
	data, err := s.loadParentActionContext(ctx, tx, call.TIN)
	if err != nil {
		return groundVerificationState{}, err
	}
	if err := s.authorizeTypeStatusMaker(call.Actor, data.partyInfo); err != nil {
		return groundVerificationState{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if _, err := lockTaxpayer(ctx, tx, data.taxpayer.Reference); err != nil {
		return groundVerificationState{}, err
	}
	statusReq, err := s.loadVerificationCase(ctx, tx, data, call.StatusReference, true)
	if err != nil {
		return groundVerificationState{}, err
	}
	scope, typeClosure, err := s.typeClosureScopeTx(ctx, tx, call.StatusReference)
	if err != nil {
		return groundVerificationState{}, err
	}
	if typeClosure && scope.StatusRequest.DecisionState != TypeStatusRequestPending {
		return groundVerificationState{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonClosureAlreadyDecided, "/request", "status request is no longer pending"))
	}
	if err := s.checkVerificationCase(statusReq, data, typeClosure); err != nil {
		return groundVerificationState{}, err
	}
	if err := validateVerificationRevision(call.Request.Revision, statusReq.TargetRevision, data); err != nil {
		return groundVerificationState{}, err
	}
	existing, found, err := loadGroundVerificationByCase(ctx, tx, call.StatusReference)
	if err != nil {
		return groundVerificationState{}, err
	}
	var existingPtr *DeregistrationGroundVerification
	if found {
		existingPtr = &existing
	}
	evidence, err := loadGroundEvidenceByCase(ctx, tx, call.StatusReference)
	if err != nil {
		return groundVerificationState{}, err
	}
	return groundVerificationState{
		Data: data, StatusReq: statusReq, Existing: existingPtr,
		Evidence: evidence, TypeClosure: typeClosure,
	}, nil
}

func (s *Service) checkVerificationCase(statusReq TaxpayerStatusRequest,
	data parentActionContext, typeClosure bool) error {
	if typeClosure {
		if statusReq.Taxpayer != data.taxpayer.Reference {
			return refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
		}
		return nil
	}
	if statusReq.DecisionState != TypeStatusRequestPending {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonClosureAlreadyDecided, "/request", "status request is no longer pending"))
	}
	if !isTerminalTaxpayerStatus(statusReq.ProposedState) {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office,
			domain.NewConflict(domain.ReasonGroundVerificationNotTerminal, "/proposed_state", "ground verification applies only to terminal cases"))
	}
	return nil
}

func (s *Service) persistGroundPlan(ctx context.Context, tx pgx.Tx, eval groundContext,
	plan groundVerificationPlan, existing *DeregistrationGroundVerification,
) (DeregistrationGroundVerification, error) {
	saved, err := saveGroundVerification(ctx, tx, plan.Verification, existing, eval.Now)
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	if err := saveGroundEvidenceInputs(ctx, tx, eval, plan.Verification.Ground,
		plan.EvidenceInputs); err != nil {
		return DeregistrationGroundVerification{}, err
	}
	if plan.Confirmation != nil {
		if err := linkConfirmationOfficials(ctx, tx, eval.StatusReq.Reference,
			plan.Verification.Ground, *plan.Confirmation, eval.Now); err != nil {
			return DeregistrationGroundVerification{}, err
		}
	}
	var before string
	if existing != nil {
		before = existing.Outcome
	}
	return saved, audit.WriteState(ctx, tx, audit.StateChange{Target: saved.Reference, Kind: "ground_verification", Action: "grounds_verified", Before: before, After: saved.Outcome, At: eval.Now})
}

func (s *Service) hydrateVerificationArtifacts(ctx context.Context, tx pgx.Tx,
	verification *DeregistrationGroundVerification) error {
	evidence, err := loadGroundEvidenceByCase(ctx, tx, verification.CaseReference)
	if err != nil {
		return err
	}
	linked, err := loadCaseLinkedParties(ctx, tx, verification.CaseReference)
	if err != nil {
		return err
	}
	verification.Evidence = evidence
	for i := range linked {
		linked[i].Name = protected.Name(linked[i].Name)
		linked[i].Identifier = protected.LastFour(linked[i].Identifier)
	}
	verification.LinkedParties = linked
	return nil
}

func validateVerificationRevision(revision *int, target int, data parentActionContext) error {
	if revision == nil {
		return nil
	}
	if *revision < 1 {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office,
			validationError(issueList{{Pointer: "/revision", Reason: "invalid", Detail: "revision must be a positive integer"}}))
	}
	if *revision != target {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
	}
	return nil
}

// DeregistrationVerificationForCase returns the retained ground verification
// for one terminal status request.
func (s *Service) DeregistrationVerificationForCase(ctx context.Context, actor auth.Principal, requestID,
	tin, statusReference string) (DeregistrationGroundVerification, error) {
	var out DeregistrationGroundVerification
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		verification, err := s.readVerificationCore(ctx, tx, actor, requestID, tin, statusReference)
		if err != nil {
			return err
		}
		out = verification
		return nil
	})
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	return out, nil
}

func (s *Service) readVerificationCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID,
	tin, statusReference string) (DeregistrationGroundVerification, error) {
	if actor.ID == "" {
		return DeregistrationGroundVerification{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrForbidden)
	}
	data, err := s.loadParentActionContext(ctx, tx, tin)
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	if err := s.authorizeDossierRead(ctx, tx, actor, data.partyInfo); err != nil {
		return DeregistrationGroundVerification{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if _, err := s.loadVerificationCase(ctx, tx, data, statusReference, false); err != nil {
		return DeregistrationGroundVerification{}, err
	}
	verification, found, err := loadGroundVerificationByCase(ctx, tx, statusReference)
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	if !found {
		return DeregistrationGroundVerification{}, refuse(data.partyInfo.Reference, data.partyInfo.Office,
			domain.ErrNotFound)
	}
	if err := s.hydrateVerificationArtifacts(ctx, tx, &verification); err != nil {
		return DeregistrationGroundVerification{}, err
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: data.partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetTaxpayerStatus, target: data.partyInfo.Reference, reason: deregistrationVerificationReadReason}); err != nil {
		return DeregistrationGroundVerification{}, err
	}
	return verification, nil
}

// ListDeregistrationVerifications returns all retained ground verifications
// for one taxpayer in append order.
func (s *Service) ListDeregistrationVerifications(ctx context.Context, actor auth.Principal, requestID,
	tin string) ([]DeregistrationGroundVerification, error) {
	var out []DeregistrationGroundVerification
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		list, listErr := s.listVerificationsCore(ctx, tx, actor, requestID, tin)
		if listErr != nil {
			return listErr
		}
		out = list
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) listVerificationsCore(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, tin string) ([]DeregistrationGroundVerification, error) {
	if actor.ID == "" {
		return nil, refuse(refusalTargetTaxpayerStatus, "", domain.ErrForbidden)
	}
	data, err := s.loadParentActionContext(ctx, tx, tin)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeDossierRead(ctx, tx, actor, data.partyInfo); err != nil {
		return nil, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	list, err := listGroundVerificationsByTaxpayer(ctx, tx, data.taxpayer.Reference)
	if err != nil {
		return nil, err
	}
	if err := s.hydrateVerificationList(ctx, tx, list); err != nil {
		return nil, err
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: data.partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetTaxpayerStatus, target: data.partyInfo.Reference, reason: deregistrationVerificationReadReason}); err != nil {
		return nil, err
	}
	return list, nil
}

func (s *Service) hydrateVerificationList(ctx context.Context, tx pgx.Tx,
	list []DeregistrationGroundVerification) error {
	for index := range list {
		if err := s.hydrateVerificationArtifacts(ctx, tx, &list[index]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) enforceTerminalGroundVerification(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, dec parentDecisionContext, now time.Time, today string) error {
	d := dec.data
	_ = requestID
	verification, found, err := loadGroundVerificationByCase(ctx, tx, dec.statusReq.Reference)
	if err != nil {
		return err
	}
	var existingPtr *DeregistrationGroundVerification
	if found {
		existingPtr = &verification
	}
	evidence, err := loadGroundEvidenceByCase(ctx, tx, dec.statusReq.Reference)
	if err != nil {
		return err
	}
	scope, typeClosure, err := s.typeClosureScopeTx(ctx, tx, dec.statusReq.Reference)
	if err != nil {
		return err
	}
	if typeClosure {
		if scope.Registration.Taxpayer != d.taxpayer.Reference {
			return refuse(d.partyInfo.Reference, d.partyInfo.Office, domain.ErrNotFound)
		}
		if scope.StatusRequest.DecisionState != TypeStatusRequestPending {
			return refuse(d.partyInfo.Reference, d.partyInfo.Office, domain.NewConflict(domain.ReasonClosureAlreadyDecided, "/request", "status request is no longer pending"))
		}
	}
	eval := groundContext{
		Data: d, StatusReq: dec.statusReq, ExistingEvidence: evidence,
		Actor: actor.ID, Now: now, Today: today, TypeClosure: typeClosure,
	}
	decision, err := s.evaluateGroundForApproval(ctx, tx, eval, existingPtr)
	if err != nil {
		return err
	}
	if decision.Outcome == VerificationOutcomeConfirmed {
		if err := checkClosureEvidence(ctx, tx, dec.statusReq, decision.Ground, evidence); err != nil {
			return refuse(d.partyInfo.Reference, d.partyInfo.Office, err)
		}
		return s.applyApprovalGroundDecision(ctx, tx, dec, decision, existingPtr, now)
	}
	if decision.Rejected {
		return refuse(d.partyInfo.Reference, d.partyInfo.Office, &VerificationOutcomeError{
			CaseReference: dec.statusReq.Reference, Outcome: VerificationOutcomeRejected,
		})
	}
	return refuse(d.partyInfo.Reference, d.partyInfo.Office, &MissingProofError{
		CaseReference: dec.statusReq.Reference,
		Ground:        decision.Ground,
		MissingProofs: append([]string(nil), decision.MissingProofs...),
	})
}

func (s *Service) applyApprovalGroundDecision(ctx context.Context, tx pgx.Tx, dec parentDecisionContext,
	decision approvalGroundDecision, existing *DeregistrationGroundVerification,
	now time.Time) error {
	if decision.Verification == nil {
		return nil
	}
	if _, err := saveGroundVerification(ctx, tx, *decision.Verification, existing, now); err != nil {
		return err
	}
	if decision.Confirmation != nil {
		if err := linkConfirmationOfficials(ctx, tx, dec.statusReq.Reference,
			decision.Ground, *decision.Confirmation, now); err != nil {
			return err
		}
	}
	return nil
}

func validateLocalGround(ctx context.Context, tx pgx.Tx, v *DeregistrationGroundVerification, req DeregistrationVerificationRequest) error {
	issues := issueList{}
	v.parseLocalReferences(req, &issues)
	if v.Ground == GroundDuplicateRecord {
		ok, err := hasSurvivor(ctx, tx, *v)
		if err != nil {
			return err
		}
		if !ok {
			issues.add("/surviving_tin", reasonNotAllowed, "a different surviving taxpayer is required")
		}
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	return nil
}

func hasSurvivor(ctx context.Context, tx pgx.Tx, v DeregistrationGroundVerification) (bool, error) {
	_, survivor, found, err := loadPartyByTIN(ctx, tx, v.SurvivingTIN)
	if err != nil {
		return false, err
	}
	return found && survivor.TIN != v.TIN && !isTerminalTaxpayerStatus(survivor.Status), nil
}
