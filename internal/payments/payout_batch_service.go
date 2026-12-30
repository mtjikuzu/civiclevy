package payments

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const payoutBatchUniqueLiveClaim = "payout_instruction_live_claim_idx"

// PayoutBatchDeps are the dependencies for the payout batch service.
type PayoutBatchDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// PayoutBatchService prepares, reads and withdraws payout batches.
type PayoutBatchService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewPayoutBatchService builds the payout batch service.
func NewPayoutBatchService(deps PayoutBatchDeps) *PayoutBatchService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &PayoutBatchService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
	}
}

func (s *PayoutBatchService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (s *PayoutBatchService) releasePayoutRoles() []string {
	if s == nil || s.pack == nil {
		return nil
	}
	return append([]string(nil), s.pack.Permissions[PermissionReleasePayout]...)
}

func (s *PayoutBatchService) permitted(actor auth.Principal) bool {
	return slices.ContainsFunc(s.releasePayoutRoles(), func(role string) bool {
		return actor.HasRole(auth.Role(role))
	})
}

func payoutBatchRoleRequired() error {
	return domain.NewForbidden(domain.ReasonRoleMissing, payoutBatchRolesPointer, payoutBatchRoleDetail)
}

func (s *PayoutBatchService) authorize(actor auth.Principal) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if !s.permitted(actor) {
		return payoutBatchRoleRequired()
	}
	return nil
}

// Prepare creates a prepared batch with one queued instruction per claim.
func (s *PayoutBatchService) Prepare(ctx context.Context, actor auth.Principal,
	requestID string, req PayoutBatchRequest,
) (PayoutBatch, error) {
	if err := s.available(); err != nil {
		return PayoutBatch{}, err
	}
	if err := s.authorize(actor); err != nil {
		return PayoutBatch{}, err
	}
	refs, err := parsePayoutBatchRequest(req)
	if err != nil {
		return PayoutBatch{}, err
	}
	var out PayoutBatch
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.prepareTx(ctx, tx, actor, requestID, refs)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return PayoutBatch{}, err
	}
	return out, nil
}

