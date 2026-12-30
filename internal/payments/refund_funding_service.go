package payments

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// RefundFundingDeps are the dependencies for the refund funding service.
type RefundFundingDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// RefundFundingService records that funds are available for awaiting claims
// and lists recorded fundings.
type RefundFundingService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewRefundFundingService builds the refund funding service.
func NewRefundFundingService(deps RefundFundingDeps) *RefundFundingService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &RefundFundingService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
	}
}

func (s *RefundFundingService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (s *RefundFundingService) releasePayoutRoles() []string {
	if s == nil || s.pack == nil {
		return nil
	}
	return append([]string(nil), s.pack.Permissions[PermissionReleasePayout]...)
}

func (s *RefundFundingService) permitted(actor auth.Principal) bool {
	return slices.ContainsFunc(s.releasePayoutRoles(), func(role string) bool {
		return actor.HasRole(auth.Role(role))
	})
}

// Record queues the listed awaiting-funding claims for payout. Claims must all
// be awaiting funding and the officer must not have made or approved any.
func (s *RefundFundingService) Record(ctx context.Context, actor auth.Principal, requestID string,
	req RefundFundingRequest,
) (RefundFunding, error) {
	if err := s.available(); err != nil {
		return RefundFunding{}, err
	}
	if actor.ID == "" {
		return RefundFunding{}, domain.ErrForbidden
	}
	input, err := parseRefundFundingRequest(s.pack, req)
	if err != nil {
		return RefundFunding{}, err
	}
	var out RefundFunding
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := s.recordTx(ctx, tx, actor, requestID, input)
		if err != nil {
			return err
		}
		out = result
		return nil
	})
	if err != nil {
		return RefundFunding{}, err
	}
	return out, nil
}

func (s *RefundFundingService) recordTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, input refundFundingInput,
) (RefundFunding, error) {
	claims, err := lockRefundClaims(ctx, tx, input.claims)
	if err != nil {
		return RefundFunding{}, err
	}
	ordered, err := orderedFundingClaims(input.claims, claims)
	if err != nil {
		return RefundFunding{}, err
	}
	conflict, err := actorDecidedRefundClaim(ctx, tx, actor.ID, input.claims)
	if err != nil {
		return RefundFunding{}, err
	}
	if conflict {
		return RefundFunding{}, domain.NewForbidden(domain.ReasonApproverIsFunder,
			refundFundingClaimsPointer, refundFundingApproverDetail)
	}
	totalMinor, err := refundFundingTotal(s.pack, ordered)
	if err != nil {
		return RefundFunding{}, err
	}
	if input.totalSpecified && input.totalMinor != totalMinor {
		return RefundFunding{}, newFieldValidationError(refundFundingIssue(refundFundingTotalPointer,
			refundFundingTotalMismatch, refundFundingTotalMismatchDetail))
	}
	stored := storedRefundFunding{
		TotalMinor: totalMinor, Currency: s.pack.Currency,
		FractionalDigits: s.pack.FractionalDigits, RecordedBy: string(actor.ID),
		RecordedAt: s.clock.Now().UTC().Truncate(time.Microsecond), Claims: input.claims,
	}
	reference, err := insertRefundFunding(ctx, tx, stored)
	if err != nil {
		return RefundFunding{}, err
	}
	stored.Reference = reference
	if err := insertRefundFundingClaims(ctx, tx, reference, ordered); err != nil {
		return RefundFunding{}, err
	}
	if err := s.queueFundedClaims(ctx, tx, actor, requestID, ordered); err != nil {
		return RefundFunding{}, err
	}
	if err := WriteHistory(ctx, tx, s.writer,
		refundFundingRecordedChange(actor, s.pack, stored, requestID)); err != nil {
		return RefundFunding{}, err
	}
	return refundFundingStoredView(stored)
}

func orderedFundingClaims(refs []string, claims map[string]RefundClaim) ([]RefundClaim, error) {
	ordered := make([]RefundClaim, 0, len(refs))
	for i, ref := range refs {
		claim := claims[ref]
		if !refundFundingClaimReady(claim) {
			return nil, newFieldValidationError(refundFundingIssue(
				fmt.Sprintf("%s/%d", refundFundingClaimsPointer, i),
				string(domain.ReasonClaimNotQueued), refundFundingClaimNotQueuedDetail))
		}
		ordered = append(ordered, claim)
	}
	return ordered, nil
}

func (s *RefundFundingService) queueFundedClaims(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, claims []RefundClaim,
) error {
	for _, claim := range claims {
		after, err := queueFundedClaim(ctx, tx, claim)
		if err != nil {
			return err
		}
		if err := WriteHistory(ctx, tx, s.writer,
			refundClaimQueuedChange(actor, s.pack, claim, after, requestID)); err != nil {
			return err
		}
	}
	return nil
}

// List returns recorded fundings in reverse recording order.
func (s *RefundFundingService) List(ctx context.Context, actor auth.Principal) ([]RefundFunding, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	if actor.ID == "" {
		return nil, domain.ErrForbidden
	}
	rows, err := listRefundFundings(ctx, s.store)
	if err != nil {
		return nil, err
	}
	out := make([]RefundFunding, 0, len(rows))
	for _, row := range rows {
		view, err := refundFundingStoredView(row)
		if err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	return out, nil
}
