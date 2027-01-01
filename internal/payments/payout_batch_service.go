package payments

import (
	"context"
	"errors"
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
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	payoutBatchUniqueLiveClaim                 = "payout_instruction_live_claim_idx"
	payoutBatchUniqueLiveTouristClaim          = "payout_instruction_live_tourist_claim_idx"
	payoutBatchUniqueLiveOperatorReimbursement = "payout_instruction_live_operator_reimbursement_idx"
	payoutBatchUniqueLiveDeposit               = "payout_instruction_live_deposit_idx"
)

// PayoutBatchDeps are the dependencies for the payout batch service.
type PayoutBatchDeps struct {
	Store   *Store
	Pack    *countrypack.Pack
	Clock   clock.Clock
	Writer  *audit.Writer
	Signer  PayoutSigner
	Channel PayoutChannel
}

// PayoutBatchService prepares, reads, withdraws, releases and cancels payout
// batches and repeats pending channel handoffs.
type PayoutBatchService struct {
	store   *Store
	pack    *countrypack.Pack
	clock   clock.Clock
	writer  *audit.Writer
	signer  PayoutSigner
	channel PayoutChannel
}

// NewPayoutBatchService builds the payout batch service.
func NewPayoutBatchService(deps PayoutBatchDeps) *PayoutBatchService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &PayoutBatchService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
		signer: deps.Signer, channel: deps.Channel,
	}
}

func (s *PayoutBatchService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (s *PayoutBatchService) releaseAvailable() error {
	if err := s.available(); err != nil {
		return err
	}
	if s.signer == nil || s.channel == nil {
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
	var pending bool
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, waiting, err := s.prepareTx(ctx, tx, actor, requestID, refs)
		if err != nil {
			return err
		}
		out, pending = view, waiting
		return nil
	})
	if err != nil {
		return PayoutBatch{}, s.pauseOnCoolingRefusal(ctx, refs, err)
	}
	if pending {
		return PayoutBatch{}, payoutInterestPendingError()
	}
	return out, nil
}

