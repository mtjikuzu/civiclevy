package payments

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// PayoutOutcomeService records failed, recalled and unclaimed payouts.
type PayoutOutcomeService struct {
	*PayoutStatusService
}

// NewPayoutOutcomeService builds the payout outcome service.
func NewPayoutOutcomeService(deps PayoutStatusDeps) *PayoutOutcomeService {
	return &PayoutOutcomeService{PayoutStatusService: NewPayoutStatusService(deps)}
}

func (s *PayoutOutcomeService) available() error {
	if s == nil || s.PayoutStatusService == nil {
		return domain.ErrUnavailable
	}
	return s.PayoutStatusService.available()
}

type payoutInstructionTransition struct {
	tx        pgx.Tx
	batch     storedPayoutBatch
	before    storedPayoutInstruction
	decision  payoutOutcomeDecision
	reason    string
	actor     auth.Principal
	requestID string
	jobRun    string
	at        time.Time
	writer    *audit.Writer
	pack      *countrypack.Pack
}

func applyPayoutInstructionDecision(ctx context.Context,
	in payoutInstructionTransition,
) (storedPayoutInstruction, error) {
	if err := updatePayoutInstructionOutcome(ctx, in.tx, in.batch.Reference,
		in.before.LineNumber, in.before.State, in.decision.to); err != nil {
		return storedPayoutInstruction{}, err
	}
	if err := in.recoverPayout(ctx); err != nil {
		return storedPayoutInstruction{}, err
	}
	after := in.before
	after.State = in.decision.to
	if err := writePayoutInstructionDecision(ctx, in, after); err != nil {
		return storedPayoutInstruction{}, err
	}
	return after, nil
}

func sendPayoutRefundDecision(ctx context.Context, tx pgx.Tx,
	decision payoutOutcomeDecision, claimReference string, at time.Time,
) error {
	payload := &paymentcontract.Refund{RefundReference: claimReference}
	*payload.Marker() = domain.VersionOne(decision.schema)
	_, err := AppendInstruction(ctx, tx, at, InstructionRequest{
		Message: decision.message, Reference: claimReference, Payload: payload,
	})
	return err
}

func writePayoutInstructionDecision(ctx context.Context, in payoutInstructionTransition,
	after storedPayoutInstruction,
) error {
	beforeView, err := payoutBatchInstructionView(in.batch.Currency, in.batch.FractionalDigits, in.before)
	if err != nil {
		return err
	}
	afterView, err := payoutBatchInstructionView(in.batch.Currency, in.batch.FractionalDigits, after)
	if err != nil {
		return err
	}
	change := payoutInstructionRecord(payoutHistoryInput{
		action: in.decision.action, actor: in.actor, requestID: in.requestID,
		previousState: in.before.State, fields: []string{payoutBatchStateField},
	}, in.pack, in.batch.Reference, &beforeView, afterView)
	change.Record.Reason = in.reason
	change.JobRun = in.jobRun
	return WriteHistory(ctx, in.tx, in.writer, change)
}

// RecordOutcome records an officer's outcome for one payout instruction.
func (s *PayoutOutcomeService) RecordOutcome(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PayoutOutcomeRequest,
) (PayoutInstruction, error) {
	if err := s.available(); err != nil {
		return PayoutInstruction{}, err
	}
	if err := s.authorize(actor); err != nil {
		return PayoutInstruction{}, err
	}
	decision, err := normalizePayoutOutcome(req.Outcome)
	if err != nil {
		return PayoutInstruction{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PayoutInstruction{}, domain.ErrNotFound
	}
	var out PayoutInstruction
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		before, err := findPayoutInstructionByReference(ctx, tx, reference)
		if err != nil {
			return err
		}
		if err := checkPayoutOutcomeState(before.State, decision); err != nil {
			return err
		}
		// Serialize with channel handoff and status imports. The conditional
		// instruction update below rechecks state after any lock wait.
		batch, err := loadPayoutBatch(ctx, tx, before.BatchReference, true)
		if err != nil {
			return err
		}
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = decision.stateLabel
		}
		after, err := applyPayoutInstructionDecision(ctx, payoutInstructionTransition{
			tx: tx, batch: batch, before: before, decision: decision, reason: reason,
			actor: actor, requestID: requestID, pack: s.pack, writer: s.writer,
			at: s.clock.Now().UTC().Truncate(time.Microsecond),
		})
		if err != nil {
			return err
		}
		out, err = payoutBatchInstructionView(batch.Currency, batch.FractionalDigits, after)
		return err
	})
	if err != nil {
		return PayoutInstruction{}, err
	}
	return out, nil
}

func checkPayoutOutcomeState(state string, decision payoutOutcomeDecision) error {
	if payoutInstructionTerminal(state) {
		return payoutOutcomeStateConflict()
	}
	if state == decision.from {
		return nil
	}
	if state == PayoutInstructionStateSettled || decision.from == PayoutInstructionStateSent {
		return payoutOutcomeStateConflict()
	}
	return payoutOutcomeInvalidState()
}
