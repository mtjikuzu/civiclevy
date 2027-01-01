package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// RefundReturnedAction is Accounting's answer that a payout returned to credit.
	RefundReturnedAction = "refund_returned"
	refundReturnedSchema = "RefundReturned"
)

// RefundReturnedNotified announces that a returned payout is credit again.
type RefundReturnedNotified struct {
	domain.PayloadSchema
	ClaimReference         string `json:"claim_reference"`
	TaxpayerReference      string `json:"taxpayer_reference"`
	RefundReference        string `json:"refund_reference"`
	PayoutAccountReference string `json:"payout_account_reference"`
	Amount                 string `json:"amount"`
	Reason                 string `json:"reason"`
}

// RefundReturnConsumer marks a claim returned, suspends its payout account and
// publishes the return notice once Accounting returns the payout to credit.
type RefundReturnConsumer struct {
	db     *Store
	clock  clock.Clock
	writer *audit.Writer
}

// NewRefundReturnConsumer builds the refund return consumer.
func NewRefundReturnConsumer(db *Store, c clock.Clock) *RefundReturnConsumer {
	if c == nil {
		c = clock.RealClock{}
	}
	return &RefundReturnConsumer{db: db, clock: c, writer: audit.NewWriter(c)}
}

func (c *RefundReturnConsumer) ready() error {
	if c == nil || c.db == nil || c.clock == nil || c.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Consume handles one Accounting refund_returned event.
func (c *RefundReturnConsumer) Consume(ctx context.Context, event delivery.Event) error {
	if err := c.ready(); err != nil {
		return err
	}
	reference, err := decodeRefundReturnedEvent(event)
	if err != nil {
		return err
	}
	return c.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return c.apply(ctx, tx, reference, event.ID)
	})
}

