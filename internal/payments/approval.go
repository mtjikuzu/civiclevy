package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Approval states. A review accepts votes only while open and closes when the
// pinned schedule's last level is satisfied.
const (
	ApprovalOpen   = "open"
	ApprovalClosed = "closed"
)

const (
	approvalPointer        = "/approval"
	approvalRolesPointer   = "/roles"
	approvalTargetPointer  = "/target_reference"
	approvalTargetKey      = "approval_target_key"
	approvalVoteActorKey   = "approval_vote_actor_key"
	approvalAlreadyOpen    = "An approval review already exists for this target."
	approvalClosedDetail   = "The approval review is closed."
	approvalAlreadyVoted   = "This principal has already voted."
	approvalMakerDetail    = "The maker cannot vote on their own review."
	approvalRoleDetail     = "The caller's role is not required by the current approval level."
	approvalInvalidVotes   = "The approval votes do not fit the pinned schedule."
	approvalAmountInvalid  = "approval amount: %w"
	approvalTargetRequired = "approval target reference is required"
	approvalMakerRequired  = "approval maker is required"
	approvalAmountRequired = "approval amount is required"
)

// Approval is one Payments review with its pinned pack schedule. Amount is
// rendered at the pack's currency scale.
type Approval struct {
	ID              int64              `json:"id"`
	TargetKind      string             `json:"target_kind"`
	TargetReference string             `json:"target_reference"`
	Maker           domain.PrincipalID `json:"maker"`
	State           string             `json:"state"`
	Chain           []approval.Level   `json:"chain"`
	Amount          string             `json:"amount"`
	Edition         string             `json:"edition"`
	Checksum        string             `json:"checksum"`
	OpenedAt        time.Time          `json:"opened_at"`
	ClosedAt        *time.Time         `json:"closed_at,omitempty"`
}

// OpenReview names the reviewed target and maker who cannot vote on it.
type OpenReview struct {
	TargetKind      string
	TargetReference string
	Maker           domain.PrincipalID
	Amount          string
}

// CastVote asks one authenticated principal to approve an open review.
type CastVote struct {
	ApprovalID int64
	Actor      auth.Principal
}

// VoteResult reports the review after the vote and any outstanding level.
type VoteResult struct {
	Approval  Approval `json:"approval"`
	Complete  bool     `json:"complete"`
	NextRole  string   `json:"next_role,omitempty"`
	Remaining int      `json:"remaining,omitempty"`
}

// pinnedApproval freezes the selected chain, amount and pack identity so a
// later pack change cannot affect a review already under way.
type pinnedApproval struct {
	Chain    []approval.Level `json:"chain"`
	Amount   string           `json:"amount"`
	Edition  string           `json:"edition"`
	Checksum string           `json:"checksum"`
}

// ApprovalService opens and votes on Payments reviews against the pack.
type ApprovalService struct {
	db    *Store
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewApprovalService builds the shared Payments approval service.
func NewApprovalService(db *Store, pack *countrypack.Pack, c clock.Clock) *ApprovalService {
	if c == nil {
		c = clock.RealClock{}
	}
	return &ApprovalService{db: db, pack: pack, clock: c}
}

func (s *ApprovalService) ready() error {
	if s == nil || s.db == nil || s.pack == nil || s.clock == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Open pins the configured schedule for target's kind and amount, including
// the pack edition and checksum, and records an open review.
func (s *ApprovalService) Open(ctx context.Context, target OpenReview) (Approval, error) {
	if err := s.ready(); err != nil {
		return Approval{}, err
	}
	var review Approval
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		review, err = s.openTx(ctx, tx, target, s.clock.Now().UTC())
		return err
	})
	return review, err
}

func (s *ApprovalService) openTx(ctx context.Context, db pgx.Tx,
	target OpenReview, at time.Time,
) (Approval, error) {
	if err := s.ready(); err != nil {
		return Approval{}, err
	}
	pin, err := pinApprovalReview(s.pack, target)
	if err != nil {
		return Approval{}, err
	}
	raw, err := json.Marshal(pin)
	if err != nil {
		return Approval{}, fmt.Errorf("approval schedule: %w", err)
	}
	if err := guardRefundDecision(ctx, db, target.TargetKind, target.TargetReference); err != nil {
		return Approval{}, err
	}
	review, err := insertApproval(ctx, db, target, raw, at)
	if err != nil {
		return Approval{}, approvalInsertError(err)
	}
	return review, nil
}

func pinApprovalReview(pack *countrypack.Pack, target OpenReview) (pinnedApproval, error) {
	if err := validateOpenReview(target); err != nil {
		return pinnedApproval{}, err
	}
	review, err := pack.PaymentsApproval(target.TargetKind)
	if err != nil {
		return pinnedApproval{}, err
	}
	review.Maker = target.Maker
	amount, err := pack.Money(target.Amount)
	if err != nil {
		return pinnedApproval{}, fmt.Errorf(approvalAmountInvalid, err)
	}
	chain, err := approvalChain(review, amount)
	if err != nil {
		return pinnedApproval{}, err
	}
	return pinnedApproval{
		Chain: chain, Amount: amount.String(),
		Edition: pack.Edition, Checksum: pack.Checksum(),
	}, nil
}

func approvalChain(review approval.Review, amount domain.Money) ([]approval.Level, error) {
	if review.Schedule.Bands == nil && len(review.Schedule.Chain) > 0 {
		return review.Chain()
	}
	review.Amount = &amount
	return review.Chain()
}

