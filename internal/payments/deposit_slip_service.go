package payments

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// DepositSlipDeps are the dependencies for the deposit slip service.
type DepositSlipDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// DepositSlipService groups reconciled takings into deposit slips, records
// their approval and bank receipt, and closes an office day.
type DepositSlipService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewDepositSlipService builds the deposit slip service.
func NewDepositSlipService(deps DepositSlipDeps) *DepositSlipService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &DepositSlipService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
	}
}

func (s *DepositSlipService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (s *DepositSlipService) requireSupervisor(actor auth.Principal) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if !packPermits(s.pack, actor, PermissionSuperviseTill) {
		return domain.NewForbidden(domain.ReasonRoleMissing, depositSlipRolesPointer,
			depositSlipSupervisorDetail)
	}
	return nil
}

// CreateSlip groups one day's reconciled takings for an office and mode into a
// numbered deposit slip awaiting a second supervisor's approval.
func (s *DepositSlipService) CreateSlip(ctx context.Context, actor auth.Principal,
	requestID string, req CreateDepositSlipRequest,
) (DepositSlip, error) {
	if err := s.available(); err != nil {
		return DepositSlip{}, err
	}
	if err := s.requireSupervisor(actor); err != nil {
		return DepositSlip{}, err
	}
	group, issues, err := depositSlipGroupFor(s.pack, actor, req)
	if err != nil {
		return DepositSlip{}, err
	}
	if len(issues) > 0 {
		return DepositSlip{}, newFieldValidationError(issues...)
	}
	var result DepositSlip
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := s.createSlipTx(ctx, tx, actor, requestID, group)
		if err != nil {
			return err
		}
		result = depositSlipView(row)
		return nil
	})
	if err != nil {
		return DepositSlip{}, err
	}
	return result, nil
}

