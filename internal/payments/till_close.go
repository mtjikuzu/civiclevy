package payments

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	tillShortageStateOpen    = "open"
	tillShortageStateSettled = "settled"
	tillCashChannel          = "cash"
)

type closeSessionInput struct {
	Actor          auth.Principal
	RequestID      string
	Reference      string
	CountedCash    string
	CountedCheques string
}

type reconcileSessionInput struct {
	Actor         auth.Principal
	RequestID     string
	Reference     string
	VoucherNumber string
}

// CloseSession records the cashier's blind cash and cheque count and moves an
// open or suspended session to closed_blind. A negative variance records a
// shortage against the cashier.
func (s *TillService) CloseSession(ctx context.Context, actor auth.Principal,
	requestID, sessionRef string, request CloseTillSessionRequest,
) (TillSession, error) {
	if err := s.available(); err != nil {
		return TillSession{}, err
	}
	countedCash, cashIssue := tillCountedAmount(s.pack, request.CountedCash,
		tillCountedCashPointer, true)
	cheques, chequeIssue := tillCountedAmount(s.pack, request.CountedCheques,
		tillCountedChequesPointer, false)
	var issues []api.FieldError
	if cashIssue != nil {
		issues = append(issues, *cashIssue)
	}
	if chequeIssue != nil {
		issues = append(issues, *chequeIssue)
	}
	if len(issues) > 0 {
		return TillSession{}, newFieldValidationError(issues...)
	}
	in := closeSessionInput{
		Actor: actor, RequestID: requestID, Reference: strings.TrimSpace(sessionRef),
		CountedCash: countedCash, CountedCheques: cheques,
	}
	return s.runTillSessionTx(ctx, func(ctx context.Context, tx pgx.Tx) (TillSession, error) {
		return s.closeSessionTx(ctx, tx, in)
	})
}

func (s *TillService) closeSessionTx(ctx context.Context, tx pgx.Tx,
	in closeSessionInput,
) (TillSession, error) {
	row, err := lockSession(ctx, tx, in.Reference)
	if err != nil {
		return TillSession{}, err
	}
	if err := s.authorizeCashier(in.Actor, row); err != nil {
		return TillSession{}, err
	}
	action, err := TillSessionState(row.State).Transition(TillSessionStateClosedBlind)
	if err != nil {
		return TillSession{}, err
	}
	now := s.clock.Now().UTC()
	variance, err := tillVariance(s.pack, row.ExpectedCash, in.CountedCash)
	if err != nil {
		return TillSession{}, err
	}
	updated := closedBlindSessionRow(row, in.CountedCash, in.CountedCheques,
		variance.String(), now)
	if err := updateTillSession(ctx, tx, row.Revision, updated); err != nil {
		return TillSession{}, err
	}
	record := tillSessionRecord(updated, in.Actor, in.RequestID, action, row.State,
		[]string{tillStateField, tillCountedCashField, tillCountedChequesField,
			tillVarianceField, tillClosedAtField})
	if err := s.writeHistory(ctx, tx, record, updated); err != nil {
		return TillSession{}, err
	}
	if variance.MinorUnits() < 0 {
		if err := s.recordShortage(ctx, tx, in, updated, -variance.MinorUnits(), now); err != nil {
			return TillSession{}, err
		}
	}
	return tillSessionView(updated, false), nil
}

func closedBlindSessionRow(row storedTillSession, countedCash, countedCheques,
	variance string, at time.Time,
) storedTillSession {
	closed := at
	row.State = string(TillSessionStateClosedBlind)
	row.CountedCash = countedCash
	row.CountedCheques = countedCheques
	row.Variance = variance
	row.ClosedAt = &closed
	row.UpdatedAt = at
	row.Revision++
	return row
}

func (s *TillService) recordShortage(ctx context.Context, tx pgx.Tx,
	in closeSessionInput, session storedTillSession, amountMinor int64, at time.Time,
) error {
	amount, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, amountMinor)
	if err != nil {
		return err
	}
	row := storedTillShortage{
		Reference: newTillShortageReference(), Session: session.Reference,
		Cashier: session.Cashier, Amount: amount.String(), State: tillShortageStateOpen,
		RecordedAt: at, Revision: 1,
	}
	if err := insertTillShortage(ctx, tx, row); err != nil {
		return err
	}
	record := audit.HistoryRecord{
		Target: row.Reference, TargetKind: tillShortageTargetKind, TargetRevision: 1,
		Action: tillShortageRecordedAction, Actor: in.Actor.ID,
		Office: string(in.Actor.Office), Outcome: audit.OutcomeSuccess,
		NextState: row.State, ChangedFields: []string{tillCashierField, tillVarianceField},
		Purpose: tillShortagePurpose, BasisReference: session.PackVersion,
		Channel: channelForPaymentActor(in.Actor), CorrelationReference: in.RequestID,
	}
	return s.writeHistory(ctx, tx, record, row)
}

