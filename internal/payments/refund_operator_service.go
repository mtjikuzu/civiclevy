package payments

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// RefundOperatorDeps are the dependencies for the refund operator service.
type RefundOperatorDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Timing RefundOperatorTimingSource
	Writer *audit.Writer
}

// RefundOperatorService registers and reads tourist refund operators.
type RefundOperatorService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	timing RefundOperatorTimingSource
	writer *audit.Writer
}

// NewRefundOperatorService builds the refund operator service.
func NewRefundOperatorService(deps RefundOperatorDeps) *RefundOperatorService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &RefundOperatorService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock,
		timing: deps.Timing, writer: writer,
	}
}

func (s *RefundOperatorService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Create registers an operator when its licence and bond are current and its
// disclosed commission does not exceed the pack cap.
func (s *RefundOperatorService) Create(ctx context.Context, actor auth.Principal,
	requestID string, req CreateRefundOperatorRequest,
) (RefundOperator, error) {
	if err := s.available(); err != nil {
		return RefundOperator{}, err
	}
	if actor.ID == "" || !actor.HasAnyRole(RolePaymentsOfficer, RoleRefundOfficer) {
		return RefundOperator{}, domain.ErrForbidden
	}
	value, issues, err := refundOperatorValueFor(s.pack, s.clock.Now(), req)
	if err != nil {
		return RefundOperator{}, err
	}
	if len(issues) > 0 {
		return RefundOperator{}, newFieldValidationError(issues...)
	}
	now := s.clock.Now().UTC()
	row := storedRefundOperator{
		Reference:         newRefundOperatorReference(),
		Principal:         value.Principal,
		LicenceNumber:     value.LicenceNumber,
		LicenceValidUntil: value.LicenceValidUntil,
		BondAmountMinor:   value.BondAmountMinor,
		BondExpiresOn:     value.BondExpiresOn,
		Commission:        value.Commission,
		PackVersion:       s.pack.Edition,
		Revision:          1,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := insertRefundOperator(ctx, tx, row); err != nil {
			return err
		}
		return WriteHistory(ctx, tx, s.writer, HistoryChange{
			Record: audit.HistoryRecord{
				Target: row.Reference, TargetKind: refundOperatorTargetKind,
				TargetRevision: row.Revision, Action: refundOperatorRegistered,
				Actor: actor.ID, Office: string(actor.Office), Outcome: audit.OutcomeSuccess,
				NextState: "registered", ChangedFields: []string{
					"principal", "licence_number", "licence_valid_until",
					"bond_amount", "bond_expires_on", "commission",
				},
				Purpose: refundOperatorPurpose, BasisReference: s.pack.Edition,
				Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
			},
			After: row,
		})
	})
	if err != nil {
		return RefundOperator{}, err
	}
	return refundOperatorBaseView(s.pack, row), nil
}

// Get returns one registered operator with its observed payout time compared
// with the pack's exit window.
func (s *RefundOperatorService) Get(ctx context.Context, actor auth.Principal,
	_, reference string,
) (RefundOperator, error) {
	if err := s.available(); err != nil {
		return RefundOperator{}, err
	}
	if actor.ID == "" || !hasPaymentStaffRole(actor) {
		return RefundOperator{}, domain.ErrForbidden
	}
	row, found, err := loadRefundOperator(ctx, s.store, strings.TrimSpace(reference))
	if err != nil {
		return RefundOperator{}, err
	}
	if !found {
		return RefundOperator{}, domain.ErrNotFound
	}
	return s.operatorView(ctx, row)
}

// CheckClaimSubmission returns an operator when its licence and bond are
// current, and otherwise refuses with operator_licence_expired or
// operator_bond_expired. A claim path calls this before accepting a claim.
func (s *RefundOperatorService) CheckClaimSubmission(ctx context.Context,
	reference string,
) (RefundOperator, error) {
	if err := s.available(); err != nil {
		return RefundOperator{}, err
	}
	row, found, err := loadRefundOperator(ctx, s.store, strings.TrimSpace(reference))
	if err != nil {
		return RefundOperator{}, err
	}
	if !found {
		return RefundOperator{}, domain.ErrNotFound
	}
	if err := s.validateClaimSubmission(row); err != nil {
		return RefundOperator{}, err
	}
	return s.operatorView(ctx, row)
}

func (s *RefundOperatorService) operatorView(ctx context.Context,
	row storedRefundOperator,
) (RefundOperator, error) {
	view := refundOperatorBaseView(s.pack, row)
	if s.timing == nil {
		return view, nil
	}
	days, observed, err := s.timing.ExitStampToPayoutDays(ctx, row.Reference)
	if err != nil {
		return RefundOperator{}, err
	}
	if observed {
		view = applyRefundOperatorTiming(view, days)
	}
	return view, nil
}
