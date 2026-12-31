package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const accountingActor = accountingcontract.Source

// InstructionAnswer is one Accounting answer delivered to Payments.
type InstructionAnswer struct {
	instructionID                 int64
	EventID                       string
	Outcome                       string
	Source                        string
	Message                       string
	Reference                     string
	LedgerReference               string
	AccountReference              string
	Amount                        string
	Reason                        string
	InstalmentLiabilityReferences []string
	SetOffs                       []paymentcontract.LiabilityAmount
	NetResidual                   string
	VoucherNumber                 string
	AcceleratedAmount             string
	DaysOfDelay                   int
	InterestCredited              string
	Payable                       string
	InstructionReference          string
	Standalone                    bool
	Offsets                       []AgencyOffset
}

// InstructionAnswerHandler reacts to one answer inside the consumer's transaction.
// Returning an error rolls back the answer and asks for redelivery.
type InstructionAnswerHandler func(ctx context.Context, tx pgx.Tx, answer InstructionAnswer) error

// AnswerConsumer records Accounting replies on the instruction row and calls
// its owner in the same transaction.
type AnswerConsumer struct {
	db       *Store
	clock    clock.Clock
	handlers map[string]InstructionAnswerHandler
}

// NewAnswerConsumer builds a consumer with optional handlers keyed by instruction message.
func NewAnswerConsumer(db *Store, c clock.Clock, handlers map[string]InstructionAnswerHandler) *AnswerConsumer {
	copied := make(map[string]InstructionAnswerHandler, len(handlers))
	for message, handler := range handlers {
		if handler != nil {
			copied[message] = handler
		}
	}
	return &AnswerConsumer{db: db, clock: c, handlers: copied}
}

// Consume handles one delivered Accounting answer event. An answer for an
// instruction Payments never sent is acknowledged without a row change.
func (c *AnswerConsumer) Consume(ctx context.Context, event delivery.Event) error {
	if c == nil || c.db == nil || c.clock == nil {
		return domain.ErrUnavailable
	}
	answer, keep, err := decodeInstructionAnswer(event)
	if err != nil || !keep {
		return err
	}
	now := c.clock.Now().UTC()
	return c.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return c.apply(ctx, tx, answer, now)
	})
}

func (c *AnswerConsumer) apply(ctx context.Context, tx pgx.Tx, answer InstructionAnswer, now time.Time) error {
	// A cumulative offset reply can answer several instructions atomically.
	if answer.Standalone || len(answer.Offsets) > 0 {
		handler := c.handlers[answer.Message]
		if handler == nil {
			return nil
		}
		return handler(ctx, tx, answer)
	}
	record, found, err := lockAnsweredInstruction(ctx, tx, answer)
	if err != nil || !found || record.State != InstructionStateSent {
		return err
	}
	answer.Message, answer.instructionID = record.Message, record.ID
	if answer.Message == paymentcontract.RefundInterestAction && answer.InstructionReference == "" {
		answer.InstructionReference = record.Reference
	}
	handler := c.handlers[answer.Message]
	if err := recordInstructionAnswer(ctx, tx, record, answer, now); err != nil || handler == nil {
		return err
	}
	return handler(ctx, tx, answer)
}

func recordInstructionAnswer(ctx context.Context, tx pgx.Tx, record instructionRecord, answer InstructionAnswer, now time.Time) error {
	updated, err := applyInstructionAnswer(ctx, tx, record, answer.Outcome, answer.Reason, now)
	if err != nil {
		return err
	}
	if err := writeInstructionHistory(ctx, tx, now, instructionHistory{
		Record: updated, Before: &record, Action: answerHistoryAction(answer.Outcome),
		PreviousState: record.State, NextState: answer.Outcome,
		ChangedFields: answerChangedFields(answer.Outcome), Reason: answer.Reason,
		Correlation: answer.EventID, Actor: domain.PrincipalID(accountingActor),
		Channel: audit.ChannelService,
	}); err != nil {
		return err
	}
	if answer.Outcome == InstructionStateAnswered {
		return appendParkedInstruction(ctx, tx, now, updated, answer.EventID)
	}
	return nil
}

func answerHistoryAction(outcome string) string {
	if outcome == InstructionStateRefused {
		return instructionRefusedAction
	}
	return instructionAnsweredAction
}

func answerChangedFields(outcome string) []string {
	if outcome == InstructionStateRefused {
		return []string{instructionStateField, "refused_at", "reason"}
	}
	return []string{instructionStateField, "answered_at"}
}