// ReconcileSession clears a closed session's cash and card payments, records a
// shortage recovery or surplus receipt, and moves the session to reconciled.
func (s *TillService) ReconcileSession(ctx context.Context, actor auth.Principal,
	requestID, sessionRef string, request ReconcileTillSessionRequest,
) (TillSession, error) {
	if err := s.available(); err != nil {
		return TillSession{}, err
	}
	in := reconcileSessionInput{
		Actor: actor, RequestID: requestID, Reference: strings.TrimSpace(sessionRef),
		VoucherNumber: strings.TrimSpace(request.VoucherNumber),
	}
	return s.runTillSessionTx(ctx, func(ctx context.Context, tx pgx.Tx) (TillSession, error) {
		return s.reconcileSessionTx(ctx, tx, in)
	})
}

func (s *TillService) reconcileSessionTx(ctx context.Context, tx pgx.Tx,
	in reconcileSessionInput,
) (TillSession, error) {
	row, err := lockSession(ctx, tx, in.Reference)
	if err != nil {
		return TillSession{}, err
	}
	if err := s.authorizeReconcile(in.Actor, row); err != nil {
		return TillSession{}, err
	}
	action, err := TillSessionState(row.State).Transition(TillSessionStateReconciled)
	if err != nil {
		return TillSession{}, err
	}
	now := s.clock.Now().UTC()
	if err := s.clearSessionPayments(ctx, tx, in, row.Reference, now); err != nil {
		return TillSession{}, err
	}
	if err := s.settleVariance(ctx, tx, in, row, now); err != nil {
		return TillSession{}, err
	}
	updated := reconciledSessionRow(row, string(in.Actor.ID), now)
	if err := updateTillSession(ctx, tx, row.Revision, updated); err != nil {
		return TillSession{}, err
	}
	record := tillSessionRecord(updated, in.Actor, in.RequestID, action, row.State,
		[]string{tillStateField, tillReconciledAtField, tillReconciledByField})
	if err := s.writeHistory(ctx, tx, record, updated); err != nil {
		return TillSession{}, err
	}
	return tillSessionView(updated, true), nil
}

func (s *TillService) authorizeReconcile(actor auth.Principal, row storedTillSession) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if !s.permitted(actor, PermissionSuperviseTill) {
		return domain.NewForbidden(domain.ReasonRoleMissing, tillRolesPointer,
			tillSupervisorRoleDetail)
	}
	if string(actor.ID) == row.Cashier {
		return domain.NewForbidden(domain.ReasonSupervisorIsCashier, tillSupervisorPointer,
			tillSupervisorIsCashierDetail)
	}
	return nil
}

func (s *TillService) clearSessionPayments(ctx context.Context, tx pgx.Tx,
	in reconcileSessionInput, session string, now time.Time,
) error {
	references, err := sessionPaymentsForReconciliation(ctx, tx, session)
	if err != nil {
		return err
	}
	payments := &PaymentService{store: s.store, pack: s.pack, clock: s.clock, writer: s.writer}
	cmd := clearCommand{actor: in.Actor, requestID: in.RequestID, now: now}
	for _, reference := range references {
		row, found, err := lockPaymentByReference(ctx, tx, reference)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		if _, err := payments.clearPaymentTx(ctx, tx, row, cmd); err != nil {
			return err
		}
	}
	return nil
}

func (s *TillService) settleVariance(ctx context.Context, tx pgx.Tx,
	in reconcileSessionInput, session storedTillSession, now time.Time,
) error {
	variance, err := parseSignedMoney(s.pack, session.Variance)
	if err != nil {
		return err
	}
	switch {
	case variance.MinorUnits() < 0:
		return s.settleShortage(ctx, tx, in, session, -variance.MinorUnits(), now)
	case variance.MinorUnits() > 0:
		return s.recordSurplus(ctx, tx, in, session, variance.MinorUnits(), now)
	default:
		return nil
	}
}

