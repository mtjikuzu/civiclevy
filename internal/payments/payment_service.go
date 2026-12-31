package payments

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// PaymentDeps are the dependencies for the payment service.
type PaymentDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// PaymentService records payments for every intake and reads them back.
type PaymentService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewPaymentService builds the payment service.
func NewPaymentService(deps PaymentDeps) *PaymentService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &PaymentService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
	}
}

func (s *PaymentService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Record stores one received payment under its arrival identity. Repeating
// the same identity with the same content returns the first payment.
func (s *PaymentService) Record(ctx context.Context, actor auth.Principal,
	requestID string, req RecordPaymentRequest,
) (Payment, error) {
	if err := s.available(); err != nil {
		return Payment{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	value, issues := paymentValueFor(s.pack, countrypack.StatutoryDay(s.pack, now), req)
	if len(issues) > 0 {
		return Payment{}, newFieldValidationError(issues...)
	}
	cmd := paymentCommand{
		actor: actor, requestID: requestID, now: now, value: value, cleared: req.Cleared,
	}
	var result Payment
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordPaymentTx(ctx, tx, cmd, &result)
	})
	if err != nil {
		return Payment{}, err
	}
	return result, nil
}

func (s *PaymentService) recordPaymentTx(ctx context.Context, tx pgx.Tx, cmd paymentCommand, result *Payment) error {
	existing, found, err := lockPaymentByIdentity(ctx, tx, cmd.value.Identity)
	if err != nil {
		return err
	}
	if found {
		return s.useExistingPayment(ctx, tx, cmd, existing, result)
	}
	// A report may confirm an older callback after sunset. Only new payments
	// need a channel active on the booked value day.
	if cmd.settlement {
		v := cmd.value
		if _, ok := callbackChannel(s.pack, v.Identity.Provider, v.Channel, v.ValueOn); !ok {
			return domain.NewConflict(domain.ReasonChannelNotAllowed, paymentChannelPointer,
				"Provider channel was not active on the value day.")
		}
	}
	return s.insertPayment(ctx, tx, cmd, result)
}

func (s *PaymentService) useExistingPayment(ctx context.Context, tx pgx.Tx,
	cmd paymentCommand, existing storedPayment, result *Payment,
) error {
	if !cmd.matchesExisting(existing) {
		return domain.NewConflict(domain.ReasonPaymentReferenceConflict,
			cmd.value.Identity.conflictPointer(), paymentConflictDetail)
	}
	if cmd.cleared && existing.State != PaymentStateCleared {
		locked, found, err := lockPaymentByReference(ctx, tx, existing.Reference)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		view, err := s.clearPaymentTx(ctx, tx, locked,
			clearCommand{actor: cmd.actor, requestID: cmd.requestID, now: cmd.now, jobRun: cmd.jobRun})
		if err != nil {
			return err
		}
		*result = view
		return nil
	}
	view, err := paymentView(existing)
	if err != nil {
		return err
	}
	*result = view
	return nil
}

func sealPaymentPayerNumber(tx pgx.Tx, payerNumber string) ([]byte, error) {
	if payerNumber == "" {
		return nil, nil
	}
	sealed, err := store.ProfileKey(tx).Seal([]byte(payerNumber))
	if err != nil {
		return nil, fmt.Errorf("seal payment payer number: %w", err)
	}
	return sealed, nil
}

type paymentCommand struct {
	actor       auth.Principal
	requestID   string
	jobRun      string
	now         time.Time
	value       paymentValue
	cleared     bool
	settlement  bool
	openBanking bool
}

func (s *PaymentService) insertPayment(ctx context.Context, tx pgx.Tx,
	cmd paymentCommand, result *Payment,
) error {
	state := PaymentStateReceived
	action := paymentReceivedAction
	if cmd.cleared {
		state = PaymentStateCleared
		action = paymentClearedAction
	}
	payerNumberCipher, err := sealPaymentPayerNumber(tx, cmd.value.PayerNumber)
	if err != nil {
		return err
	}
	row := storedPayment{
		Reference: newPaymentReference(), PaymentReference: cmd.value.PaymentReference,
		State: state, Channel: cmd.value.Channel, BankAccount: cmd.value.BankAccount,
		ValueOn: cmd.value.ValueOn, AmountMinor: cmd.value.AmountMinor,
		Currency: cmd.value.Currency, FractionalDigits: cmd.value.FractionalDigits,
		PayerReference: cmd.value.PayerReference, PayerNumberCipher: payerNumberCipher,
		PackVersion: cmd.value.PackVersion, Revision: 1, CreatedAt: cmd.now, UpdatedAt: cmd.now,
	}
	part := paymentPartFor(row.Reference, cmd.value, cmd.now)
	row.Part = part
	if err := insertPayment(ctx, tx, row); err != nil {
		return err
	}
	if err := insertPaymentPart(ctx, tx, part); err != nil {
		return err
	}
	if cmd.cleared {
		outcomes, err := s.sendClearedEvidence(ctx, tx, row, cmd.now, "")
		if err != nil {
			return err
		}
		row.Outcomes = outcomes
	}
	view, err := paymentView(row)
	if err != nil {
		return err
	}
	*result = view
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: paymentTargetKind,
			TargetRevision: row.Revision, Action: action,
			Actor: cmd.actor.ID, Office: string(cmd.actor.Office), Outcome: audit.OutcomeSuccess,
			NextState: row.State, ChangedFields: paymentChangedFields(cmd.value.Identity),
			Purpose: paymentPurpose, BasisReference: cmd.value.PackVersion,
			Channel: channelForPaymentActor(cmd.actor), CorrelationReference: cmd.requestID,
		},
		After: view, JobRun: cmd.jobRun,
	})
}

