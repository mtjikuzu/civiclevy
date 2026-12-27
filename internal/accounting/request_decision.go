package accounting

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	voteApprove  = "approve"
	voteSendBack = "send_back"
	voteReject   = "reject"
)

// Pin the selected chain, including all minimums. Later changes to the
// thresholds must not reroute a proposal already under review.
type pinnedApproval struct {
	Chain    []approval.Level `json:"chain"`
	Amount   string           `json:"amount"`
	Edition  string           `json:"edition"`
	Checksum string           `json:"checksum"`
}

func (s *Requests) pinApproval(r Request) (*pinnedApproval, error) {
	review, err := s.approvalReview(r)
	if err != nil {
		return nil, err
	}
	if review.Schedule.Bands != nil {
		amount, err := s.pack.Money(r.Amount)
		if err != nil {
			return nil, err
		}
		review.Amount = &amount
	}
	chain, err := review.Chain()
	if err != nil {
		return nil, err
	}
	return &pinnedApproval{Chain: chain, Amount: r.Amount, Edition: s.pack.Edition, Checksum: s.pack.Checksum()}, nil
}

func (s *Requests) approvalReview(r Request) (approval.Review, error) {
	if selectApproval := s.kinds[r.Kind].Approval; selectApproval != nil {
		return selectApproval(r.Payload)
	}
	return s.pack.AccountingApproval(r.Kind)
}

func missingLevel() error {
	return domain.NewForbidden(domain.ReasonApprovalLevelMissing, "/roles", "The required accounting approval role is missing.")
}

func (s *Requests) forDecision(ctx context.Context, tx pgx.Tx, c requestChange) (Request, error) {
	p := c.actor
	if p.Office == "" || !p.OfficeScoped(p.Office) {
		return Request{}, domain.ErrNotFound
	}
	r, err := s.getRequest(ctx, tx, p, c.reference, approveRequest)
	if err != nil {
		return Request{}, err
	}
	if r.Maker == p.ID {
		return Request{}, domain.NewForbidden(domain.ReasonMakerIsApprover, "/maker", "The maker cannot vote.")
	}
	if !hasAccountRole(p, s.pack.Permissions[approveRequest]) {
		return Request{}, missingLevel()
	}
	if _, ok := s.kinds[r.Kind]; !ok {
		return Request{}, domain.ErrNotFound
	}
	return r, nil
}

// All votes remain immutable and each actor signs at most once per request.
// Only approvals after the most recent send-back count for this submission.
func previousApprovals(stored []storedDecision, actor domain.PrincipalID) ([]approval.Vote, error) {
	var votes []approval.Vote
	for _, v := range stored {
		if v.Actor == actor {
			return nil, domain.NewConflict(domain.ReasonAlreadyVoted, "/decision", "This officer has already voted.")
		}
		if v.Decision == voteSendBack {
			votes = nil
			continue
		}
		votes = append(votes, approval.Vote{Signer: v.Actor, Role: v.Level})
	}
	return votes, nil
}

func (s *Requests) canSign(p auth.Principal, level string) bool {
	return slices.Contains(s.pack.Permissions[approveRequest], level) && p.HasRole(auth.Role(level))
}

func (s *Requests) evaluate(pin pinnedApproval, r Request, c requestChange, votes []approval.Vote) (string, string, error) {
	if pin.Amount != r.Amount || pin.Edition == "" || pin.Checksum == "" {
		return "", "", approval.ErrSchedule
	}
	review := approval.Review{Maker: r.Maker, Roles: s.pack.ApprovalRoles(), Schedule: approval.Schedule{Chain: pin.Chain}}
	progress, err := review.Evaluate(votes)
	if err != nil {
		return "", "", err
	}
	level := progress.NextRole
	if !s.canSign(c.actor, level) {
		return "", "", missingLevel()
	}
	progress, err = review.Evaluate(append(votes, approval.Vote{Signer: c.actor.ID, Role: level}))
	if err != nil {
		return "", "", err
	}
	switch c.decision {
	case voteSendBack:
		return level, sentBackState, nil
	case voteReject:
		return level, rejectedState, nil
	case voteApprove:
		if progress.Complete {
			return level, approvedState, nil
		}
		return level, pendingState, nil
	}
	return "", "", domain.ErrInvalid
}

func (s *Requests) decide(ctx context.Context, tx pgx.Tx, r Request, c requestChange) (Request, error) {
	stored, err := requestVotes(ctx, tx, r.ID)
	if err != nil {
		return Request{}, err
	}
	votes, err := previousApprovals(stored, c.actor.ID)
	if err != nil {
		return Request{}, err
	}
	if r.Revision != c.revision {
		return Request{}, revisionConflict()
	}
	pin, err := loadApproval(ctx, tx, r.ID)
	if err != nil {
		return Request{}, err
	}
	level, next, err := s.evaluate(pin, r, c, votes)
	if err != nil {
		return Request{}, err
	}
	if err := insertVote(ctx, tx, r.ID, level, c); err != nil {
		return Request{}, err
	}
	c.next = next
	result, err := s.advance(ctx, tx, r, c)
	if err != nil || next != approvedState {
		return result, err
	}
	if err := s.kinds[r.Kind].Post(ctx, tx, RequestAction{result, c.actor, c.correlation}, r.Payload); err != nil {
		return Request{}, err
	}
	c.next, c.revision = completedState, result.Revision
	return s.advance(ctx, tx, result, c)
}
