package payments

import (
	"context"
	"errors"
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
	"github.com/mtjikuzu/civiclevy/internal/payments/iso20022"
)

// PayoutStatusDeps are the dependencies for the payout status file service.
type PayoutStatusDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// PayoutStatusService loads pain.002 status reports for released payout batches.
type PayoutStatusService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewPayoutStatusService builds the payout status file service.
func NewPayoutStatusService(deps PayoutStatusDeps) *PayoutStatusService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &PayoutStatusService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
	}
}

func (s *PayoutStatusService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (s *PayoutStatusService) releasePayoutRoles() []string {
	if s == nil || s.pack == nil {
		return nil
	}
	return append([]string(nil), s.pack.Permissions[PermissionReleasePayout]...)
}

func (s *PayoutStatusService) permitted(actor auth.Principal) bool {
	return slices.ContainsFunc(s.releasePayoutRoles(), func(role string) bool {
		return actor.HasRole(auth.Role(role))
	})
}

func (s *PayoutStatusService) authorize(actor auth.Principal) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if !s.permitted(actor) {
		return domain.NewForbidden(domain.ReasonRoleMissing, payoutBatchRolesPointer,
			payoutStatusFileAccessDescription)
	}
	return nil
}

// Load validates, stores and applies one pain.002 status report in the
// caller's name. A duplicate digest answers 409 and changes nothing.
func (s *PayoutStatusService) Load(ctx context.Context, actor auth.Principal,
	requestID string, content []byte,
) (PayoutStatusFile, error) {
	if err := s.available(); err != nil {
		return PayoutStatusFile{}, err
	}
	if err := s.authorize(actor); err != nil {
		return PayoutStatusFile{}, err
	}
	report, err := iso20022.ParseStatus(content)
	if err != nil {
		return PayoutStatusFile{}, payoutStatusFileIssue(domain.ReasonStatusFileMalformed)
	}
	in := payoutStatusLoadInput{
		actor: actor, requestID: requestID, report: report,
		digest: payoutStatusFileDigest(content), content: content,
	}
	var out PayoutStatusFile
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := s.loadTx(ctx, tx, in)
		if err != nil {
			return err
		}
		out = payoutStatusFileView(row)
		return nil
	})
	if err != nil {
		return PayoutStatusFile{}, err
	}
	return out, nil
}

type payoutStatusLoadInput struct {
	actor     auth.Principal
	requestID string
	report    iso20022.StatusReport
	digest    string
	content   []byte
}