func parseSignedMoney(pack *countrypack.Pack, raw string) (domain.Money, error) {
	raw = strings.TrimSpace(raw)
	negative := strings.HasPrefix(raw, "-")
	if negative {
		raw = strings.TrimPrefix(raw, "-")
	}
	money, err := pack.Money(raw)
	if err != nil {
		return domain.Money{}, err
	}
	if negative {
		return domain.NewMoney(pack.Currency, pack.FractionalDigits, -money.MinorUnits())
	}
	return money, nil
}

func (s *TillService) settleShortage(ctx context.Context, tx pgx.Tx,
	in reconcileSessionInput, session storedTillSession, amountMinor int64, now time.Time,
) error {
	shortage, found, err := lockTillShortageBySession(ctx, tx, session.Reference)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	if shortage.State != tillShortageStateOpen {
		return domain.NewConflict(domain.ReasonInvalidState, tillStatePointer,
			tillInvalidStateDetail)
	}
	reference := tillRecoveryReferencePrefix + session.Reference
	if err := s.appendTillNonTaxEvidence(ctx, tx, now, reference,
		s.pack.CashOfficeRecoveryCode(), shortage.Cashier, amountMinor); err != nil {
		return err
	}
	settled := now
	shortage.State = tillShortageStateSettled
	shortage.VoucherNumber = in.VoucherNumber
	shortage.RecoveryPayment = reference
	shortage.SettledAt = &settled
	shortage.Revision++
	if err := updateTillShortage(ctx, tx, shortage.Revision-1, shortage); err != nil {
		return err
	}
	record := audit.HistoryRecord{
		Target: shortage.Reference, TargetKind: tillShortageTargetKind,
		TargetRevision: shortage.Revision, PreviousRevision: shortage.Revision - 1,
		Action: tillShortageSettledAction, Actor: in.Actor.ID,
		Office: string(in.Actor.Office), Outcome: audit.OutcomeSuccess,
		PreviousState: tillShortageStateOpen, NextState: shortage.State,
		ChangedFields: []string{tillStateField, "recovery_payment", "settled_at"},
		Purpose:       tillShortagePurpose, BasisReference: session.PackVersion,
		Channel: channelForPaymentActor(in.Actor), CorrelationReference: in.RequestID,
	}
	return s.writeHistory(ctx, tx, record, shortage)
}

func (s *TillService) recordSurplus(ctx context.Context, tx pgx.Tx,
	in reconcileSessionInput, session storedTillSession, amountMinor int64, now time.Time,
) error {
	reference := tillSurplusReferencePrefix + session.Reference
	return s.appendTillNonTaxEvidence(ctx, tx, now, reference,
		s.pack.CashOfficeSurplusCode(), session.Reference, amountMinor)
}

func (s *TillService) appendTillNonTaxEvidence(ctx context.Context, tx pgx.Tx,
	at time.Time, reference, revenueCode, payerText string, amountMinor int64,
) error {
	if revenueCode == "" {
		return domain.ErrUnavailable
	}
	bankAccount, err := counterPaymentBankAccount(s.pack, countrypack.CashOfficeModeCash)
	if err != nil {
		return err
	}
	money, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, amountMinor)
	if err != nil {
		return err
	}
	message := paymentcontract.Message{
		Message: ActionPaymentCleared,
		Evidence: paymentcontract.Evidence{
			PaymentReference: reference, Amount: money.String(),
			Currency: s.pack.Currency, ValueDate: countrypack.StatutoryDay(s.pack, at),
			Channel: tillCashChannel, BankAccount: bankAccount, PayerText: payerText,
			Target: &paymentcontract.Target{
				Purpose: paymentcontract.PurposeNonTax, RevenueCode: revenueCode,
			},
		},
	}
	payload, issues := paymentcontract.BuildPaymentCleared(message, s.pack.FractionalDigits)
	if len(issues) > 0 {
		return newFieldValidationError(issues...)
	}
	return publishPaymentOrderPaid(ctx, tx, payload, reference, at)
}

func reconciledSessionRow(row storedTillSession, actor string, at time.Time) storedTillSession {
	reconciled := at
	row.State = string(TillSessionStateReconciled)
	row.ReconciledAt = &reconciled
	row.ReconciledBy = actor
	row.UpdatedAt = at
	row.Revision++
	return row
}
