package payments

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// paymentClearPart is one piece of a payment split across the order's targets.
type paymentClearPart struct {
	Number      int
	AmountMinor int64
	Target      *paymentcontract.Target
}

type clearCommand struct {
	actor     auth.Principal
	requestID string
	jobRun    string
	now       time.Time
	valueOn   string
}

// Clear moves one received payment to cleared and sends its evidence once.
// Repeating a clearance returns the cleared payment without sending again.
func (s *PaymentService) Clear(ctx context.Context, actor auth.Principal,
	requestID, reference string,
) (Payment, error) {
	if err := s.available(); err != nil {
		return Payment{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return Payment{}, domain.ErrNotFound
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	var result Payment
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockPaymentByReference(ctx, tx, reference)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		result, err = s.clearPaymentTx(ctx, tx, row,
			clearCommand{actor: actor, requestID: requestID, now: now})
		return err
	})
	if err != nil {
		return Payment{}, err
	}
	return result, nil
}

func (s *PaymentService) clearPaymentTx(ctx context.Context, tx pgx.Tx,
	row storedPayment, cmd clearCommand,
) (Payment, error) {
	if row.State == PaymentStateCleared {
		return paymentView(row)
	}
	if row.State == PaymentStateCancelled {
		return Payment{}, domain.NewConflict(domain.ReasonInvalidState, paymentStatePointer,
			"A cancelled payment cannot be cleared.")
	}
	before, err := paymentView(row)
	if err != nil {
		return Payment{}, err
	}
	outcomes, err := s.sendClearedEvidence(ctx, tx, row, cmd.now, cmd.valueOn)
	if err != nil {
		return Payment{}, err
	}
	row.Outcomes = outcomes
	row.State = PaymentStateCleared
	row.Revision++
	row.UpdatedAt = cmd.now
	if err := updatePaymentState(ctx, tx, row); err != nil {
		return Payment{}, err
	}
	after, err := paymentView(row)
	if err != nil {
		return Payment{}, err
	}
	err = WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: paymentTargetKind,
			TargetRevision: row.Revision, PreviousRevision: row.Revision - 1,
			Action: paymentClearedAction, Actor: cmd.actor.ID,
			Office: string(cmd.actor.Office), PreviousState: before.State,
			NextState: row.State, ChangedFields: []string{paymentFieldState},
			Purpose: paymentPurpose, BasisReference: row.PackVersion,
			Channel: channelForPaymentActor(cmd.actor), CorrelationReference: cmd.requestID,
		},
		Before: before, After: after, JobRun: cmd.jobRun,
	})
	if err != nil {
		return Payment{}, err
	}
	return after, nil
}

func (s *PaymentService) sendClearedEvidence(ctx context.Context, tx pgx.Tx,
	row storedPayment, at time.Time, valueOn string,
) ([]storedPaymentPartOutcome, error) {
	order, err := loadPaymentOrderForClear(ctx, tx, row.PaymentReference)
	if err != nil {
		return nil, err
	}
	// A payment on a channel outside its dates is still recorded, but its
	// evidence carries no target so the ledger holds the money in suspense.
	if !s.pack.PaymentChannelInEffect(row.Channel, row.ValueOn) {
		order = nil
	}
	parts, err := splitPaymentParts(row.AmountMinor, order)
	if err != nil {
		return nil, err
	}
	outcomes := make([]storedPaymentPartOutcome, 0, len(parts))
	for _, part := range parts {
		message, err := clearedMessageForPart(row, part, valueOn)
		if err != nil {
			return nil, err
		}
		payload, issues := BuildPaymentCleared(message, row.FractionalDigits)
		if len(issues) > 0 {
			return nil, fmt.Errorf("%w: cleared payment evidence: %v",
				domain.ErrMalformedPayload, issues[0].Reason)
		}
		if entryReference := clearedEvidenceBankReference(row.Part); entryReference != "" {
			payload.SchemaVersion = 2
			payload.BankEntryReference = entryReference
		}
		outcome := pendingPartOutcome(row.Reference, part, at)
		if err := insertPendingPartOutcome(ctx, tx, outcome); err != nil {
			return nil, err
		}
		outcomes = append(outcomes, outcome)
		if _, err := AppendInstruction(ctx, tx, at, InstructionRequest{
			Message: ActionPaymentCleared, Reference: payload.PaymentReference,
			Payload: payload,
		}); err != nil {
			return nil, err
		}
	}
	return outcomes, nil
}

func clearedMessageForPart(row storedPayment, part paymentClearPart, valueOn string) (Message, error) {
	if valueOn == "" {
		valueOn = row.ValueOn
	}
	money, err := domain.NewMoney(row.Currency, row.FractionalDigits, part.AmountMinor)
	if err != nil {
		return Message{}, fmt.Errorf("render cleared payment part: %w", err)
	}
	return Message{
		Message: ActionPaymentCleared,
		Evidence: Evidence{
			PaymentReference: partEvidenceReference(row.Reference, part.Number),
			Amount:           money.String(), Currency: row.Currency,
			ValueDate: valueOn, Channel: row.Channel,
			BankAccount: row.BankAccount, PayerText: row.PayerReference,
			Target: part.Target,
		},
	}, nil
}