func (s *PayoutStatusService) loadTx(ctx context.Context, tx pgx.Tx,
	in payoutStatusLoadInput,
) (storedPayoutStatusFile, error) {
	stored, err := payoutStatusFileStored(ctx, tx, in.digest)
	if err != nil {
		return storedPayoutStatusFile{}, err
	}
	if stored {
		return storedPayoutStatusFile{}, payoutStatusFileAlreadyLoaded()
	}
	batch, instructions, byEndToEnd, err := s.resolveStatusBatch(ctx, tx, in.report)
	if err != nil {
		return storedPayoutStatusFile{}, err
	}
	beforeBatch, err := payoutBatchView(batch, instructions)
	if err != nil {
		return storedPayoutStatusFile{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	older, err := statusFileOrderedBefore(ctx, tx, batch.Reference, in.report.CreatedAt)
	if err != nil {
		return storedPayoutStatusFile{}, err
	}
	app := statusApplication{
		svc: s, tx: tx, in: in, batch: batch, instructions: instructions,
		byEndToEnd: byEndToEnd, beforeBatch: beforeBatch, now: now,
	}
	if err := app.inspectLines(); err != nil {
		return storedPayoutStatusFile{}, err
	}
	app.applyGroup = len(app.holds) == 0 && (!older || in.report.GroupStatus == payoutStatusRejectedCode)
	if err := app.apply(ctx); err != nil {
		return storedPayoutStatusFile{}, err
	}
	row, err := insertPayoutStatusFile(ctx, tx, in.content, storedPayoutStatusFile{
		MessageID: in.report.MessageID, OriginalMessageID: in.report.OriginalMessageID,
		BatchReference: batch.Reference, FileSHA256: in.digest,
		CreatedAt: in.report.CreatedAt.UTC(), LoadedAt: now,
		LoadedBy: string(in.actor.ID), Applied: app.applied,
		GroupStatus: in.report.GroupStatus, Holds: app.holds,
	})
	if err != nil {
		return storedPayoutStatusFile{}, err
	}
	if err := insertPayoutStatusLines(ctx, tx, row.Reference, app.lines); err != nil {
		return storedPayoutStatusFile{}, err
	}
	if err := WriteHistory(ctx, tx, s.writer,
		payoutStatusFileRecord(in.actor, s.pack, row, in.requestID)); err != nil {
		return storedPayoutStatusFile{}, err
	}
	return row, nil
}

func statusFileOrderedBefore(ctx context.Context, tx pgx.Tx, batchReference string,
	createdAt time.Time,
) (bool, error) {
	latest, found, err := latestAppliedPayoutStatusTime(ctx, tx, batchReference)
	if err != nil || !found {
		return false, err
	}
	return createdAt.Before(latest), nil
}

func (s *PayoutStatusService) resolveStatusBatch(ctx context.Context, tx pgx.Tx,
	report iso20022.StatusReport,
) (storedPayoutBatch, []storedPayoutInstruction, map[string]int, error) {
	batch, err := loadPayoutBatch(ctx, tx, report.OriginalMessageID, true)
	if errors.Is(err, domain.ErrNotFound) {
		return s.resolveStatusBatchByEndToEnd(ctx, tx, report)
	}
	if err != nil {
		return storedPayoutBatch{}, nil, nil, err
	}
	return s.loadStatusBatchInstructions(ctx, tx, batch, report)
}

func (s *PayoutStatusService) resolveStatusBatchByEndToEnd(ctx context.Context, tx pgx.Tx,
	report iso20022.StatusReport,
) (storedPayoutBatch, []storedPayoutInstruction, map[string]int, error) {
	if len(report.Transactions) == 0 {
		return storedPayoutBatch{}, nil, nil, payoutStatusFileIssue(domain.ReasonEndToEndUnknown)
	}
	ids := make([]string, 0, len(report.Transactions))
	for _, item := range report.Transactions {
		ids = append(ids, item.EndToEndID)
	}
	refs, err := payoutBatchesForEndToEnd(ctx, tx, ids)
	if err != nil {
		return storedPayoutBatch{}, nil, nil, err
	}
	if len(refs) != 1 {
		return storedPayoutBatch{}, nil, nil, payoutStatusFileIssue(domain.ReasonEndToEndUnknown)
	}
	batch, err := loadPayoutBatch(ctx, tx, refs[0], true)
	if err != nil {
		return storedPayoutBatch{}, nil, nil, err
	}
	return s.loadStatusBatchInstructions(ctx, tx, batch, report)
}

func (s *PayoutStatusService) loadStatusBatchInstructions(ctx context.Context, tx pgx.Tx,
	batch storedPayoutBatch, report iso20022.StatusReport,
) (storedPayoutBatch, []storedPayoutInstruction, map[string]int, error) {
	instructions, err := readPayoutInstructions(ctx, tx, batch.Reference, true)
	if err != nil {
		return storedPayoutBatch{}, nil, nil, err
	}
	byEndToEnd := make(map[string]int, len(instructions))
	for index, instruction := range instructions {
		if _, exists := byEndToEnd[instruction.EndToEndID]; exists {
			return storedPayoutBatch{}, nil, nil, domain.ErrUnavailable
		}
		byEndToEnd[instruction.EndToEndID] = index
	}
	if err := requireStatusEndToEnd(report.Transactions, byEndToEnd); err != nil {
		return storedPayoutBatch{}, nil, nil, err
	}
	return batch, instructions, byEndToEnd, nil
}

func requireStatusEndToEnd(transactions []iso20022.TransactionStatus,
	byEndToEnd map[string]int,
) error {
	for _, item := range transactions {
		if _, ok := byEndToEnd[item.EndToEndID]; !ok {
			return payoutStatusFileIssue(domain.ReasonEndToEndUnknown)
		}
	}
	return nil
}

type statusApplication struct {
	svc          *PayoutStatusService
	tx           pgx.Tx
	in           payoutStatusLoadInput
	batch        storedPayoutBatch
	instructions []storedPayoutInstruction
	byEndToEnd   map[string]int
	directClaims map[string]storedTouristClaim
	beforeBatch  PayoutBatch
	now          time.Time
	applied      bool
	applyGroup   bool
	lines        []payoutStatusLine
	holds        []PayoutStatusHold
}

func (a *statusApplication) apply(ctx context.Context) error {
	// A later acceptance cannot reopen a rejected operator file.
	if len(a.instructions) == 1 && a.instructions[0].OperatorReimbursementReference != "" &&
		a.instructions[0].State == PayoutInstructionStateFailed {
		return nil
	}
	claims, err := lockDirectClaims(ctx, a.tx, a.instructions)
	if err != nil {
		return err
	}
	a.directClaims = claims
	if err := a.confirmReceipt(ctx); err != nil {
		return err
	}
	// Creation time orders group acceptance only. Terminal evidence for
	// a still-sent instruction takes effect even after a newer report.
	for _, line := range a.lines {
		if line.hold != "" {
			continue
		}
		if err := a.applyTransaction(ctx, line.TransactionStatus); err != nil {
			return err
		}
	}
	if err := a.applyOperatorGroup(ctx); err != nil {
		return err
	}
	return a.advanceBatch(ctx)
}

// Check group acceptance only after applying rejections. A held operator
// payment must not be confirmed indirectly through the group.
func (a *statusApplication) applyOperatorGroup(ctx context.Context) error {
	if !a.applyGroup {
		return nil
	}
	if a.in.report.GroupStatus == payoutStatusRejectedCode {
		return a.rejectOperatorGroup(ctx)
	}
	if payoutStatusGroupAccepted(a.in.report.GroupStatus) {
		return a.confirmAcceptedOperators(ctx)
	}
	return nil
}

// A group-only RJCT is terminal for the single operator instruction.
// Persist the same failure and audit evidence as a transaction rejection.
func (a *statusApplication) rejectOperatorGroup(ctx context.Context) error {
	for _, instruction := range a.instructions {
		if instruction.OperatorReimbursementReference == "" {
			continue
		}
		if err := a.rejectTransaction(ctx, iso20022.TransactionStatus{EndToEndID: instruction.EndToEndID}); err != nil {
			return err
		}
	}
	return nil
}

func (a *statusApplication) confirmAcceptedOperators(ctx context.Context) error {
	for _, instruction := range a.instructions {
		if instruction.OperatorReimbursementReference == "" || instruction.State != PayoutInstructionStateSent {
			continue
		}
		changed, err := confirmOperatorReimbursement(ctx, a.tx, a.svc.pack, a.svc.writer,
			instruction.OperatorReimbursementReference, a.now)
		if err != nil {
			return err
		}
		a.applied = a.applied || changed
	}
	return nil
}

// Batch and transaction identities have been resolved under the batch lock.
// Even one settled or rejected line proves the bank received the frozen file.
func (a *statusApplication) confirmReceipt(ctx context.Context) error {
	report := a.in.report
	terminal := slices.ContainsFunc(report.Transactions, func(item iso20022.TransactionStatus) bool {
		return terminalStatus(item.Status)
	})
	if !terminal && !payoutStatusGroupAccepted(report.GroupStatus) && report.GroupStatus != payoutStatusRejectedCode {
		return nil
	}
	handoff, err := releasedHandoff(ctx, a.tx, a.batch)
	if err != nil || handoff.State == payoutHandoffStateConfirmed {
		return err
	}
	if err := reconcilePayoutHandoff(ctx, a.tx, handoff.BatchReference, a.now); err != nil {
		return err
	}
	a.applied = true
	return nil
}

func (a *statusApplication) applyTransaction(ctx context.Context,
	item iso20022.TransactionStatus,
) error {
	switch {
	case payoutStatusTransactionSettled(item.Status):
		return a.settleTransaction(ctx, item)
	case payoutStatusTransactionRejected(item.Status):
		return a.rejectTransaction(ctx, item)
	default:
		return nil
	}
}

func (a *statusApplication) rejectTransaction(ctx context.Context,
	item iso20022.TransactionStatus,
) error {
	index, ok := a.byEndToEnd[item.EndToEndID]
	if !ok {
		return payoutStatusFileIssue(domain.ReasonEndToEndUnknown)
	}
	before := a.instructions[index]
	if before.State != PayoutInstructionStateSent {
		return nil
	}
	decision, err := normalizePayoutOutcome(PayoutOutcomeFailed)
	if err != nil {
		return err
	}
	reason := strings.TrimSpace(item.Reason)
	if before.OperatorReimbursementReference != "" {
		reason = strings.TrimSpace(payoutStatusRejectedCode + " " + reason)
	} else if reason == "" {
		reason = PayoutOutcomeFailed
	}
	after, err := applyPayoutInstructionDecision(ctx, payoutInstructionTransition{
		tx: a.tx, batch: a.batch, before: before, decision: decision, reason: reason,
		actor: a.in.actor, requestID: a.in.requestID, at: a.now,
		writer: a.svc.writer, pack: a.svc.pack,
	})
	if err != nil {
		return err
	}
	a.instructions[index] = after
	a.applied = true
	return nil
}

func (a *statusApplication) settleTransaction(ctx context.Context,
	item iso20022.TransactionStatus,
) error {
	index, ok := a.byEndToEnd[item.EndToEndID]
	if !ok {
		return payoutStatusFileIssue(domain.ReasonEndToEndUnknown)
	}
	before := a.instructions[index]
	if before.State != PayoutInstructionStateSent {
		return nil
	}
	switch {
	case before.OperatorReimbursementReference != "":
		if _, err := confirmOperatorReimbursement(ctx, a.tx, a.svc.pack, a.svc.writer,
			before.OperatorReimbursementReference, a.now); err != nil {
			return err
		}
	case before.VerificationDepositReference != "":
		if err := a.svc.emitVerificationDepositPaid(ctx, a.tx, before, a.now); err != nil {
			return err
		}
	case before.TouristClaimReference != "":
		if err := a.confirmTouristSettlement(ctx, before); err != nil {
			return err
		}
	default:
		if err := a.svc.emitRefundDisbursed(ctx, a.tx, before, a.now); err != nil {
			return err
		}
	}
	if err := settlePayoutInstructionRow(ctx, a.tx, a.batch.Reference, before.LineNumber); err != nil {
		return err
	}
	after := before
	after.State = PayoutInstructionStateSettled
	a.instructions[index] = after
	a.applied = true
	return a.svc.writeInstructionSettled(ctx, a.tx, a, before, after)
}

func (s *PayoutStatusService) emitRefundDisbursed(ctx context.Context, tx pgx.Tx,
	instruction storedPayoutInstruction, at time.Time,
) error {
	claim := strings.TrimSpace(instruction.ClaimReference)
	if claim == "" {
		return domain.ErrUnavailable
	}
	batchService := &PayoutBatchService{pack: s.pack}
	return batchService.sendRefundDisbursed(ctx, tx, []RefundClaim{{Reference: claim}},
		map[string]int64{claim: instruction.AmountMinor}, at)
}

func (s *PayoutStatusService) emitVerificationDepositPaid(ctx context.Context, tx pgx.Tx,
	instruction storedPayoutInstruction, at time.Time,
) error {
	reference := strings.TrimSpace(instruction.VerificationDepositReference)
	if reference == "" {
		return domain.ErrUnavailable
	}
	bank, err := payoutRefundBankAccount(s.pack)
	if err != nil {
		return err
	}
	money, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, instruction.AmountMinor)
	if err != nil {
		return domain.ErrUnavailable
	}
	payload := &paymentcontract.VerificationDepositPaid{
		DepositReference: reference, Amount: money.String(), BankAccount: bank,
	}
	*payload.Marker() = domain.VersionOne(paymentcontract.VerificationDepositSchema)
	_, err = AppendInstruction(ctx, tx, at, InstructionRequest{
		Message: paymentcontract.VerificationDepositAction, Reference: reference, Payload: payload,
	})
	return err
}

func (a *statusApplication) confirmTouristSettlement(ctx context.Context, instruction storedPayoutInstruction) error {
	s, tx, at := a.svc, a.tx, a.now
	claimRef := instruction.TouristClaimReference
	before := a.directClaims[claimRef]
	payout, err := directInstructionPayout(ctx, tx, s.pack, before, instruction)
	if err != nil {
		return err
	}
	money, err := domain.NewMoney(before.Currency, before.FractionalDigits, instruction.AmountMinor)
	if err != nil {
		return domain.ErrUnavailable
	}
	paid, err := updateTouristClaim(ctx, tx, before, TouristClaimStatePaid, "")
	if err != nil {
		return err
	}
	if err := confirmTouristPayout(ctx, tx, claimRef, at); err != nil {
		return err
	}
	view, err := touristClaimView(ctx, tx, paid)
	if err != nil {
		return err
	}
	if err := appendTouristPayment(ctx, tx, view, paid.PayoutAttempt, money.String(), payout.PayingAccount, at); err != nil {
		return err
	}
	record := audit.HistoryRecord{
		Target: paid.Reference, TargetKind: touristClaimKind, TargetRevision: paid.Revision,
		PreviousRevision: before.Revision, Action: touristPayoutPaidAction,
		Actor: a.in.actor.ID, Office: string(a.in.actor.Office), Outcome: audit.OutcomeSuccess,
		PreviousState: before.State, NextState: paid.State,
		ChangedFields: []string{fieldState, "confirmed_at", fieldPayingAccount},
		Purpose:       touristPayoutAuditPurpose, BasisReference: s.pack.Edition,
		Channel: channelForPaymentActor(a.in.actor), CorrelationReference: a.in.requestID,
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: record, Before: before, After: paid,
	})
}

