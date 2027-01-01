package payments

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// TouristPayoutDeps are the dependencies for the tourist payout service.
type TouristPayoutDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// TouristPayoutService records tourist payouts and confirms card and cash
// desk payments.
type TouristPayoutService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewTouristPayoutService builds the tourist payout service.
func NewTouristPayoutService(deps TouristPayoutDeps) *TouristPayoutService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &TouristPayoutService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
	}
}

func (s *TouristPayoutService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

type touristPayoutCommand struct {
	actor     auth.Principal
	requestID string
	claim     string
}

// Payout records the claim's payout by its mode and returns the updated claim.
func (s *TouristPayoutService) Payout(ctx context.Context, actor auth.Principal,
	requestID, reference string, req TouristPayoutRequest,
) (TouristClaim, error) {
	if err := s.available(); err != nil {
		return TouristClaim{}, err
	}
	if actor.ID == "" {
		return TouristClaim{}, domain.ErrForbidden
	}
	var out TouristClaim
	cmd := touristPayoutCommand{actor: actor, requestID: requestID, claim: reference}
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.payoutTx(ctx, tx, cmd, req)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return TouristClaim{}, err
	}
	return out, nil
}

func lockPayableTouristClaim(ctx context.Context, tx pgx.Tx, ref string) (storedTouristClaim, error) {
	row, err := lockTouristClaim(ctx, tx, ref)
	if err != nil {
		return storedTouristClaim{}, err
	}
	if err := touristPayoutRefusal(row); err != nil {
		return storedTouristClaim{}, err
	}
	reserved, err := touristClaimsReserved(ctx, tx, []string{row.Reference}, "")
	if err != nil {
		return storedTouristClaim{}, err
	}
	if reserved {
		return storedTouristClaim{}, touristPayoutConflict()
	}
	return row, nil
}

func (s *TouristPayoutService) payoutTx(ctx context.Context, tx pgx.Tx,
	cmd touristPayoutCommand, req TouristPayoutRequest,
) (TouristClaim, error) {
	row, err := lockPayableTouristClaim(ctx, tx, cmd.claim)
	if err != nil {
		return TouristClaim{}, err
	}
	input, issues := validateTouristPayoutRequest(row.PayoutMode, req)
	if len(issues) > 0 {
		return TouristClaim{}, newFieldValidationError(issues...)
	}
	plan, _ := touristPayoutPlanFor(row.PayoutMode)
	amountMinor, err := readTouristClaimRefundAmount(ctx, tx, row.Reference)
	if err != nil {
		return TouristClaim{}, err
	}
	if amountMinor <= 0 {
		return TouristClaim{}, newFieldValidationError(api.FieldError{
			Pointer: touristInvoicesPointer, Reason: "amount_invalid", Detail: "The claim has no positive refundable VAT.",
		})
	}
	exceeded, err := touristCashCapExceeded(s.pack, row.PayoutMode, amountMinor)
	if err != nil {
		return TouristClaim{}, err
	}
	if exceeded {
		return TouristClaim{}, domain.NewConflict(domain.ReasonCashCapExceeded, "/amount", payoutCashCapDetail)
	}
	paying, err := touristPayingAccount(s.pack)
	if err != nil {
		return TouristClaim{}, err
	}
	if plan.account {
		if _, err := lockTouristPayoutDestinationAccount(ctx, tx, input.PayoutAccountReference); err != nil {
			return TouristClaim{}, err
		}
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	queued, err := updateTouristClaim(ctx, tx, row, TouristClaimStatePayoutQueued, "")
	if err != nil {
		return TouristClaim{}, err
	}
	payout := storedTouristPayout{
		Claim: row.Reference, Mode: row.PayoutMode, AmountMinor: amountMinor,
		PayingAccount: paying, PayoutAccountReference: input.PayoutAccountReference,
		EvidenceSHA256: input.EvidenceSHA256, State: touristPayoutStateQueued,
		RecordedBy: string(cmd.actor.ID), RecordedAt: now, Revision: 1,
	}
	if err := insertTouristPayout(ctx, tx, payout); err != nil {
		return TouristClaim{}, err
	}
	if err := s.writePayoutHistory(ctx, tx, cmd, row, queued, touristPayoutQueuedAction,
		[]string{fieldState, fieldPayoutMode, paymentOrderFieldAmount, fieldPayingAccount}); err != nil {
		return TouristClaim{}, err
	}
	if !plan.confirmPaid {
		return touristClaimView(ctx, tx, queued)
	}
	return s.confirm(ctx, tx, cmd, queued, amountMinor, paying, now)
}

func (s *TouristPayoutService) confirm(ctx context.Context, tx pgx.Tx,
	cmd touristPayoutCommand, before storedTouristClaim, amountMinor int64,
	paying string, at time.Time,
) (TouristClaim, error) {
	paid, err := updateTouristClaim(ctx, tx, before, TouristClaimStatePaid, "")
	if err != nil {
		return TouristClaim{}, err
	}
	if err := confirmTouristPayout(ctx, tx, paid.Reference, at); err != nil {
		return TouristClaim{}, err
	}
	money, err := domain.NewMoney(paid.Currency, paid.FractionalDigits, amountMinor)
	if err != nil {
		return TouristClaim{}, domain.ErrUnavailable
	}
	view, err := touristClaimView(ctx, tx, paid)
	if err != nil {
		return TouristClaim{}, err
	}
	if err := appendTouristRefundPaid(ctx, tx, view, money.String(), paying, at); err != nil {
		return TouristClaim{}, err
	}
	if err := appendTouristClaimPaidEvent(ctx, tx, view, money.String(), paying, at); err != nil {
		return TouristClaim{}, err
	}
	if err := s.writePayoutHistory(ctx, tx, cmd, before, paid, touristPayoutPaidAction,
		[]string{fieldState, "confirmed_at", fieldPayingAccount}); err != nil {
		return TouristClaim{}, err
	}
	return view, nil
}

func appendTouristRefundPaid(ctx context.Context, tx pgx.Tx, claim TouristClaim,
	amount, paying string, at time.Time,
) error {
	payload := &paymentcontract.TouristRefundPaid{
		ClaimReference: claim.Reference, Amount: amount, BankAccount: paying,
	}
	*payload.Marker() = domain.VersionOne(touristRefundPaidSchema)
	_, err := AppendInstruction(ctx, tx, at, InstructionRequest{
		Message: touristRefundPaidMessage, Reference: claim.Reference, Payload: payload,
	})
	return err
}

func appendTouristClaimPaidEvent(ctx context.Context, tx pgx.Tx, claim TouristClaim,
	amount, paying string, at time.Time,
) error {
	payload := touristClaimPaidPayload(claim, amount, paying)
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: touristPayoutPaidAction + ":" + claim.Reference, Type: TouristClaimPaidType,
		Subject: claim.Reference, Time: at, Data: data,
	}, claim.Revision)
}

func (s *TouristPayoutService) writePayoutHistory(ctx context.Context, tx pgx.Tx,
	cmd touristPayoutCommand, before, after storedTouristClaim, action string, fields []string,
) error {
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: touristClaimKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			Action: action, Actor: cmd.actor.ID, Office: string(cmd.actor.Office),
			Outcome: audit.OutcomeSuccess, PreviousState: before.State, NextState: after.State,
			ChangedFields: fields, Purpose: touristPayoutAuditPurpose,
			BasisReference: s.pack.Edition, Channel: channelForPaymentActor(cmd.actor),
			CorrelationReference: cmd.requestID,
		},
		Before: before, After: after,
	})
}