// Get returns one recorded payment to Payments staff and records the read.
func (s *PaymentService) Get(ctx context.Context, actor auth.Principal,
	requestID, reference string,
) (Payment, error) {
	if err := s.available(); err != nil {
		return Payment{}, err
	}
	if !hasPaymentStaffRole(actor) {
		return Payment{}, domain.NewForbidden(domain.ReasonRoleMissing,
			"/roles", paymentRoleRequiredDetail)
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return Payment{}, domain.ErrNotFound
	}
	var view Payment
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := loadPaymentByReference(ctx, tx, reference)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		view, err = paymentView(row)
		if err != nil {
			return err
		}
		return s.writer.RecordRead(ctx, tx, audit.Event{
			Actor: actor.ID, Office: string(actor.Office),
			Channel: channelForPaymentActor(actor), Purpose: audit.PurposeReadDetail,
			Correlation: requestID, Target: reference, TargetKind: paymentTargetKind,
		})
	})
	if err != nil {
		return Payment{}, err
	}
	return view, nil
}

// ParityChecks reads the latest comparison for each active bank account on a value day.
func (s *PaymentService) ParityChecks(ctx context.Context, actor auth.Principal, requestID, day string) ([]ParityCheck, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	event := audit.Event{
		Actor: actor.ID, Office: string(actor.Office), Channel: channelForPaymentActor(actor),
		Purpose: audit.PurposeReadDetail, Correlation: requestID, TargetKind: parityTarget, Target: parityTarget,
	}
	allowed := hasPaymentStaffRole(actor)
	var checks []ParityCheck
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !allowed {
			event.Reason = string(domain.ReasonRoleMissing)
			return s.writer.RecordReadDenied(ctx, tx, event)
		}
		if _, err := time.Parse(time.DateOnly, day); err != nil {
			return domain.ErrNotFound
		}
		items, err := readParityChecks(ctx, tx, day)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return domain.ErrNotFound
		}
		checks = items
		event.Target = day
		return s.writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", paymentRoleRequiredDetail)
	}
	return checks, nil
}