func decodeRefundReturnedEvent(event delivery.Event) (string, error) {
	if event.Source != accountingcontract.Source {
		return "", fmt.Errorf("%w: unsupported refund return source %q",
			domain.ErrMalformedPayload, event.Source)
	}
	action := event.Action
	if action == "" {
		action, _ = strings.CutPrefix(event.Type, accountingcontract.EventType(""))
	}
	if action != RefundReturnedAction {
		return "", fmt.Errorf("%w: unsupported refund return action %q",
			domain.ErrMalformedPayload, event.Type)
	}
	var payload struct {
		SchemaID         string `json:"schema_id"`
		SchemaVersion    int    `json:"schema_version"`
		RefundReference  string `json:"refund_reference"`
		JournalReference string `json:"journal_reference"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return "", fmt.Errorf("%w: decode refund return: %w", domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, refundReturnedSchema); err != nil {
		return "", err
	}
	if strings.TrimSpace(payload.RefundReference) == "" ||
		payload.RefundReference != event.Subject || strings.TrimSpace(payload.JournalReference) == "" {
		return "", domain.ErrMalformedPayload
	}
	return payload.RefundReference, nil
}

func (c *RefundReturnConsumer) apply(ctx context.Context, tx pgx.Tx,
	reference, eventID string,
) error {
	before, err := lockRefundClaim(ctx, tx, reference)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if before.State != RefundClaimStateQueued && before.State != RefundClaimStatePaid {
		return nil
	}
	at := c.clock.Now().UTC().Truncate(time.Microsecond)
	reason, err := latestPayoutOutcomeReason(ctx, tx, reference)
	if err != nil {
		return err
	}
	if reason == "" {
		reason = payoutOutcomeReasonDefault
	}
	after := before
	after.State = RefundClaimStateReturned
	after.Revision++
	if err := updateRefundClaim(ctx, tx, after); err != nil {
		return err
	}
	if err := suspendReturnedAccount(ctx, tx, c.writer, before, reason, eventID, at); err != nil {
		return err
	}
	if err := publishRefundReturnedNotified(ctx, tx, before, after, reason, at); err != nil {
		return err
	}
	if err := markReturnInstructionAnswered(ctx, tx, reference, eventID, at); err != nil {
		return err
	}
	return WriteHistory(ctx, tx, c.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: refundClaimKind, TargetRevision: after.Revision,
			PreviousRevision: before.Revision, Action: RefundClaimReturnedAction,
			Actor: domain.PrincipalID(accountingActor), Channel: audit.ChannelService,
			Outcome: audit.OutcomeSuccess, PreviousState: before.State, NextState: after.State,
			TaxpayerReference: after.TaxpayerReference, Reason: reason,
			ChangedFields:        []string{instructionStateField, refundFundingRevision},
			CorrelationReference: eventID,
		},
		Before: before, After: after,
	})
}

// Accounting answers a failed or recalled payout with refund_returned, so the
// instruction that asked for it is answered once the ledger has returned the
// money.
func markReturnInstructionAnswered(ctx context.Context, tx pgx.Tx,
	reference, eventID string, at time.Time,
) error {
	return markPayoutInstructionAnswered(ctx, tx, reference, eventID, at,
		refundFailedMessage, refundRecalledMessage)
}

// Accounting answers a payout instruction with its own settlement or return
// reply, so the matching instruction is answered once the ledger confirms it.
func markPayoutInstructionAnswered(ctx context.Context, tx pgx.Tx,
	reference, eventID string, at time.Time, messages ...string,
) error {
	record, err := scanInstruction(tx.QueryRow(ctx, `SELECT `+instructionColumns+` FROM `+instructionTable+`
		WHERE reference=$1 AND message = ANY($2::text[]) AND state=$3
		ORDER BY id DESC LIMIT 1 FOR UPDATE`,
		reference, messages, InstructionStateSent))
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	updated, err := applyInstructionAnswer(ctx, tx, record, InstructionStateAnswered, "", at)
	if err != nil {
		return err
	}
	return writeInstructionHistory(ctx, tx, at, instructionHistory{
		Record: updated, Before: &record, Action: instructionAnsweredAction,
		PreviousState: record.State, NextState: updated.State,
		ChangedFields: answerChangedFields(InstructionStateAnswered),
		Correlation:   eventID,
	})
}

func suspendReturnedAccount(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	claim RefundClaim, reason, eventID string, at time.Time,
) error {
	reference := strings.TrimSpace(claim.PayoutAccountReference)
	if reference == "" {
		return domain.ErrUnavailable
	}
	row, err := lockPayoutAccount(ctx, tx, reference)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// A superseded destination must never become eligible for a suspension lift.
	if row.State == PayoutAccountStateSuspended || row.State == PayoutAccountStateSuperseded {
		return nil
	}
	after, err := updatePayoutAccountState(ctx, tx, row,
		payoutTransition{state: PayoutAccountStateSuspended}, at)
	if err != nil {
		return err
	}
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: payoutAccountTargetKind,
			TargetRevision: after.Revision, PreviousRevision: row.Revision,
			Action: PayoutAccountSuspendedAction, Actor: domain.PrincipalID(accountingActor),
			Outcome: audit.OutcomeSuccess, PreviousState: row.State, NextState: after.State,
			ChangedFields: []string{payoutAccountStateField}, Reason: reason,
			Purpose: payoutAccountPurpose, BasisReference: row.PackVersion,
			Channel: audit.ChannelService, CorrelationReference: eventID,
			TaxpayerReference: row.Taxpayer,
		},
		Before: row, After: after,
	})
}

func publishRefundReturnedNotified(ctx context.Context, tx pgx.Tx,
	before, after RefundClaim, reason string, at time.Time,
) error {
	minor := before.amountMinor
	if before.residualMinor != nil && *before.residualMinor > 0 {
		minor = *before.residualMinor
	}
	money, err := domain.NewMoney(before.Currency, before.fractionalDigits, minor)
	if err != nil {
		return domain.ErrUnavailable
	}
	data, err := json.Marshal(RefundReturnedNotified{
		PayloadSchema:  domain.VersionOne(SchemaRefundReturnedNotified),
		ClaimReference: after.Reference, TaxpayerReference: after.TaxpayerReference,
		RefundReference: after.Reference, PayoutAccountReference: after.PayoutAccountReference,
		Amount: money.String(), Reason: reason,
	})
	if err != nil {
		return fmt.Errorf("encode refund returned notice: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID:   RefundReturnedNotifiedAction + ":" + after.Reference,
		Type: RefundReturnedNotifiedType, Subject: after.Reference, Time: at, Data: data,
	}, after.Revision)
}
