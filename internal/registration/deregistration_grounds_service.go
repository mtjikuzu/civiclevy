package registration

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	deregistrationVerificationReadReason = "deregistration_verification_read"
	deregistrationBlockedReasonPrefix    = "missing mandatory proof: "
)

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
func (s *Service) VerifyDeregistrationGrounds(ctx context.Context, actor auth.Principal, _ string,
	tin, statusReference string, req DeregistrationVerificationRequest) (DeregistrationGroundVerification, error) {
	now := s.clock.Now().UTC()
	today := now.Format("2006-01-02")
	var out DeregistrationGroundVerification
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		verification, err := s.verifyGroundsCore(ctx, tx, actor, tin, statusReference, req, now, today)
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

func (s *Service) verifyGroundsCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, tin,
	statusReference string, req DeregistrationVerificationRequest, now time.Time,
	today string) (DeregistrationGroundVerification, error) {
	if actor.ID == "" {
		return DeregistrationGroundVerification{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrForbidden)
	}
	data, err := s.loadParentActionContext(ctx, tx, tin)
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	if err := s.authorizeTypeStatusMaker(actor, data.partyInfo); err != nil {
		return DeregistrationGroundVerification{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if _, err := lockTaxpayer(ctx, tx, data.taxpayer.Reference); err != nil {
		return DeregistrationGroundVerification{}, err
	}
	statusReq, err := s.loadVerificationCase(ctx, tx, data, statusReference, true)
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	if statusReq.DecisionState != TypeStatusRequestPending {
		return DeregistrationGroundVerification{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
	}
	if !isTerminalTaxpayerStatus(statusReq.ProposedState) {
		return DeregistrationGroundVerification{}, refuse(data.partyInfo.Reference, data.partyInfo.Office,
			domain.NewError(domain.CodeConflict, "ground verification applies only to terminal cases"))
	}
	if err := validateVerificationRevision(req.Revision, statusReq.TargetRevision, data); err != nil {
		return DeregistrationGroundVerification{}, err
	}
	existing, found, err := loadGroundVerificationByCase(ctx, tx, statusReference)
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	var existingPtr *DeregistrationGroundVerification
	if found {
		existingPtr = &existing
	}
	planned, err := planDeregistrationVerification(data, statusReq, req, actor.ID, now, today, existingPtr)
	if err != nil {
		return DeregistrationGroundVerification{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	saved, err := saveGroundVerification(ctx, tx, planned, existingPtr, now)
	if err != nil {
		return DeregistrationGroundVerification{}, err
	}
	return saved, nil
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
	if err := s.authorizeTaxChoiceRead(actor, data.partyInfo); err != nil {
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
	if err := s.recordRead(ctx, tx, actor, data.partyInfo.Office, requestID,
		audit.PurposeReadDetail, refusalTargetTaxpayerStatus, data.partyInfo.Reference,
		deregistrationVerificationReadReason); err != nil {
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
		if actor.ID == "" {
			return refuse(refusalTargetTaxpayerStatus, "", domain.ErrForbidden)
		}
		data, err := s.loadParentActionContext(ctx, tx, tin)
		if err != nil {
			return err
		}
		if err := s.authorizeTaxChoiceRead(actor, data.partyInfo); err != nil {
			return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
		}
		list, listErr := listGroundVerificationsByTaxpayer(ctx, tx, data.taxpayer.Reference)
		if listErr != nil {
			return listErr
		}
		if err := s.recordRead(ctx, tx, actor, data.partyInfo.Office, requestID,
			audit.PurposeReadDetail, refusalTargetTaxpayerStatus, data.partyInfo.Reference,
			deregistrationVerificationReadReason); err != nil {
			return err
		}
		out = list
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) enforceTerminalGroundVerification(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, dec parentDecisionContext, now time.Time, today string) error {
	d := dec.data
	verification, found, err := loadGroundVerificationByCase(ctx, tx, dec.statusReq.Reference)
	if err != nil {
		return err
	}
	if !found {
		planned, planErr := planDeregistrationVerification(d, dec.statusReq,
			legacyVerificationRequest(d, dec.statusReq), actor.ID, now, today, nil)
		if planErr != nil {
			return refuse(d.partyInfo.Reference, d.partyInfo.Office, planErr)
		}
		saved, saveErr := saveGroundVerification(ctx, tx, planned, nil, now)
		if saveErr != nil {
			return saveErr
		}
		verification = saved
	}
	return s.requireConfirmedVerification(ctx, tx, actor, requestID, dec, verification, now)
}

func (s *Service) requireConfirmedVerification(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, dec parentDecisionContext, verification DeregistrationGroundVerification, now time.Time) error {
	d := dec.data
	switch verification.Outcome {
	case VerificationOutcomeConfirmed:
		return nil
	case VerificationOutcomeBlockedMissingProof:
		return s.recordGroundProofBlocked(ctx, tx, actor, requestID, dec, verification, now)
	default:
		return refuse(d.partyInfo.Reference, d.partyInfo.Office, &VerificationOutcomeError{
			CaseReference: verification.CaseReference,
			Outcome:       verification.Outcome,
		})
	}
}

func (s *Service) recordGroundProofBlocked(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, dec parentDecisionContext, verification DeregistrationGroundVerification, now time.Time) error {
	d := dec.data
	if err := updateTaxpayerStatusRequestVerification(ctx, tx, dec.statusReq.Reference,
		verification.Outcome, verification.MissingProofs, now); err != nil {
		return err
	}
	blockedReason := deregistrationBlockedReasonPrefix + strings.Join(verification.MissingProofs, ", ")
	if err := s.writeHistory(ctx, tx, d.taxpayer.Reference, dec.revision,
		ActionTaxpayerClosureBlocked, actor.ID, d.partyInfo.Office, dec.state, dec.state,
		[]string{}, blockedReason, purposeTaxpayerStatus, channelStaff, requestID); err != nil {
		return err
	}
	if err := s.recordTaxpayerStatusDecision(ctx, tx, d.taxpayer.Reference, dec.revision,
		DecisionClosureBlocked, actor.ID, d.partyInfo.Office, blockedReason, now); err != nil {
		return err
	}
	return refuse(d.partyInfo.Reference, d.partyInfo.Office, &MissingProofError{
		CaseReference: verification.CaseReference,
		Ground:        verification.Ground,
		MissingProofs: append([]string(nil), verification.MissingProofs...),
	})
}

func verificationPlanFromProposal(data parentActionContext, statusReq *TaxpayerStatusRequest,
	req *DeregistrationVerificationRequest, actor domain.PrincipalID, now time.Time,
	today string) (DeregistrationGroundVerification, error) {
	verificationReq := legacyVerificationRequest(data, *statusReq)
	if req != nil {
		verificationReq = *req
	}
	return planDeregistrationVerification(data, *statusReq, verificationReq, actor, now, today, nil)
}