func decodeInstructionAnswer(event delivery.Event) (InstructionAnswer, bool, error) {
	if event.Source != accountingcontract.Source {
		return InstructionAnswer{}, false, fmt.Errorf("%w: unsupported answer source %q",
			domain.ErrMalformedPayload, event.Source)
	}
	action := event.Action
	if action == "" {
		action, _ = strings.CutPrefix(event.Type, accountingcontract.EventType(""))
	}
	switch action {
	case accountingcontract.ActionRefundOffsetApplied:
		return decodeAgencyOffsets(event)
	case RefundReadyAction:
		return decodeRefundReady(event)
	case RefundReservedAction:
		return decodeRefundReserved(event)
	case PlanBookedAction:
		return decodePlanBooked(event)
	case PlanSettledAction:
		return decodePlanSettled(event)
	case PlanUnwoundAction:
		return decodePlanUnwound(event)
	case accountingcontract.ActionRefundInterestCredited:
		return decodeRefundInterestCredited(event)
	case accountingcontract.ActionInstructionApplied:
		return decodeAppliedAnswer(event)
	case accountingcontract.ActionInstructionRefused:
		return decodeRefusedAnswer(event)
	default:
		return InstructionAnswer{}, false, fmt.Errorf("%w: unsupported answer type %q",
			domain.ErrMalformedPayload, event.Type)
	}
}

type appliedAnswerPayload struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
	Message       string `json:"message"`
	Reference     string `json:"reference"`
	Subject       string `json:"subject"`
}

func decodeAppliedAnswer(event delivery.Event) (InstructionAnswer, bool, error) {
	var payload appliedAnswerPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return InstructionAnswer{}, false, fmt.Errorf("%w: decode instruction_applied: %w",
			domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion,
		accountingcontract.SchemaInstructionApplied); err != nil {
		return InstructionAnswer{}, false, err
	}
	if strings.TrimSpace(payload.Message) == "" || strings.TrimSpace(payload.Reference) == "" ||
		strings.TrimSpace(payload.Subject) == "" {
		return InstructionAnswer{}, false, fmt.Errorf("%w: incomplete instruction_applied payload",
			domain.ErrMalformedPayload)
	}
	return InstructionAnswer{
		EventID: event.ID, Outcome: InstructionStateAnswered, Source: Source,
		Message: payload.Message, Reference: payload.Subject, LedgerReference: payload.Reference,
	}, true, nil
}

type refusedAnswerPayload struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
	Source        string `json:"source"`
	Message       string `json:"message"`
	Reference     string `json:"reference"`
	Reason        string `json:"reason"`
}

func decodeRefusedAnswer(event delivery.Event) (InstructionAnswer, bool, error) {
	var payload refusedAnswerPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return InstructionAnswer{}, false, fmt.Errorf("%w: decode instruction_refused: %w",
			domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion,
		accountingcontract.SchemaInstructionRefused); err != nil {
		return InstructionAnswer{}, false, err
	}
	if strings.TrimSpace(payload.Source) == "" || strings.TrimSpace(payload.Message) == "" ||
		strings.TrimSpace(payload.Reference) == "" || strings.TrimSpace(payload.Reason) == "" {
		return InstructionAnswer{}, false, fmt.Errorf("%w: incomplete instruction_refused payload",
			domain.ErrMalformedPayload)
	}
	if payload.Source != Source {
		return InstructionAnswer{}, false, nil
	}
	return InstructionAnswer{
		EventID: event.ID, Outcome: InstructionStateRefused, Source: payload.Source,
		Message: payload.Message, Reference: payload.Reference, Reason: payload.Reason,
		InstructionReference: refusedInstructionReference(event.ID, payload),
	}, true, nil
}

func refusedInstructionReference(eventID string, payload refusedAnswerPayload) string {
	if payload.Message != paymentcontract.RefundInterestAction {
		return ""
	}
	return refundInterestInstructionReference(eventID, payload.Reference)
}

func checkAnswerSchema(schemaID string, version int, want string) error {
	if schemaID == "" || version == 0 {
		return fmt.Errorf("%w: missing answer schema marker", domain.ErrMalformedPayload)
	}
	return domain.PayloadSchema{SchemaID: schemaID, SchemaVersion: version}.
		CheckSchema(want, accountingcontract.SchemaVersion)
}