func (s *PayoutBatchService) prepareTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, refs []string,
) (PayoutBatch, bool, error) {
	ordered, err := s.loadPreparedClaims(ctx, tx, refs)
	if err != nil {
		return PayoutBatch{}, false, err
	}
	if err := guardPayoutBatchClaims(ctx, tx, refundClaimReferences(ordered)); err != nil {
		return PayoutBatch{}, false, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	deposits, err := s.loadVerificationDepositClaims(ctx, tx, now)
	if err != nil {
		return PayoutBatch{}, false, err
	}
	ordered = append(ordered, deposits...)
	accounts, err := s.lockPayoutAccounts(ctx, tx, ordered)
	if err != nil {
		return PayoutBatch{}, false, err
	}
	amounts, pending, err := s.resolvePayoutAmounts(ctx, tx, refundClaimsOf(ordered), now)
	if err != nil || pending {
		return PayoutBatch{}, pending, err
	}
	view, err := s.storePreparedBatch(ctx, tx, preparedPayoutBatch{
		actor: actor, requestID: requestID, claims: ordered, accounts: accounts,
		amounts: amounts, now: now,
	})
	if err != nil {
		return PayoutBatch{}, false, err
	}
	return view, false, nil
}

type preparedPayoutBatch struct {
	actor     auth.Principal
	requestID string
	claims    []batchClaim
	accounts  []storedPayoutAccount
	amounts   map[string]int64
	now       time.Time
}

func (s *PayoutBatchService) storePreparedBatch(ctx context.Context, tx pgx.Tx,
	plan preparedPayoutBatch,
) (PayoutBatch, error) {
	totalMinor, err := payoutBatchTotal(s.pack, plan.claims, plan.amounts)
	if err != nil {
		return PayoutBatch{}, err
	}
	tooLarge, err := payoutBatchExceedsLimits(s.pack, len(plan.claims), totalMinor)
	if err != nil {
		return PayoutBatch{}, err
	}
	if tooLarge {
		return PayoutBatch{}, payoutBatchTooLargeError()
	}
	reference, err := nextPayoutBatchReference(ctx, tx)
	if err != nil {
		return PayoutBatch{}, err
	}
	row := storedPayoutBatch{
		Reference: reference, State: PayoutBatchStatePrepared, Currency: s.pack.Currency,
		FractionalDigits: s.pack.FractionalDigits, TotalMinor: totalMinor,
		PreparedBy: string(plan.actor.ID), PreparedAt: plan.now, Revision: 1,
	}
	instructions, err := buildPayoutInstructions(row, plan.claims, plan.now, plan.amounts)
	if err != nil {
		return PayoutBatch{}, err
	}
	row, err = s.freezePayoutFile(tx, row, instructions, plan.accounts)
	if err != nil {
		return PayoutBatch{}, err
	}
	if err := insertPayoutBatch(ctx, tx, row); err != nil {
		return PayoutBatch{}, err
	}
	if err := insertPayoutInstructions(ctx, tx, instructions); err != nil {
		return PayoutBatch{}, err
	}
	view, err := payoutBatchView(row, instructions)
	if err != nil {
		return PayoutBatch{}, err
	}
	if err := s.writePreparedHistory(ctx, tx, plan.actor, plan.requestID, view); err != nil {
		return PayoutBatch{}, err
	}
	return view, nil
}

func refundClaimsOf(claims []batchClaim) []RefundClaim {
	refunds := make([]RefundClaim, 0, len(claims))
	for _, claim := range claims {
		if claim.kind == batchClaimRefund && claim.refund != nil {
			refunds = append(refunds, *claim.refund)
		}
	}
	return refunds
}

func refundClaimReferences(claims []batchClaim) []string {
	refs := make([]string, 0, len(claims))
	for _, claim := range claims {
		if claim.kind == batchClaimRefund {
			refs = append(refs, claim.reference)
		}
	}
	return refs
}

func (s *PayoutBatchService) lockPayoutAccounts(ctx context.Context, tx pgx.Tx,
	claims []batchClaim,
) ([]storedPayoutAccount, error) {
	// Lock in destination order but preserve file line order.
	order := make([]int, len(claims))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int {
		return strings.Compare(claims[i].payoutAccountRef, claims[j].payoutAccountRef)
	})
	accounts := make([]storedPayoutAccount, len(claims))
	for _, i := range order {
		claim := claims[i]
		var row storedPayoutAccount
		var err error
		switch claim.kind {
		case batchClaimRefund:
			row, _, err = lockRefundDestinationAccount(ctx, tx, claim.taxpayer, claim.payoutAccountRef)
		case batchClaimTourist:
			row, err = lockTouristPayoutDestinationAccount(ctx, tx, claim.payoutAccountRef)
		default:
			row, err = lockPayoutAccount(ctx, tx, claim.payoutAccountRef)
		}
		if err != nil {
			return nil, err
		}
		accounts[i] = row
	}
	return accounts, nil
}

func (s *PayoutBatchService) freezePayoutFile(tx pgx.Tx,
	row storedPayoutBatch, instructions []storedPayoutInstruction, accounts []storedPayoutAccount,
) (storedPayoutBatch, error) {
	key := store.ProfileKey(tx)
	files := make([]payoutAccountFile, len(accounts))
	for i, account := range accounts {
		opened, err := key.Open(account.AccountIdentifierCipher)
		if err != nil {
			return storedPayoutBatch{}, err
		}
		files[i] = payoutAccountFile{HolderName: account.HolderName, Identifier: string(opened)}
	}
	spec, err := payoutFileSpecForBatch(s.pack.Payments.Payouts, row, instructions, files)
	if err != nil {
		return storedPayoutBatch{}, err
	}
	file, err := buildPayoutFile(spec)
	if err != nil {
		return storedPayoutBatch{}, err
	}
	row.FileBytes = file.Bytes
	row.FileSHA256 = file.SHA256
	row.InstructionCount = file.InstructionCount
	row.ControlSumMinor = row.TotalMinor
	return row, nil
}

