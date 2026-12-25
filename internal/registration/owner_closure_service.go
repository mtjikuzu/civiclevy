package registration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (s *Service) confirmOwnerClosure(ctx context.Context, tx pgx.Tx, state groundVerificationState, call groundVerificationCall) error {
	r := state.StatusReq
	if err := recordConfirmingOfficer(ctx, tx, r, call.Actor.ID); err != nil {
		return err
	}
	return s.writeHistory(ctx, tx, historyInput{
		target: r.Taxpayer, revision: r.TargetRevision, action: "owner_closure_confirmed",
		actor: call.Actor.ID, office: state.Data.partyInfo.Office, previous: r.PreviousState, next: r.PreviousState,
		reason: r.Reference, purpose: purposeTaxpayerStatus, channel: channelStaff, requestID: call.RequestID,
	})
}

func authorizeClosureOwner(actor auth.Principal, party partyRecord) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleApplicant) {
		return domain.ErrForbidden
	}
	if string(actor.ID) != party.Owner {
		return domain.ErrNotFound
	}
	return nil
}

func ownerClosureViews(ctx context.Context, tx pgx.Tx, taxpayer string, owner domain.PrincipalID, reference string) ([]OwnerClosure, error) {
	views, err := loadOwnerClosures(ctx, tx, taxpayer, owner, reference)
	if err != nil {
		return nil, err
	}
	for i, v := range views {
		var gates []DeregistrationGate
		if v.DecisionState == TypeStatusRequestPending {
			gates, err = loadDeregistrationGates(ctx, tx, v.Reference)
			if err != nil {
				return nil, err
			}
		}
		views[i].Blockers = ownerBlockers(gates)
	}
	return views, nil
}

func (s *Service) listOwnerClosures(ctx context.Context, actor auth.Principal, requestID, tin string) ([]OwnerClosure, error) {
	var out []OwnerClosure
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		data, err := s.loadParentActionContext(ctx, tx, tin)
		if err == nil {
			if cause := authorizeClosureOwner(actor, data.partyInfo); cause != nil {
				err = refuse(data.partyInfo.Reference, data.partyInfo.Office, cause)
			}
		}
		event := auditReadInput{
			office: officeOr(data.partyInfo.Office, refusalOffice(actor)), requestID: requestID,
			purpose: audit.PurposeReadHistory, targetKind: refusalTargetTaxpayerStatus,
			target: data.partyInfo.Reference, reason: parentStatusReadReason,
		}
		if err != nil {
			var ref refusal
			if !errors.As(err, &ref) {
				return err
			}
			denied = ref.cause
			event.reason = refusalReason(denied)
			return s.recordReadDenied(ctx, tx, actor, event)
		}
		out, err = ownerClosureViews(ctx, tx, data.taxpayer.Reference, actor.ID, "")
		if err != nil {
			return err
		}
		return s.recordRead(ctx, tx, actor, event)
	})
	if err != nil {
		return nil, err
	}
	return out, denied
}

func (s *Service) ownerClosureWrite(ctx context.Context, actor auth.Principal, requestID string, fn func(context.Context, pgx.Tx) (TaxpayerStatusRequest, error)) (OwnerClosure, error) {
	var out OwnerClosure
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := fn(ctx, tx)
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, actor, requestID, purposeTaxpayerStatus, err, &denied)
		}
		views, err := ownerClosureViews(ctx, tx, r.Taxpayer, actor.ID, r.Reference)
		if err != nil {
			return err
		}
		if len(views) != 1 {
			return domain.ErrNotFound
		}
		out = views[0]
		return nil
	})
	if err != nil {
		return OwnerClosure{}, err
	}
	return out, denied
}

func (s *Service) proposeOwnerClosure(ctx context.Context, actor auth.Principal, requestID, tin string, req OwnerClosureProposal) (OwnerClosure, error) {
	now := s.clock.Now().UTC()
	return s.ownerClosureWrite(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TaxpayerStatusRequest, error) {
		ground := normalizeVerificationGround(req.Ground)
		if ground == "" {
			return TaxpayerStatusRequest{}, refuse(refusalTargetTaxpayerStatus, "", validationError(issueList{{Pointer: "/ground", Reason: reasonMissing, Detail: "ground is required"}}))
		}
		proposed := TaxpayerStatusDeregistered
		proposal := TaxpayerStatusProposalRequest{Revision: req.Revision, ProposedState: &proposed, Reason: &ground, EventDate: &req.EventDate, Verification: &DeregistrationVerificationRequest{Ground: &ground}}
		return s.proposeTaxpayerStatusCore(ctx, tx, taxpayerStatusProposalInput{owner: true, actor: actor, requestID: requestID, tin: tin, req: proposal, now: now, today: localDay(s.pack, now)})
	})
}

func (s *Service) withdrawOwnerClosure(ctx context.Context, actor auth.Principal, requestID, tin, reference string, req TypeStatusDecisionRequest) (OwnerClosure, error) {
	now := s.clock.Now().UTC()
	return s.ownerClosureWrite(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TaxpayerStatusRequest, error) {
		data, r, err := s.loadWithdrawableParentStatus(ctx, tx, tin, reference)
		if err != nil {
			return r, err
		}
		if err := authorizeClosureOwner(actor, data.partyInfo); err != nil {
			return r, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
		}
		if r.Channel != ownerClosureChannel || r.Maker != string(actor.ID) {
			return r, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
		}
		if r.DecisionState == TypeStatusRequestCancelled {
			return r, nil
		}
		if r.DecisionState != TypeStatusRequestPending {
			return r, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonClosureAlreadyDecided, pointerRequest, "closure request is no longer pending"))
		}
		reason, err := parseParentStatusDecision(req, data.revision, data)
		if err != nil {
			return r, err
		}
		err = s.cancelPendingParentStatusRequest(ctx, tx, parentStatusCancellationInput{actor: actor, requestID: requestID, data: data, statusReq: &r, reason: reason, now: now, today: localDay(s.pack, now)})
		return r, err
	})
}
