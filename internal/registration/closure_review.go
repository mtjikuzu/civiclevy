package registration

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	sendBackClosure = "closure_returned"
	holdClosure     = "closure_held"
	resubmitClosure = "closure_resubmitted"
	reviewPending   = "pending"
	reviewReturned  = "returned"
	reviewHeld      = "held"
)

// ClosureReview tracks maker corrections independently of the final decision.
type ClosureReview struct {
	ReviewState    string `json:"review_state,omitempty"`
	ReviewRevision int    `json:"review_revision,omitempty"`
	ReviewReason   string `json:"review_reason,omitempty"`
}

func newClosureReview() ClosureReview {
	return ClosureReview{ReviewState: reviewPending, ReviewRevision: 1}
}

func (r ClosureReview) paused() bool {
	return r.ReviewState == reviewReturned || r.ReviewState == reviewHeld
}

func (r ClosureReview) transition(action string, req ReasonRequest) (ClosureReview, error) {
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	var reason string
	if action != resubmitClosure || req.Reason != nil {
		reason = parseRequiredReason(req.Reason, &issues)
	}
	if len(issues) > 0 {
		return ClosureReview{}, validationError(issues)
	}
	if revision != r.ReviewRevision {
		return ClosureReview{}, ErrStaleRevision
	}
	transitions := map[string]map[string]string{
		reviewPending:  {sendBackClosure: reviewReturned, holdClosure: reviewHeld},
		reviewReturned: {holdClosure: reviewHeld, resubmitClosure: reviewPending},
		reviewHeld:     {resubmitClosure: reviewPending},
	}
	next := transitions[r.ReviewState][action]
	if next == "" {
		return ClosureReview{}, domain.NewConflict(domain.ReasonClosureReviewState, "/review_state", "closure review state does not allow this action")
	}
	return ClosureReview{ReviewState: next, ReviewRevision: revision + 1, ReviewReason: reason}, nil
}

type closureReviewCommand struct {
	actor        auth.Principal
	requestID    string
	tin          string
	registration string
	reference    string
	action       string
	request      ReasonRequest
}

func (s *Service) reviewClosure(ctx context.Context, cmd closureReviewCommand) (ClosureReview, error) {
	var out ClosureReview
	var refusalErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		data, err := s.loadParentActionContext(ctx, tx, cmd.tin)
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, cmd.actor, cmd.requestID, purposeTaxpayerStatus, err, &refusalErr)
		}
		req, err := s.lockReviewCase(ctx, tx, data, cmd)
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, cmd.actor, cmd.requestID, purposeTaxpayerStatus, err, &refusalErr)
		}
		next, err := req.transition(cmd.action, cmd.request)
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, cmd.actor, cmd.requestID, purposeTaxpayerStatus, refuse(req.Reference, data.partyInfo.Office, err), &refusalErr)
		}
		out = next
		return s.applyClosureReview(ctx, tx, cmd, data.partyInfo.Office, req, next)
	})
	if err != nil {
		return ClosureReview{}, err
	}
	return out, refusalErr
}

func (s *Service) lockReviewCase(ctx context.Context, tx pgx.Tx, data parentActionContext, cmd closureReviewCommand) (TaxpayerStatusRequest, error) {
	if _, err := lockTaxpayer(ctx, tx, data.taxpayer.Reference); err != nil {
		return TaxpayerStatusRequest{}, err
	}
	scoped, found, err := loadTypeStatusRequest(ctx, tx, cmd.reference, true, s.pack)
	if err != nil {
		return TaxpayerStatusRequest{}, err
	}
	req, err := s.loadVerificationCase(ctx, tx, data, cmd.reference, true)
	if err != nil {
		return TaxpayerStatusRequest{}, err
	}
	if found != (cmd.registration != "") || scoped.Registration != cmd.registration {
		return TaxpayerStatusRequest{}, refuse(req.Reference, data.partyInfo.Office, domain.ErrNotFound)
	}
	if err := s.authorizeClosureReview(ctx, tx, data.partyInfo, cmd, req); err != nil {
		return TaxpayerStatusRequest{}, refuse(req.Reference, data.partyInfo.Office, err)
	}
	if found && (scoped.ProposedState != TypeStatusProposalClose || scoped.DecisionState != TypeStatusRequestPending) {
		return TaxpayerStatusRequest{}, refuse(req.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonClosureAlreadyDecided, pointerRequest, "closure review request is no longer pending"))
	}
	return req, s.checkVerificationCase(req, data, found)
}

func (s *Service) authorizeClosureReview(ctx context.Context, tx pgx.Tx, party partyRecord, cmd closureReviewCommand, req TaxpayerStatusRequest) error {
	maker := req.Maker
	if req.Channel == ownerClosureChannel {
		if len(req.ConfirmingOfficers) == 0 {
			return domain.NewConflict(domain.ReasonConfirmationRequired, "/review_state", "an officer must confirm this closure request first")
		}
		maker = req.ConfirmingOfficers[len(req.ConfirmingOfficers)-1]
	}
	if cmd.action != sendBackClosure {
		if string(cmd.actor.ID) != maker {
			return domain.ErrForbidden
		}
		return s.authorizeTypeStatusMaker(cmd.actor, party)
	}
	if string(cmd.actor.ID) == req.Maker || slices.Contains(req.ConfirmingOfficers, string(cmd.actor.ID)) {
		return domain.ErrForbidden
	}
	if cmd.registration != "" {
		return s.typeCheckerError(ctx, tx, cmd.actor, party, cmd.registration)
	}
	contributors, err := loadContributors(ctx, tx, party.Application)
	if err != nil {
		return err
	}
	return s.authorizeChecker(cmd.actor, Application{Office: party.Office, segment: party.segment}, contributors)
}

func (s *Service) applyClosureReview(ctx context.Context, tx pgx.Tx, cmd closureReviewCommand, office string, req TaxpayerStatusRequest, next ClosureReview) error {
	now := s.clock.Now().UTC()
	if err := updateClosureReview(ctx, tx, req, next, string(cmd.actor.ID), now); err != nil {
		return err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: req.Reference, revision: req.ReviewRevision, action: cmd.action,
		actor: cmd.actor.ID, office: office, previous: req.ReviewState, next: next.ReviewState, changed: []string{"review_state", "review_reason"},
		reason: next.ReviewReason, purpose: purposeTaxpayerStatus, channel: channelStaff, requestID: cmd.requestID}); err != nil {
		return err
	}
	if cmd.action == resubmitClosure {
		req.ClosureReview = next
		return s.evaluateProposedDeregistrationClearanceTx(ctx, tx, cmd.actor, cmd.requestID, req, now)
	}
	return nil
}