func (s *PayoutStatusService) writeInstructionSettled(ctx context.Context, tx pgx.Tx,
	app *statusApplication, before, after storedPayoutInstruction,
) error {
	beforeView, err := payoutBatchInstructionView(app.batch.Currency, app.batch.FractionalDigits, before)
	if err != nil {
		return err
	}
	afterView, err := payoutBatchInstructionView(app.batch.Currency, app.batch.FractionalDigits, after)
	if err != nil {
		return err
	}
	change := payoutHistoryInput{
		action: payoutInstructionSettledAction, actor: app.in.actor,
		requestID: app.in.requestID, previousState: PayoutInstructionStateSent,
		fields: []string{payoutBatchStateField},
	}
	return WriteHistory(ctx, tx, s.writer, payoutInstructionRecord(change, s.pack,
		app.batch.Reference, &beforeView, afterView))
}

func payoutSettledInstructionCount(instructions []storedPayoutInstruction) int {
	count := 0
	for _, row := range instructions {
		if row.State == PayoutInstructionStateSettled {
			count++
		}
	}
	return count
}

func (a *statusApplication) advanceBatch(ctx context.Context) error {
	next := payoutBatchStatusAfter(a.batch.State,
		a.applyGroup && payoutStatusGroupAccepted(a.in.report.GroupStatus),
		payoutSettledInstructionCount(a.instructions), len(a.instructions))
	if next == a.batch.State {
		return nil
	}
	beforeState := a.batch.State
	updated := a.batch
	updated.State = next
	updated.Revision++
	if err := updatePayoutBatchStatus(ctx, a.tx, updated, a.batch.Revision); err != nil {
		return err
	}
	afterView, err := payoutBatchView(updated, a.instructions)
	if err != nil {
		return err
	}
	change := payoutHistoryInput{
		action: payoutBatchStatusAction(next), actor: a.in.actor,
		requestID: a.in.requestID, previousState: beforeState,
		fields: []string{payoutBatchStateField, payoutBatchRevisionField},
	}
	if err := WriteHistory(ctx, a.tx, a.svc.writer,
		payoutBatchRecord(change, a.svc.pack, &a.beforeBatch, afterView)); err != nil {
		return err
	}
	a.batch = updated
	a.applied = true
	return nil
}