func (s *DepositSlipService) createSlipTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, group depositSlipGroup,
) (storedDepositSlip, error) {
	references, total, err := depositSlipTakings(ctx, tx, group)
	if err != nil {
		return storedDepositSlip{}, err
	}
	if len(references) == 0 {
		return storedDepositSlip{}, domain.NewConflict(domain.ReasonInvalidState,
			depositSlipDayPointer, depositSlipNoTakingsDetail)
	}
	sequence, err := nextDepositSlipNumber(ctx, tx)
	if err != nil {
		return storedDepositSlip{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	row := storedDepositSlip{
		Reference: newDepositSlipReference(), Number: depositSlipNumber(sequence),
		Day: group.Day, Office: group.Office, Mode: group.Mode,
		AmountMinor: total, Currency: s.pack.Currency,
		FractionalDigits: s.pack.FractionalDigits, PaymentReferences: references,
		State: DepositSlipStatePrepared, PreparedBy: string(actor.ID),
		Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := insertDepositSlip(ctx, tx, row); err != nil {
		return storedDepositSlip{}, err
	}
	record := depositSlipRecord(row, actor, requestID, s.pack.Edition,
		depositSlipPreparedAction, "", []string{depositSlipDayField, fieldOffice, "mode",
			paymentOrderFieldAmount, "payment_references", depositSlipStateField})
	if err := s.writeHistory(ctx, tx, record, row); err != nil {
		return storedDepositSlip{}, err
	}
	return row, nil
}

// Decide approves or rejects a prepared slip. The supervisor who prepared the
// slip cannot decide it.
func (s *DepositSlipService) Decide(ctx context.Context, actor auth.Principal,
	requestID, slipRef string, req DepositSlipDecisionRequest,
) (DepositSlip, error) {
	if err := s.available(); err != nil {
		return DepositSlip{}, err
	}
	if err := s.requireSupervisor(actor); err != nil {
		return DepositSlip{}, err
	}
	decision, issue := depositSlipDecisionFor(req.Decision)
	if issue != nil {
		return DepositSlip{}, newFieldValidationError(*issue)
	}
	reason := strings.TrimSpace(req.Reason)
	var result DepositSlip
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockDepositSlip(ctx, tx, strings.TrimSpace(slipRef))
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		outcome, err := depositSlipDecisionTransition(row.State, decision,
			actor.ID, domain.PrincipalID(row.PreparedBy))
		if err != nil {
			return err
		}
		now := s.clock.Now().UTC().Truncate(time.Microsecond)
		previous := row.State
		updated := decidedDepositSlipRow(row, outcome.State, actor, reason, now)
		if err := updateDepositSlip(ctx, tx, row.Revision, updated); err != nil {
			return err
		}
		record := depositSlipRecord(updated, actor, requestID, s.pack.Edition,
			outcome.Action, previous, append(outcome.ChangedFields, "decision_reason"))
		if err := s.writeHistory(ctx, tx, record, updated); err != nil {
			return err
		}
		result = depositSlipView(updated)
		return nil
	})
	if err != nil {
		return DepositSlip{}, err
	}
	return result, nil
}

func decidedDepositSlipRow(row storedDepositSlip, state string, actor auth.Principal,
	reason string, at time.Time,
) storedDepositSlip {
	decided := at
	row.State = state
	row.DecidedBy = string(actor.ID)
	row.DecidedAt = &decided
	row.DecisionReason = reason
	row.UpdatedAt = at
	row.Revision++
	return row
}

// RecordBankReceipt captures the bank's deposit receipt against an approved slip.
func (s *DepositSlipService) RecordBankReceipt(ctx context.Context, actor auth.Principal,
	requestID, slipRef string, req DepositSlipBankReceiptRequest,
) (DepositSlip, error) {
	if err := s.available(); err != nil {
		return DepositSlip{}, err
	}
	if err := s.requireSupervisor(actor); err != nil {
		return DepositSlip{}, err
	}
	receipt, issue := depositSlipBankReceiptFor(req.BankReceipt)
	if issue != nil {
		return DepositSlip{}, newFieldValidationError(*issue)
	}
	var result DepositSlip
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockDepositSlip(ctx, tx, strings.TrimSpace(slipRef))
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		next, err := depositSlipReceiptTransition(row.State)
		if err != nil {
			return err
		}
		now := s.clock.Now().UTC().Truncate(time.Microsecond)
		previous := row.State
		updated := receiptedDepositSlipRow(row, next, actor, receipt, now)
		if err := updateDepositSlip(ctx, tx, row.Revision, updated); err != nil {
			return err
		}
		record := depositSlipRecord(updated, actor, requestID, s.pack.Edition,
			depositSlipReceiptedAction, previous,
			[]string{depositSlipStateField, depositSlipReceiptField,
				depositSlipReceiptedByField, depositSlipReceiptedAtField})
		if err := s.writeHistory(ctx, tx, record, updated); err != nil {
			return err
		}
		result = depositSlipView(updated)
		return nil
	})
	if err != nil {
		return DepositSlip{}, err
	}
	return result, nil
}

func receiptedDepositSlipRow(row storedDepositSlip, state string, actor auth.Principal,
	receipt string, at time.Time,
) storedDepositSlip {
	receipted := at
	row.State = state
	row.BankReceipt = receipt
	row.ReceiptedBy = string(actor.ID)
	row.ReceiptedAt = &receipted
	row.UpdatedAt = at
	row.Revision++
	return row
}

// CloseOfficeDay closes one office day once every session for the day is
// reconciled and every active slip carries the bank's deposit receipt.
func (s *DepositSlipService) CloseOfficeDay(ctx context.Context, actor auth.Principal,
	requestID, office, day string,
) (CashOfficeDay, error) {
	if err := s.available(); err != nil {
		return CashOfficeDay{}, err
	}
	if err := s.requireSupervisor(actor); err != nil {
		return CashOfficeDay{}, err
	}
	input, issues, err := cashOfficeDayInputFor(actor, office, day)
	if err != nil {
		return CashOfficeDay{}, err
	}
	if len(issues) > 0 {
		return CashOfficeDay{}, newFieldValidationError(issues...)
	}
	first, last, err := s.pack.LocalDayBounds(input.Day)
	if err != nil {
		return CashOfficeDay{}, newFieldValidationError(depositSlipIssue(
			depositSlipDayPointer, paymentReasonInvalid, depositSlipDayInvalidDetail))
	}
	var result CashOfficeDay
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := s.closeOfficeDayTx(ctx, tx, actor, requestID, input, first, last)
		if err != nil {
			return err
		}
		result = cashOfficeDayView(row)
		return nil
	})
	if err != nil {
		return CashOfficeDay{}, err
	}
	return result, nil
}

