package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// OperatorReimbursementDeps are the dependencies for the operator
// reimbursement service.
type OperatorReimbursementDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// OperatorReimbursementService records operator reimbursements and reads them.
type OperatorReimbursementService struct {
	store   *Store
	pack    *countrypack.Pack
	clock   clock.Clock
	writer  *audit.Writer
	batches *PayoutBatchService
}

// NewOperatorReimbursementService builds the operator reimbursement service.
func NewOperatorReimbursementService(deps OperatorReimbursementDeps) *OperatorReimbursementService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	batches := NewPayoutBatchService(PayoutBatchDeps{
		Store: deps.Store, Pack: deps.Pack, Clock: deps.Clock, Writer: writer,
	})
	return &OperatorReimbursementService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock,
		writer: writer, batches: batches,
	}
}

func (s *OperatorReimbursementService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil ||
		s.writer == nil || s.batches == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Create records one reimbursement for the calling operator's validated
// claims and prepares the single payout instruction for their total.
func (s *OperatorReimbursementService) Create(ctx context.Context, actor auth.Principal,
	requestID string, req CreateOperatorReimbursementRequest,
) (OperatorReimbursement, error) {
	if err := s.available(); err != nil {
		return OperatorReimbursement{}, err
	}
	if actor.ID == "" {
		return OperatorReimbursement{}, domain.ErrForbidden
	}
	input, issues := normalizeOperatorReimbursementRequest(req)
	if len(issues) > 0 {
		return OperatorReimbursement{}, newFieldValidationError(issues...)
	}
	var out OperatorReimbursement
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.createTx(ctx, tx, actor, requestID, input)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return OperatorReimbursement{}, err
	}
	return out, nil
}

func (s *OperatorReimbursementService) createTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, input CreateOperatorReimbursementRequest,
) (OperatorReimbursement, error) {
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	operator, found, err := loadRefundOperatorForPrincipal(ctx, tx, string(actor.ID))
	if err != nil {
		return OperatorReimbursement{}, err
	}
	if !found {
		return OperatorReimbursement{}, operatorReimbursementNotClaimOperator(
			operatorReimbursementClaimsPointer, operatorReimbursementNotOperatorDetail)
	}
	if err := refuseExpiredRefundOperator(s.pack, now, operator.LicenceValidUntil,
		operator.BondExpiresOn); err != nil {
		return OperatorReimbursement{}, err
	}
	commissionIssue, above, err := operatorReimbursementCommissionIssue(operator.Commission,
		s.pack.Payments.TouristRefunds.MaximumOperatorCommission)
	if err != nil {
		return OperatorReimbursement{}, domain.ErrUnavailable
	}
	if above {
		return OperatorReimbursement{}, newFieldValidationError(commissionIssue)
	}
	rows, err := lockTouristClaims(ctx, tx, input.Claims)
	if err != nil {
		return OperatorReimbursement{}, err
	}
	claims, total, err := operatorReimbursementClaimAmounts(ctx, tx, s.pack, input.Claims, rows, actor.ID)
	if err != nil {
		return OperatorReimbursement{}, err
	}
	if err := ensureOperatorClaimsUnclaimed(ctx, tx, input.Claims); err != nil {
		return OperatorReimbursement{}, err
	}
	account, err := lockTouristPayoutDestinationAccount(ctx, tx, input.PayoutAccountReference)
	if err != nil {
		return OperatorReimbursement{}, err
	}
	row := storedOperatorReimbursement{
		Operator: operator.Reference, SubmittedBy: string(actor.ID),
		PayoutAccountReference: account.Reference, TotalMinor: total,
		Currency: s.pack.Currency, FractionalDigits: s.pack.FractionalDigits,
		State: OperatorReimbursementStatePending, Revision: 1, CreatedAt: now,
	}
	reference, err := insertOperatorReimbursement(ctx, tx, row)
	if err != nil {
		return OperatorReimbursement{}, err
	}
	row.Reference = reference
	if err := insertOperatorReimbursementClaims(ctx, tx, reference, claims); err != nil {
		return OperatorReimbursement{}, err
	}
	batch, err := s.batches.storePreparedBatch(ctx, tx, preparedPayoutBatch{
		actor: actor, requestID: requestID,
		claims: []batchClaim{{
			kind: batchClaimOperatorReimbursement, reference: reference,
			payoutAccountRef: account.Reference, amountMinor: total,
		}},
		accounts: []storedPayoutAccount{account},
		amounts:  map[string]int64{reference: total},
		now:      now,
	})
	if err != nil {
		return OperatorReimbursement{}, err
	}
	view, err := operatorReimbursementView(row, claims, batch.Reference)
	if err != nil {
		return OperatorReimbursement{}, err
	}
	view.PayoutInstructionState = PayoutInstructionStateQueued
	if err := writeOperatorReimbursementHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: view.Reference, TargetKind: operatorReimbursementTargetKind,
			TargetRevision: view.Revision, Action: operatorReimbursementRequestedAction,
			Actor: actor.ID, Office: string(actor.Office), Outcome: audit.OutcomeSuccess,
			NextState: view.State,
			ChangedFields: []string{operatorReimbursementClaimsField,
				operatorReimbursementTotalField, operatorReimbursementOperatorField,
				operatorReimbursementAccountField},
			Purpose: operatorReimbursementPurpose, BasisReference: s.pack.Edition,
			Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
		},
		After: view,
	}); err != nil {
		return OperatorReimbursement{}, err
	}
	return view, nil
}

