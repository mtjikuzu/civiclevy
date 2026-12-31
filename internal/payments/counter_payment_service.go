package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// CounterPaymentDeps are the dependencies for the counter payment service.
type CounterPaymentDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// CounterPaymentService records received counter payments at open till sessions.
type CounterPaymentService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewCounterPaymentService builds the counter payment service.
func NewCounterPaymentService(deps CounterPaymentDeps) *CounterPaymentService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &CounterPaymentService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
	}
}

func (s *CounterPaymentService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

type counterPaymentCommand struct {
	actor     auth.Principal
	requestID string
	value     counterPaymentValue
	now       time.Time
}

// Record stores one received counter payment at an open session. A cash
// payment raises the session's expected cash and the payment publishes no
// cleared evidence.
func (s *CounterPaymentService) Record(ctx context.Context, actor auth.Principal,
	requestID string, req CounterPaymentRequest,
) (CounterPayment, error) {
	if err := s.available(); err != nil {
		return CounterPayment{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	value, issues, conflict := counterPaymentValueFor(s.pack,
		countrypack.StatutoryDay(s.pack, now), req)
	if conflict != nil {
		return CounterPayment{}, conflict
	}
	if len(issues) > 0 {
		return CounterPayment{}, newFieldValidationError(issues...)
	}
	cmd := counterPaymentCommand{actor: actor, requestID: requestID, value: value, now: now}
	var result CounterPayment
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordTx(ctx, tx, cmd, &result)
	})
	if err != nil {
		return CounterPayment{}, err
	}
	return result, nil
}

func (s *CounterPaymentService) recordTx(ctx context.Context, tx pgx.Tx,
	cmd counterPaymentCommand, result *CounterPayment,
) error {
	session, err := s.openSessionForPayment(ctx, tx, cmd)
	if err != nil {
		return err
	}
	bankAccount, err := counterPaymentBankAccount(s.pack, cmd.value.Mode)
	if err != nil {
		return err
	}
	reference := newPaymentReference()
	if err := s.insertCounterPaymentRows(ctx, tx, cmd, session, reference, bankAccount); err != nil {
		return err
	}
	if cmd.value.Mode == countrypack.CashOfficeModeCheque && cmd.value.ChequePresent {
		if err := recordDepositedChequeTx(ctx, tx, s.writer, cmd, reference); err != nil {
			return err
		}
	}
	if err := s.raiseExpectedCash(ctx, tx, session, cmd); err != nil {
		return err
	}
	*result = counterPaymentView(cmd.value, reference, cmd.now)
	return s.writeReceivedHistory(ctx, tx, cmd, *result)
}

func (s *CounterPaymentService) openSessionForPayment(ctx context.Context, tx pgx.Tx,
	cmd counterPaymentCommand,
) (storedTillSession, error) {
	session, found, err := lockTillSession(ctx, tx, cmd.value.Session)
	if err != nil {
		return storedTillSession{}, err
	}
	if !found {
		return storedTillSession{}, domain.ErrNotFound
	}
	if err := authorizeSessionCashier(s.pack, cmd.actor, session); err != nil {
		return storedTillSession{}, err
	}
	if session.State != string(TillSessionStateOpen) {
		return storedTillSession{}, domain.NewConflict(domain.ReasonTillNotOpen,
			counterPaymentSessionPointer, counterPaymentTillNotOpenMsg)
	}
	if cmd.value.Mode == countrypack.CashOfficeModeCheque {
		blocked, err := s.chequeBlocked(ctx, tx, cmd.value, string(cmd.actor.ID))
		if err != nil {
			return storedTillSession{}, err
		}
		if blocked {
			return storedTillSession{}, domain.NewConflict(domain.ReasonChequeBlocked,
				counterPaymentModePointer, counterPaymentChequeBlockedMsg)
		}
	}
	return session, nil
}

func (s *CounterPaymentService) insertCounterPaymentRows(ctx context.Context, tx pgx.Tx,
	cmd counterPaymentCommand, session storedTillSession, reference, bankAccount string,
) error {
	row := counterPaymentInsert{
		Reference: reference, Mode: cmd.value.Mode, BankAccount: bankAccount,
		PaymentReference: cmd.value.Reference, AmountMinor: cmd.value.AmountMinor,
		Currency: cmd.value.Currency, FractionalDigits: cmd.value.FractionalDigits,
		PayerReference: cmd.value.Reference, ValueOn: cmd.value.Day,
		PackVersion: cmd.value.PackVersion, CreatedAt: cmd.now,
	}
	if err := insertCounterPayment(ctx, tx, row); err != nil {
		return err
	}
	if err := insertPaymentPart(ctx, tx, counterPaymentPart(reference, cmd.now)); err != nil {
		return err
	}
	return insertCounterPaymentLink(ctx, tx, reference, session.Reference,
		string(cmd.actor.ID), cmd.now)
}

func (s *CounterPaymentService) raiseExpectedCash(ctx context.Context, tx pgx.Tx,
	session storedTillSession, cmd counterPaymentCommand,
) error {
	if cmd.value.Mode != countrypack.CashOfficeModeCash {
		return nil
	}
	expected, err := addExpectedCash(s.pack, session.ExpectedCash, cmd.value.Amount)
	if err != nil {
		return err
	}
	return updateTillSessionExpectedCash(ctx, tx, session.Revision, session.Reference,
		expected, cmd.now)
}

func (s *CounterPaymentService) chequeBlocked(ctx context.Context, tx pgx.Tx,
	value counterPaymentValue, cashier string,
) (bool, error) {
	policy := s.pack.Payments.CashOffice
	if policy.StrikeLimit < 1 || policy.StrikeWindowDays < 1 ||
		!chequeIsPersonal(value.Cheque.Kind) {
		return false, nil
	}
	since, err := chequeStrikeWindowStart(value.Day, policy.StrikeWindowDays)
	if err != nil {
		return false, err
	}
	strikes, err := countChequeStrikes(ctx, tx, cashier, since)
	if err != nil {
		return false, err
	}
	if chequeStrikesBlock(strikes, policy.StrikeLimit) {
		return true, nil
	}
	if !value.ChequePresent || value.Cheque.Drawer == "" {
		return false, nil
	}
	drawerStrikes, err := countDrawerDishonours(ctx, tx, value.Cheque.Drawer, since)
	if err != nil {
		return false, err
	}
	return chequeStrikesBlock(drawerStrikes, policy.StrikeLimit), nil
}

func (s *CounterPaymentService) writeReceivedHistory(ctx context.Context, tx pgx.Tx,
	cmd counterPaymentCommand, view CounterPayment,
) error {
	record := audit.HistoryRecord{
		Target: view.Reference, TargetKind: paymentTargetKind, TargetRevision: 1,
		Action: paymentReceivedAction, Actor: cmd.actor.ID,
		Office: string(cmd.actor.Office), Outcome: audit.OutcomeSuccess,
		NextState: view.State, ChangedFields: counterPaymentChangedFields(),
		Purpose: paymentPurpose, BasisReference: cmd.value.PackVersion,
		Channel: channelForPaymentActor(cmd.actor), CorrelationReference: cmd.requestID,
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{Record: record, After: view})
}

func counterPaymentChangedFields() []string {
	return []string{
		paymentFieldState, "channel", paymentFieldBankAccount, paymentFieldValueOn,
		paymentFieldAmount, "payer_reference", "payment_reference",
	}
}