func (s *PayoutBatchService) prepareTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, refs []string,
) (PayoutBatch, error) {
	ordered, err := s.loadPreparedClaims(ctx, tx, refs)
	if err != nil {
		return PayoutBatch{}, err
	}
	if err := guardPayoutBatchClaims(ctx, tx, refs); err != nil {
		return PayoutBatch{}, err
	}
	for _, claim := range ordered {
		if _, err := LockRefundDestination(ctx, tx, claim.TaxpayerReference,
			claim.PayoutAccountReference); err != nil {
			return PayoutBatch{}, err
		}
	}
	totalMinor, err := payoutBatchTotal(s.pack, ordered)
	if err != nil {
		return PayoutBatch{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	row := storedPayoutBatch{
		State: PayoutBatchStatePrepared, Currency: s.pack.Currency,
		FractionalDigits: s.pack.FractionalDigits, TotalMinor: totalMinor,
		PreparedBy: string(actor.ID), PreparedAt: now, Revision: 1,
	}
	reference, err := insertPayoutBatch(ctx, tx, row)
	if err != nil {
		return PayoutBatch{}, err
	}
	row.Reference = reference
	instructions, err := s.insertPayoutInstructions(ctx, tx, row, ordered, now)
	if err != nil {
		return PayoutBatch{}, err
	}
	view, err := payoutBatchView(row, instructions)
	if err != nil {
		return PayoutBatch{}, err
	}
	if err := s.writePreparedHistory(ctx, tx, actor, requestID, view); err != nil {
		return PayoutBatch{}, err
	}
	return view, nil
}

func (s *PayoutBatchService) loadPreparedClaims(ctx context.Context, tx pgx.Tx,
	refs []string,
) ([]RefundClaim, error) {
	claims, err := lockRefundClaims(ctx, tx, refs)
	if err != nil {
		return nil, err
	}
	live, err := livePayoutBatchClaims(ctx, tx, refs)
	if err != nil {
		return nil, err
	}
	ordered := make([]RefundClaim, 0, len(refs))
	for i, ref := range refs {
		claim := claims[ref]
		if !payoutBatchClaimReady(s.pack, claim) {
			return nil, newFieldValidationError(payoutBatchIssue(
				claimPointer(i), payoutBatchClaimDetail))
		}
		if live[ref] {
			return nil, newFieldValidationError(payoutBatchIssue(
				claimPointer(i), payoutBatchBatchedDetail))
		}
		ordered = append(ordered, claim)
	}
	return ordered, nil
}

func claimPointer(index int) string {
	return fmt.Sprintf("%s/%d", payoutBatchClaimsPointer, index)
}

const payoutBatchClaimsPointer = "/claims"

func (s *PayoutBatchService) insertPayoutInstructions(ctx context.Context, tx pgx.Tx,
	row storedPayoutBatch, claims []RefundClaim, now time.Time,
) ([]storedPayoutInstruction, error) {
	out := make([]storedPayoutInstruction, 0, len(claims))
	for i, claim := range claims {
		endToEndID, err := payoutInstructionEndToEndID(claim.Reference)
		if err != nil {
			return nil, err
		}
		instruction := storedPayoutInstruction{
			BatchReference: row.Reference, LineNumber: i + 1,
			ClaimReference: claim.Reference, PayoutAccountReference: claim.PayoutAccountReference,
			EndToEndID: endToEndID, AmountMinor: *claim.residualMinor,
			State: PayoutInstructionStateQueued, CreatedAt: now,
		}
		if err := insertPayoutInstruction(ctx, tx, instruction); err != nil {
			if isUniqueViolation(err, payoutBatchUniqueLiveClaim) {
				return nil, newFieldValidationError(payoutBatchIssue(
					claimPointer(i), payoutBatchBatchedDetail))
			}
			return nil, err
		}
		out = append(out, instruction)
	}
	return out, nil
}

func (s *PayoutBatchService) writePreparedHistory(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, view PayoutBatch,
) error {
	prepared := payoutHistoryInput{
		action: payoutBatchPreparedAction, actor: actor, requestID: requestID,
		fields: []string{payoutBatchStateField, payoutBatchTotalField,
			payoutBatchInstructionsField, payoutBatchRevisionField},
	}
	if err := WriteHistory(ctx, tx, s.writer,
		payoutBatchRecord(prepared, s.pack, nil, view)); err != nil {
		return err
	}
	queued := payoutHistoryInput{
		action: payoutInstructionQueuedAction, actor: actor, requestID: requestID,
		fields: []string{payoutBatchStateField, payoutBatchClaimField,
			payoutBatchAmountField, payoutBatchEndToEndField},
	}
	for _, instruction := range view.Instructions {
		change := payoutInstructionRecord(queued, s.pack, view.Reference, nil, instruction)
		if err := WriteHistory(ctx, tx, s.writer, change); err != nil {
			return err
		}
	}
	return nil
}

// Get returns one payout batch with its instructions.
func (s *PayoutBatchService) Get(ctx context.Context, actor auth.Principal,
	reference string,
) (PayoutBatch, error) {
	if err := s.available(); err != nil {
		return PayoutBatch{}, err
	}
	if err := s.authorize(actor); err != nil {
		return PayoutBatch{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PayoutBatch{}, domain.ErrNotFound
	}
	row, err := loadPayoutBatch(ctx, s.store, reference, false)
	if err != nil {
		return PayoutBatch{}, err
	}
	instructions, err := listPayoutInstructions(ctx, s.store, reference)
	if err != nil {
		return PayoutBatch{}, err
	}
	return payoutBatchView(row, instructions)
}

// Withdraw withdraws a prepared batch and releases its claims for queuing.
func (s *PayoutBatchService) Withdraw(ctx context.Context, actor auth.Principal,
	requestID, reference string,
) (PayoutBatch, error) {
	if err := s.available(); err != nil {
		return PayoutBatch{}, err
	}
	if err := s.authorize(actor); err != nil {
		return PayoutBatch{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PayoutBatch{}, domain.ErrNotFound
	}
	var out PayoutBatch
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.withdrawTx(ctx, tx, actor, requestID, reference)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return PayoutBatch{}, err
	}
	return out, nil
}

func (s *PayoutBatchService) withdrawTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID, reference string,
) (PayoutBatch, error) {
	row, err := loadPayoutBatch(ctx, tx, reference, true)
	if err != nil {
		return PayoutBatch{}, err
	}
	if actor.ID != domain.PrincipalID(row.PreparedBy) {
		return PayoutBatch{}, payoutBatchNotPreparer()
	}
	if row.State != PayoutBatchStatePrepared {
		return PayoutBatch{}, payoutBatchInvalidState()
	}
	instructions, err := listPayoutInstructions(ctx, tx, reference)
	if err != nil {
		return PayoutBatch{}, err
	}
	before, err := payoutBatchView(row, instructions)
	if err != nil {
		return PayoutBatch{}, err
	}
	after, err := s.markBatchWithdrawn(ctx, tx, row, instructions, actor.ID)
	if err != nil {
		return PayoutBatch{}, err
	}
	if err := s.writeWithdrawnHistory(ctx, tx, actor, requestID, before, after); err != nil {
		return PayoutBatch{}, err
	}
	return after, nil
}

func (s *PayoutBatchService) markBatchWithdrawn(ctx context.Context, tx pgx.Tx,
	row storedPayoutBatch, instructions []storedPayoutInstruction, actor domain.PrincipalID,
) (PayoutBatch, error) {
	affected, err := withdrawPayoutInstructions(ctx, tx, row.Reference)
	if err != nil {
		return PayoutBatch{}, err
	}
	if int(affected) != len(instructions) {
		return PayoutBatch{}, domain.ErrConflict
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	updatedRow := row
	updatedRow.State = PayoutBatchStateWithdrawn
	updatedRow.WithdrawnBy = string(actor)
	updatedRow.WithdrawnAt = &now
	updatedRow.Revision = row.Revision + 1
	if err := updatePayoutBatchWithdrawn(ctx, tx, updatedRow, row.Revision); err != nil {
		return PayoutBatch{}, err
	}
	updatedInstructions := make([]storedPayoutInstruction, len(instructions))
	for i, instruction := range instructions {
		updatedInstructions[i] = instruction
		updatedInstructions[i].State = PayoutInstructionStateWithdrawn
	}
	return payoutBatchView(updatedRow, updatedInstructions)
}

func (s *PayoutBatchService) writeWithdrawnHistory(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, before, after PayoutBatch,
) error {
	withdrawn := payoutHistoryInput{
		action: payoutBatchWithdrawnAction, actor: actor, requestID: requestID,
		previousState: PayoutBatchStatePrepared,
		fields: []string{payoutBatchStateField, payoutBatchWithdrawnByField,
			payoutBatchWithdrawnAtField, payoutBatchRevisionField},
	}
	if err := WriteHistory(ctx, tx, s.writer,
		payoutBatchRecord(withdrawn, s.pack, &before, after)); err != nil {
		return err
	}
	released := payoutHistoryInput{
		action: payoutInstructionGoneAction, actor: actor, requestID: requestID,
		previousState: PayoutInstructionStateQueued, fields: []string{payoutBatchStateField},
	}
	for i, instruction := range after.Instructions {
		previous := before.Instructions[i]
		change := payoutInstructionRecord(released, s.pack, after.Reference, &previous, instruction)
		if err := WriteHistory(ctx, tx, s.writer, change); err != nil {
			return err
		}
	}
	return nil
}

const (
	payoutBatchTotalField       = "total"
	payoutBatchWithdrawnByField = "withdrawn_by"
	payoutBatchWithdrawnAtField = "withdrawn_at"
)