func operatorReimbursementClaimAmounts(ctx context.Context, tx pgx.Tx,
	pack *countrypack.Pack, refs []string, rows map[string]storedTouristClaim,
	actor domain.PrincipalID,
) ([]storedOperatorReimbursementClaim, int64, error) {
	if pack == nil || len(refs) == 0 {
		return nil, 0, domain.ErrUnavailable
	}
	claims := make([]storedOperatorReimbursementClaim, 0, len(refs))
	for index, ref := range refs {
		pointer := operatorClaimPointer(index)
		row, found := rows[ref]
		if !found {
			return nil, 0, domain.ErrNotFound
		}
		if err := operatorReimbursementClaimRefusal(row, actor, pointer); err != nil {
			return nil, 0, err
		}
		if row.Currency != pack.Currency || row.FractionalDigits != pack.FractionalDigits {
			return nil, 0, domain.ErrUnavailable
		}
		amount, err := readTouristClaimRefundAmount(ctx, tx, ref)
		if err != nil {
			return nil, 0, err
		}
		if amount <= 0 {
			return nil, 0, newFieldValidationError(api.FieldError{
				Pointer: pointer, Reason: "amount_invalid",
				Detail: operatorReimbursementNoAmountDetail,
			})
		}
		claims = append(claims, storedOperatorReimbursementClaim{
			Claim: ref, AmountMinor: amount,
		})
	}
	total, err := operatorReimbursementTotal(claims)
	return claims, total, err
}

func ensureOperatorClaimsUnclaimed(ctx context.Context, tx pgx.Tx, refs []string) error {
	reserved, err := touristClaimsReserved(ctx, tx, refs, "")
	if err != nil {
		return err
	}
	if reserved {
		return domain.NewConflict(domain.ReasonInvalidState,
			operatorReimbursementClaimsPointer, "A claim is reserved for another payout or awaiting reconciliation.")
	}
	return nil
}

// Get returns one operator reimbursement with its claim lines.
func (s *OperatorReimbursementService) Get(ctx context.Context, actor auth.Principal,
	reference string,
) (OperatorReimbursement, error) {
	if err := s.available(); err != nil {
		return OperatorReimbursement{}, err
	}
	if actor.ID == "" {
		return OperatorReimbursement{}, domain.ErrForbidden
	}
	return readOperatorReimbursement(ctx, s.store, reference)
}

// Read the reimbursement with its claim lines and payout instruction state.
func readOperatorReimbursement(ctx context.Context, q operatorReimbursementQueryer,
	reference string,
) (OperatorReimbursement, error) {
	row, err := loadOperatorReimbursement(ctx, q, reference, false)
	if err != nil {
		return OperatorReimbursement{}, err
	}
	claims, err := loadOperatorReimbursementClaims(ctx, q, row.Reference)
	if err != nil {
		return OperatorReimbursement{}, err
	}
	batchReference, state, err := operatorReimbursementInstruction(ctx, q, row.Reference)
	if err != nil {
		return OperatorReimbursement{}, err
	}
	view, err := operatorReimbursementView(row, claims, batchReference)
	view.PayoutInstructionState = state
	return view, err
}