func (s *DepositSlipService) closeOfficeDayTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, input cashOfficeDayInput,
	first, last time.Time,
) (storedCashOfficeDay, error) {
	closed, err := cashOfficeDayClosed(ctx, tx, input.Office, input.Day)
	if err != nil {
		return storedCashOfficeDay{}, err
	}
	if closed {
		return storedCashOfficeDay{}, domain.NewConflict(domain.ReasonInvalidState,
			depositSlipDayPointer, depositSlipDayClosedDetail)
	}
	if err := s.ensureDayReconciled(ctx, tx, input.Office, first, last); err != nil {
		return storedCashOfficeDay{}, err
	}
	if err := s.ensureDayReceipted(ctx, tx, input.Office, input.Day); err != nil {
		return storedCashOfficeDay{}, err
	}
	sessions, err := countOfficeDaySessions(ctx, tx, input.Office, first, last, false)
	if err != nil {
		return storedCashOfficeDay{}, err
	}
	slips, err := countOfficeDaySlips(ctx, tx, input.Office, input.Day, false)
	if err != nil {
		return storedCashOfficeDay{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	row := storedCashOfficeDay{
		Office: input.Office, Day: input.Day, State: CashOfficeDayStateClosed,
		SessionCount: sessions, SlipCount: slips, ClosedBy: string(actor.ID),
		ClosedAt: now, Revision: 1,
	}
	if err := insertCashOfficeDay(ctx, tx, row); err != nil {
		return storedCashOfficeDay{}, err
	}
	record := cashOfficeDayRecord(row, actor, requestID, s.pack.Edition)
	if err := s.writeHistory(ctx, tx, record, row); err != nil {
		return storedCashOfficeDay{}, err
	}
	return row, nil
}

func (s *DepositSlipService) ensureDayReconciled(ctx context.Context, tx pgx.Tx,
	office string, first, last time.Time,
) error {
	unreconciled, err := countOfficeDaySessions(ctx, tx, office, first, last, true)
	if err != nil {
		return err
	}
	if unreconciled > 0 {
		return domain.NewConflict(domain.ReasonTillNotReconciled, "/sessions",
			depositSlipSessionsDetail)
	}
	return nil
}

func (s *DepositSlipService) ensureDayReceipted(ctx context.Context, tx pgx.Tx,
	office, day string,
) error {
	unreceipted, err := countOfficeDaySlips(ctx, tx, office, day, true)
	if err != nil {
		return err
	}
	if unreceipted > 0 {
		return domain.NewConflict(domain.ReasonDepositReceiptMissing, "/slips",
			depositSlipReceiptsDetail)
	}
	return nil
}

func (s *DepositSlipService) writeHistory(ctx context.Context, tx pgx.Tx,
	record audit.HistoryRecord, after any,
) error {
	return WriteHistory(ctx, tx, s.writer, HistoryChange{Record: record, After: after})
}

func depositSlipRecord(row storedDepositSlip, actor auth.Principal, requestID, edition,
	action, previous string, changed []string,
) audit.HistoryRecord {
	return audit.HistoryRecord{
		Target: row.Reference, TargetKind: depositSlipTargetKind,
		TargetRevision: row.Revision, Action: action, Actor: actor.ID,
		Office: string(actor.Office), Outcome: audit.OutcomeSuccess,
		PreviousState: previous, NextState: row.State, ChangedFields: changed,
		Purpose: depositSlipPurpose, BasisReference: edition,
		Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
	}
}

func cashOfficeDayRecord(row storedCashOfficeDay, actor auth.Principal,
	requestID, edition string,
) audit.HistoryRecord {
	return audit.HistoryRecord{
		Target: row.Office + ":" + row.Day, TargetKind: depositSlipDayTargetKind,
		TargetRevision: row.Revision, Action: depositSlipDayClosedAction,
		Actor: actor.ID, Office: string(actor.Office), Outcome: audit.OutcomeSuccess,
		NextState: row.State, ChangedFields: []string{fieldOffice, depositSlipDayField,
			depositSlipStateField, "closed_by", "closed_at"},
		Purpose: depositSlipDayPurpose, BasisReference: edition,
		Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
	}
}