func validateOpenReview(target OpenReview) error {
	if strings.TrimSpace(target.TargetReference) == "" {
		return domain.NewError(domain.CodeInvalid, approvalTargetRequired)
	}
	if strings.TrimSpace(target.Maker.String()) == "" {
		return domain.NewError(domain.CodeInvalid, approvalMakerRequired)
	}
	if strings.TrimSpace(target.Amount) == "" {
		return domain.NewError(domain.CodeInvalid, approvalAmountRequired)
	}
	return nil
}

func decodePinnedApproval(raw []byte) (pinnedApproval, error) {
	var pin pinnedApproval
	if err := json.Unmarshal(raw, &pin); err != nil {
		return pinnedApproval{}, err
	}
	if len(pin.Chain) == 0 || strings.TrimSpace(pin.Amount) == "" ||
		strings.TrimSpace(pin.Edition) == "" || strings.TrimSpace(pin.Checksum) == "" {
		return pinnedApproval{}, approval.ErrSchedule
	}
	return pin, nil
}

func pinnedRoles(chain []approval.Level) []string {
	roles := make([]string, 0, len(chain))
	for _, level := range chain {
		if !slices.Contains(roles, level.Role) {
			roles = append(roles, level.Role)
		}
	}
	return roles
}

// Vote records one approval against the pinned schedule. The maker and a
// second vote from the same principal are refused, and the final level closes
// the review.
func (s *ApprovalService) Vote(ctx context.Context, in CastVote) (VoteResult, error) {
	if err := s.ready(); err != nil {
		return VoteResult{}, err
	}
	if in.ApprovalID <= 0 {
		return VoteResult{}, domain.ErrNotFound
	}
	if strings.TrimSpace(in.Actor.ID.String()) == "" {
		return VoteResult{}, domain.NewForbidden(domain.ReasonRoleMissing,
			approvalRolesPointer, "A role is required to vote.")
	}
	var out VoteResult
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := s.voteTx(ctx, tx, in)
		if err != nil {
			return err
		}
		out = result
		return nil
	})
	return out, err
}

func (s *ApprovalService) voteTx(ctx context.Context, tx pgx.Tx, in CastVote) (VoteResult, error) {
	review, pin, err := loadApprovalForUpdate(ctx, tx, in.ApprovalID)
	if err != nil {
		return VoteResult{}, err
	}
	if review.State != ApprovalOpen {
		return VoteResult{}, approvalClosed()
	}
	if review.Maker == in.Actor.ID {
		return VoteResult{}, domain.NewForbidden(domain.ReasonMakerIsApprover,
			approvalPointer, approvalMakerDetail)
	}
	votes, err := loadApprovalVotes(ctx, tx, review.ID)
	if err != nil {
		return VoteResult{}, err
	}
	if hasVoter(votes, in.Actor.ID) {
		return VoteResult{}, approvalAlreadyVotedError()
	}
	approvalReview := approval.Review{
		Maker: review.Maker, Roles: pinnedRoles(pin.Chain),
		Schedule: approval.Schedule{Chain: pin.Chain},
	}
	progress, err := approvalReview.Evaluate(votes)
	if err != nil {
		return VoteResult{}, approvalInvalidVotesError()
	}
	if progress.Complete {
		return VoteResult{}, approvalInvalidVotesError()
	}
	if !in.Actor.HasRole(auth.Role(progress.NextRole)) {
		return VoteResult{}, domain.NewForbidden(domain.ReasonRoleNotInBand,
			approvalRolesPointer, approvalRoleDetail)
	}
	next, err := approvalReview.Evaluate(append(votes,
		approval.Vote{Signer: in.Actor.ID, Role: progress.NextRole}))
	if err != nil {
		return VoteResult{}, approvalInvalidVotesError()
	}
	now := s.clock.Now().UTC()
	if err := insertApprovalVote(ctx, tx, review.ID, progress.NextRole, in.Actor.ID, now); err != nil {
		return VoteResult{}, approvalVoteInsertError(err)
	}
	if next.Complete {
		if err := closeApproval(ctx, tx, review.ID, now); err != nil {
			return VoteResult{}, err
		}
		review.State = ApprovalClosed
		review.ClosedAt = &now
	}
	return VoteResult{
		Approval: review, Complete: next.Complete,
		NextRole: next.NextRole, Remaining: next.Remaining,
	}, nil
}

func hasVoter(votes []approval.Vote, actor domain.PrincipalID) bool {
	return slices.ContainsFunc(votes, func(v approval.Vote) bool {
		return v.Signer == actor
	})
}

func approvalClosed() error {
	return domain.NewConflict(domain.ReasonInvalidState, approvalPointer, approvalClosedDetail)
}

func approvalAlreadyVotedError() error {
	return domain.NewConflict(domain.ReasonAlreadyVoted, approvalPointer, approvalAlreadyVoted)
}

func approvalInvalidVotesError() error {
	return domain.NewConflict(domain.ReasonInvalidState, approvalPointer, approvalInvalidVotes)
}

func approvalInsertError(err error) error {
	if isUniqueViolation(err, approvalTargetKey) {
		return domain.NewConflict(domain.ReasonInvalidState, approvalTargetPointer, approvalAlreadyOpen)
	}
	return err
}

func approvalVoteInsertError(err error) error {
	if isUniqueViolation(err, approvalVoteActorKey) {
		return approvalAlreadyVotedError()
	}
	return err
}

func isUniqueViolation(err error, constraint string) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}