func partEvidenceReference(reference string, partNumber int) string {
	return fmt.Sprintf("%s-%d", reference, partNumber)
}

func clearedEvidenceBankReference(part storedPaymentPart) string {
	if reference := strings.TrimSpace(part.ProviderReference); reference != "" {
		return reference
	}
	return strings.TrimSpace(part.EntryReference)
}

func loadPaymentOrderForClear(ctx context.Context, db store.DBTX,
	reference string,
) (*storedPaymentOrder, error) {
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return nil, nil
	}
	row, found, err := loadPaymentOrderByReference(ctx, db, reference)
	if err != nil || !found {
		return nil, err
	}
	lines, err := loadPaymentOrderLines(ctx, db, row.Reference)
	if err != nil {
		return nil, err
	}
	row.Lines = lines
	return &row, nil
}

func splitPaymentParts(amountMinor int64, order *storedPaymentOrder) ([]paymentClearPart, error) {
	if amountMinor <= 0 {
		return nil, fmt.Errorf("%w: payment amount must be positive", domain.ErrMalformedPayload)
	}
	if order == nil {
		return []paymentClearPart{{Number: 1, AmountMinor: amountMinor}}, nil
	}
	if len(order.Lines) > 0 {
		return splitOrderLines(amountMinor, *order), nil
	}
	return splitSingleOrder(amountMinor, *order), nil
}

func splitOrderLines(amountMinor int64, order storedPaymentOrder) []paymentClearPart {
	remaining := amountMinor
	parts := make([]paymentClearPart, 0, len(order.Lines)+1)
	for _, line := range order.Lines {
		if remaining == 0 {
			break
		}
		take := min(line.AmountMinor, remaining)
		if take <= 0 {
			continue
		}
		parts = append(parts, paymentClearPart{
			Number: len(parts) + 1, AmountMinor: take, Target: lineTarget(line),
		})
		remaining -= take
	}
	if remaining > 0 {
		parts = append(parts, paymentClearPart{
			Number: len(parts) + 1, AmountMinor: remaining, Target: accountTarget(order),
		})
	}
	return parts
}

func splitSingleOrder(amountMinor int64, order storedPaymentOrder) []paymentClearPart {
	target := singleOrderTarget(order)
	if target == nil {
		return []paymentClearPart{{Number: 1, AmountMinor: amountMinor}}
	}
	targetAmount := amountMinor
	if order.Kind != PaymentOrderKindAdvance && order.Kind != PaymentOrderKindAccount &&
		order.AmountMinor > 0 && order.AmountMinor < targetAmount {
		targetAmount = order.AmountMinor
	}
	parts := []paymentClearPart{{Number: 1, AmountMinor: targetAmount, Target: target}}
	if remaining := amountMinor - targetAmount; remaining > 0 {
		parts = append(parts, paymentClearPart{
			Number: 2, AmountMinor: remaining, Target: accountTarget(order),
		})
	}
	return parts
}

func lineTarget(line storedPaymentOrderLine) *paymentcontract.Target {
	if !paymentcontract.ValidTarget(line.RegistrationReference, line.TaxType,
		line.LiabilityReference, "", "", "", "") {
		return nil
	}
	return &paymentcontract.Target{
		RegistrationReference: line.RegistrationReference, TaxType: line.TaxType,
		LiabilityReference: line.LiabilityReference,
	}
}

func accountTarget(order storedPaymentOrder) *paymentcontract.Target {
	if !paymentcontract.ValidTarget(order.RegistrationReference, order.TaxType,
		"", "", "", "", "") {
		return nil
	}
	return &paymentcontract.Target{
		RegistrationReference: order.RegistrationReference, TaxType: order.TaxType,
	}
}

func singleOrderTarget(order storedPaymentOrder) *paymentcontract.Target {
	switch order.Kind {
	case PaymentOrderKindNonTax:
		if strings.TrimSpace(order.RevenueCode) == "" {
			return nil
		}
		return &paymentcontract.Target{
			Purpose: paymentcontract.PurposeNonTax, RevenueCode: order.RevenueCode,
		}
	case PaymentOrderKindAdvance:
		if paymentcontract.ValidTarget(order.RegistrationReference, order.TaxType,
			"", order.PeriodStart, order.PeriodEnd, "", paymentcontract.PurposeAdvance) {
			return &paymentcontract.Target{
				RegistrationReference: order.RegistrationReference, TaxType: order.TaxType,
				PeriodStart: order.PeriodStart, PeriodEnd: order.PeriodEnd,
				Purpose: paymentcontract.PurposeAdvance,
			}
		}
	case PaymentOrderKindPlan:
		if paymentcontract.ValidTarget(order.RegistrationReference, order.TaxType,
			"", "", "", order.PlanReference, "") {
			return &paymentcontract.Target{
				RegistrationReference: order.RegistrationReference, TaxType: order.TaxType,
				PlanReference: order.PlanReference,
			}
		}
	}
	if paymentcontract.ValidTarget(order.RegistrationReference, order.TaxType,
		order.LiabilityReference, "", "", "", "") {
		return &paymentcontract.Target{
			RegistrationReference: order.RegistrationReference, TaxType: order.TaxType,
			LiabilityReference: order.LiabilityReference,
		}
	}
	return accountTarget(order)
}