func (s *PayoutBatchService) loadPreparedClaims(ctx context.Context, tx pgx.Tx,
	refs []string,
) ([]batchClaim, error) {
	claims, err := lockRefundClaims(ctx, tx, refs)
	if err != nil {
		return nil, err
	}
	live, err := livePayoutBatchClaims(ctx, tx, refs)
	if err != nil {
		return nil, err
	}
	tourists, err := lockTouristClaims(ctx, tx, refs)
	if err != nil {
		return nil, err
	}
	liveTourist, err := liveTouristPayoutBatchClaims(ctx, tx, refs)
	if err != nil {
		return nil, err
	}
	ordered := make([]batchClaim, 0, len(refs))
	for i, ref := range refs {
		claim, err := s.preparedBatchClaim(ctx, tx, claims[ref], tourists[ref], live[ref] || liveTourist[ref])
		if err != nil {
			return nil, err
		}
		if claim == nil {
			return nil, newFieldValidationError(payoutBatchIssue(claimPointer(i), payoutBatchClaimDetail))
		}
		ordered = append(ordered, *claim)
	}
	return ordered, nil
}

func (s *PayoutBatchService) preparedBatchClaim(ctx context.Context, tx pgx.Tx,
	refund RefundClaim, row storedTouristClaim, live bool,
) (*batchClaim, error) {
	if refund.Reference != "" {
		if !payoutBatchClaimReady(s.pack, refund) || live {
			return nil, nil
		}
		refundCopy := refund
		return &batchClaim{kind: batchClaimRefund, reference: refund.Reference,
			taxpayer: refund.TaxpayerReference, payoutAccountRef: refund.PayoutAccountReference,
			amountMinor: *refund.residualMinor, refund: &refundCopy}, nil
	}
	if row.Reference == "" || live {
		return nil, nil
	}
	payout, err := queuedTouristPayout(ctx, tx, s.pack, row)
	if errors.Is(err, domain.ErrConflict) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &batchClaim{kind: batchClaimTourist, reference: row.Reference, attempt: row.PayoutAttempt,
		payoutAccountRef: payout.PayoutAccountReference, amountMinor: payout.AmountMinor}, nil
}

func claimPointer(index int) string {
	return fmt.Sprintf("%s/%d", payoutBatchClaimsPointer, index)
}

const payoutBatchClaimsPointer = "/claims"

func buildPayoutInstructions(row storedPayoutBatch, claims []batchClaim,
	now time.Time, amounts ...map[string]int64,
) ([]storedPayoutInstruction, error) {
	out := make([]storedPayoutInstruction, 0, len(claims))
	for i, claim := range claims {
		endReference := claim.reference
		switch claim.kind {
		case batchClaimTourist:
			endReference = touristPayoutEndToEndID(paymentcontract.TouristPaymentReference(claim.reference, claim.attempt))
		case batchClaimOperatorReimbursement:
			endReference = operatorReimbursementEndToEndID(claim.reference)
		}
		endToEndID, err := payoutInstructionEndToEndID(endReference)
		if err != nil {
			return nil, err
		}
		amount, err := batchClaimPayoutAmount(claim, amounts...)
		if err != nil {
			return nil, err
		}
		item := storedPayoutInstruction{
			BatchReference: row.Reference, LineNumber: i + 1,
			PayoutAccountReference: claim.payoutAccountRef,
			EndToEndID:             endToEndID, AmountMinor: amount,
			State: PayoutInstructionStateQueued, CreatedAt: now,
		}
		switch claim.kind {
		case batchClaimTourist:
			item.TouristClaimReference = claim.reference
		case batchClaimOperatorReimbursement:
			item.OperatorReimbursementReference = claim.reference
		case batchClaimDeposit:
			item.VerificationDepositReference = claim.reference
			item.RemittanceText = claim.remittanceText
		default:
			item.ClaimReference = claim.reference
		}
		out = append(out, item)
	}
	return out, nil
}

func insertPayoutInstructions(ctx context.Context, tx pgx.Tx,
	instructions []storedPayoutInstruction,
) error {
	for i, instruction := range instructions {
		if err := insertPayoutInstruction(ctx, tx, instruction); err != nil {
			if isUniqueViolation(err, payoutBatchUniqueLiveClaim) ||
				isUniqueViolation(err, payoutBatchUniqueLiveTouristClaim) ||
				isUniqueViolation(err, payoutBatchUniqueLiveOperatorReimbursement) ||
				isUniqueViolation(err, payoutBatchUniqueLiveDeposit) {
				return newFieldValidationError(payoutBatchIssue(
					claimPointer(i), payoutBatchBatchedDetail))
			}
			return err
		}
	}
	return nil
}

func (s *PayoutBatchService) writePreparedHistory(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, view PayoutBatch,
) error {
	prepared := payoutHistoryInput{
		action: payoutBatchPreparedAction, actor: actor, requestID: requestID,
		fields: []string{payoutBatchStateField, payoutBatchTotalField,
			payoutBatchInstructionsField, payoutBatchFileSHA256Field,
			payoutBatchInstructionCountField, payoutBatchControlSumField,
			payoutBatchRevisionField},
	}
	if err := WriteHistory(ctx, tx, s.writer,
		payoutBatchRecord(prepared, s.pack, nil, view)); err != nil {
		return err
	}
	for _, instruction := range view.Instructions {
		referenceField := payoutBatchClaimField
		if instruction.OperatorReimbursementReference != "" {
			referenceField = "operator_reimbursement_reference"
		} else if instruction.TouristClaimReference != "" {
			referenceField = "tourist_claim_reference"
		}
		if instruction.VerificationDepositReference != "" {
			referenceField = "verification_deposit_reference"
		}
		queued := payoutHistoryInput{
			action: payoutInstructionQueuedAction, actor: actor, requestID: requestID,
			fields: []string{payoutBatchStateField, referenceField,
				payoutBatchAmountField, payoutBatchEndToEndField},
		}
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

// List returns payout batches in reverse preparation order with their totals
// and states.
func (s *PayoutBatchService) List(ctx context.Context, actor auth.Principal,
) ([]PayoutBatchSummary, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	if err := s.authorize(actor); err != nil {
		return nil, err
	}
	rows, err := listPayoutBatches(ctx, s.store)
	if err != nil {
		return nil, err
	}
	out := make([]PayoutBatchSummary, 0, len(rows))
	for _, row := range rows {
		view, err := payoutBatchSummaryView(row)
		if err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	return out, nil
}

// File returns the frozen payment file bytes and metadata of one batch.
func (s *PayoutBatchService) File(ctx context.Context, actor auth.Principal,
	reference string,
) (PayoutFile, error) {
	if err := s.available(); err != nil {
		return PayoutFile{}, err
	}
	if err := s.authorize(actor); err != nil {
		return PayoutFile{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PayoutFile{}, domain.ErrNotFound
	}
	row, err := loadPayoutBatch(ctx, s.store, reference, false)
	if err != nil {
		return PayoutFile{}, err
	}
	return payoutFileView(row)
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
	if err := s.cancelReimbursements(ctx, tx, actor, requestID, instructions); err != nil {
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
	released := payoutHistoryInput{
		action: payoutInstructionGoneAction, actor: actor, requestID: requestID,
		previousState: PayoutInstructionStateQueued, fields: []string{payoutBatchStateField},
	}
	return s.writeTransitionHistory(ctx, tx, payoutTransitionHistory{
		before: before, after: after, batch: withdrawn, instruction: released,
	})
}

const (
	payoutBatchTotalField       = "total"
	payoutBatchWithdrawnByField = "withdrawn_by"
	payoutBatchWithdrawnAtField = "withdrawn_at"
)
