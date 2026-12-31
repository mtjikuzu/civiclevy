package payments

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// PayoutBatchesPath prepares payout batches and lists reads by reference.
	PayoutBatchesPath = "/api/v1/payout-batches"
	// PayoutBatchPath reads one payout batch.
	PayoutBatchPath = PayoutBatchesPath + "/{batch}"
	// PayoutBatchWithdrawalPath withdraws one prepared payout batch.
	PayoutBatchWithdrawalPath = PayoutBatchPath + "/withdrawal"
	// PayoutBatchFilePath reads the frozen payment file of one payout batch.
	PayoutBatchFilePath = PayoutBatchPath + "/file"
	// PayoutBatchSignaturePath releases and signs one prepared payout batch.
	PayoutBatchSignaturePath = PayoutBatchPath + "/signature"
	// PayoutBatchCancellationPath cancels one prepared payout batch.
	PayoutBatchCancellationPath = PayoutBatchPath + "/cancellation"

	batchClaimRefund                = "refund"
	batchClaimTourist               = "tourist"
	batchClaimOperatorReimbursement = "operator_reimbursement"
	batchClaimDeposit               = "deposit"

	// PayoutBatchStatePrepared marks a batch whose instructions are queued.
	PayoutBatchStatePrepared = "prepared"
	// PayoutBatchStateWithdrawn marks a batch withdrawn by its preparer.
	PayoutBatchStateWithdrawn = "withdrawn"
	// PayoutBatchStateReleased marks a batch signed and released for handoff.
	PayoutBatchStateReleased = "released"
	// PayoutBatchStateCancelled marks a prepared batch cancelled before release.
	PayoutBatchStateCancelled = "cancelled"
	// PayoutBatchStateAccepted marks a released batch the bank accepted.
	PayoutBatchStateAccepted = "accepted"
	// PayoutBatchStatePartSettled marks a batch with some settled instructions.
	PayoutBatchStatePartSettled = "part_settled"
	// PayoutBatchStateSettled marks a batch whose instructions all settled.
	PayoutBatchStateSettled = "settled"

	// PayoutInstructionStateQueued marks an instruction waiting for release.
	PayoutInstructionStateQueued = "queued"
	// PayoutInstructionStateWithdrawn marks an instruction of a withdrawn batch.
	PayoutInstructionStateWithdrawn = "withdrawn"
	// PayoutInstructionStateSent marks an instruction handed over for release.
	PayoutInstructionStateSent = "sent"
	// PayoutInstructionStateSettled marks an instruction settled by the bank.
	PayoutInstructionStateSettled = "settled"
	// PayoutInstructionStateFailed marks an instruction the bank rejected.
	PayoutInstructionStateFailed = "failed"
	// PayoutInstructionStateRecalled marks a settled payout the bank recalled.
	PayoutInstructionStateRecalled = "recalled"
	// PayoutInstructionStateUnclaimed marks a settled payout left unclaimed.
	PayoutInstructionStateUnclaimed = "unclaimed"

	payoutBatchTargetKind            = "payout_batch"
	payoutInstructionTargetKind      = "payout_instruction"
	payoutBatchPurpose               = "payout_batch"
	payoutBatchPreparedAction        = "payout_batch_prepared"
	payoutBatchWithdrawnAction       = "payout_batch_withdrawn"
	payoutBatchReleasedAction        = "payout_batch_released"
	payoutBatchCancelledAction       = "payout_batch_cancelled"
	payoutInstructionQueuedAction    = "payout_instruction_queued"
	payoutInstructionGoneAction      = "payout_instruction_withdrawn"
	payoutInstructionSentAction      = "payout_instruction_sent"
	payoutInstructionFailedAction    = "payout_instruction_failed"
	payoutInstructionRecalledAction  = "payout_instruction_recalled"
	payoutInstructionUnclaimedAction = "payout_instruction_unclaimed"
	payoutBatchRolesPointer          = "/roles"
	payoutBatchStatePointer          = "/state"
	payoutBatchWithdrawPointer       = "/prepared_by"
	payoutBatchReleasePointer        = "/released_by"
	payoutBatchRoleDetail            = "A treasury officer role is required."
	payoutBatchClaimDetail           = "The claim is not queued for payout."
	payoutBatchBatchedDetail         = "The claim is already in a live payout batch."
	payoutBatchWithdrawDetail        = "Only a prepared payout batch can be withdrawn."
	payoutBatchPreparerDetail        = "Only the officer who prepared the batch may withdraw it."
	payoutBatchReleaseDetail         = "Only a prepared payout batch can be released."
	payoutBatchPreparerReleaseDetail = "The officer who prepared the batch cannot release it."
	payoutBatchApproverDetail        = "An officer who made or approved a claim in the batch cannot release it."
	payoutBatchAlreadyReleasedDetail = "The payout batch has already been released."
	payoutBatchDigestDetail          = "The stored payment file does not match its stored digest."
	payoutBatchCancelDetail          = "Only a prepared payout batch can be cancelled."
	payoutBatchStateField            = "state"
	payoutBatchRevisionField         = "revision"
	payoutBatchInstructionsField     = "instructions"
	payoutBatchFileSHA256Field       = "file_sha256"
	payoutBatchInstructionCountField = "instruction_count"
	payoutBatchControlSumField       = "control_sum"
	payoutBatchReleasedByField       = "released_by"
	payoutBatchReleasedAtField       = "released_at"
	payoutBatchSignatureField        = "signature"
	payoutBatchSigningKeyIDField     = "signing_key_id"
	payoutBatchCancelledByField      = "cancelled_by"
	payoutBatchCancelledAtField      = "cancelled_at"
	payoutBatchClaimField            = "claim_reference"
	payoutBatchAmountField           = "amount"
	payoutBatchEndToEndField         = "end_to_end_id"
	payoutRefundDisbursedAction      = "refund_disbursed"
	payoutInterestPendingDetail      = "Wait for the ledger to answer the final refund interest before preparing the batch."
)

// PayoutBatchRequest lists queued refund claims to place in a payout batch.
type PayoutBatchRequest struct {
	Claims []string `json:"claims"`
}

// PayoutInstruction is one queued payout for a refund or tourist claim.
type PayoutInstruction struct {
	LineNumber                     int    `json:"line_number"`
	ClaimReference                 string `json:"claim_reference,omitempty"`
	TouristClaimReference          string `json:"tourist_claim_reference,omitempty"`
	OperatorReimbursementReference string `json:"operator_reimbursement_reference,omitempty"`
	VerificationDepositReference   string `json:"verification_deposit_reference,omitempty"`
	PayoutAccountReference         string `json:"payout_account_reference"`
	EndToEndID                     string `json:"end_to_end_id"`
	Amount                         string `json:"amount"`
	State                          string `json:"state"`
}

// PayoutBatchSummary lists one payout batch with its totals and state.
type PayoutBatchSummary struct {
	Reference        string             `json:"reference"`
	State            string             `json:"state"`
	Currency         string             `json:"currency"`
	Total            string             `json:"total"`
	InstructionCount int                `json:"instruction_count"`
	ControlSum       string             `json:"control_sum"`
	PreparedBy       domain.PrincipalID `json:"prepared_by"`
	PreparedAt       time.Time          `json:"prepared_at"`
	Revision         int                `json:"revision"`
}

// PayoutBatch is a prepared, withdrawn, released or cancelled batch with one
// instruction per claim.
type PayoutBatch struct {
	Reference        string              `json:"reference"`
	State            string              `json:"state"`
	Currency         string              `json:"currency"`
	Total            string              `json:"total"`
	FileSHA256       string              `json:"file_sha256"`
	InstructionCount int                 `json:"instruction_count"`
	ControlSum       string              `json:"control_sum"`
	PreparedBy       domain.PrincipalID  `json:"prepared_by"`
	PreparedAt       time.Time           `json:"prepared_at"`
	ReleasedBy       domain.PrincipalID  `json:"released_by,omitempty"`
	ReleasedAt       *time.Time          `json:"released_at,omitempty"`
	Signature        string              `json:"signature,omitempty"`
	SigningKeyID     string              `json:"signing_key_id,omitempty"`
	CancelledBy      domain.PrincipalID  `json:"cancelled_by,omitempty"`
	CancelledAt      *time.Time          `json:"cancelled_at,omitempty"`
	WithdrawnBy      domain.PrincipalID  `json:"withdrawn_by,omitempty"`
	WithdrawnAt      *time.Time          `json:"withdrawn_at,omitempty"`
	Revision         int                 `json:"revision"`
	Instructions     []PayoutInstruction `json:"instructions"`
}

type storedPayoutBatch struct {
	Reference        string
	State            string
	Currency         string
	FractionalDigits int
	TotalMinor       int64
	FileBytes        []byte
	FileSHA256       string
	InstructionCount int
	ControlSumMinor  int64
	PreparedBy       string
	PreparedAt       time.Time
	ReleasedBy       string
	ReleasedAt       *time.Time
	Signature        string
	SigningKeyID     string
	CancelledBy      string
	CancelledAt      *time.Time
	WithdrawnBy      string
	WithdrawnAt      *time.Time
	Revision         int
}

type storedPayoutInstruction struct {
	BatchReference                 string
	LineNumber                     int
	ClaimReference                 string
	TouristClaimReference          string
	OperatorReimbursementReference string
	VerificationDepositReference   string
	PayoutAccountReference         string
	EndToEndID                     string
	AmountMinor                    int64
	State                          string
	CreatedAt                      time.Time
	RemittanceText                 string
}

type batchClaim struct {
	kind             string
	reference        string
	taxpayer         string
	payoutAccountRef string
	amountMinor      int64
	refund           *RefundClaim
	remittanceText   string
}

func (c batchClaim) ready(pack *countrypack.Pack) bool {
	if pack == nil || c.reference == "" || c.payoutAccountRef == "" || c.amountMinor <= 0 {
		return false
	}
	return c.kind == batchClaimRefund || c.kind == batchClaimTourist ||
		c.kind == batchClaimOperatorReimbursement || c.kind == batchClaimDeposit
}

func parsePayoutBatchRequest(req PayoutBatchRequest) ([]string, error) {
	claims, issues := normalizeClaimReferences(req.Claims)
	if len(issues) > 0 {
		return nil, newFieldValidationError(issues...)
	}
	return claims, nil
}

func payoutBatchClaimReady(pack *countrypack.Pack, claim RefundClaim) bool {
	return pack != nil && claim.Reference != "" && claim.State == RefundClaimStateQueued &&
		claim.Currency == pack.Currency && claim.fractionalDigits == pack.FractionalDigits &&
		claim.residualMinor != nil && *claim.residualMinor > 0
}

func payoutBatchTotal(pack *countrypack.Pack, claims []batchClaim,
	amounts ...map[string]int64,
) (int64, error) {
	if pack == nil || len(claims) == 0 {
		return 0, domain.ErrUnavailable
	}
	total := int64(0)
	for _, claim := range claims {
		amount, err := batchClaimPayoutAmount(claim, amounts...)
		if !claim.ready(pack) || err != nil || amount > math.MaxInt64-total {
			return 0, domain.ErrUnavailable
		}
		total += amount
	}
	return total, nil
}

func batchClaimPayoutAmount(claim batchClaim, overlays ...map[string]int64) (int64, error) {
	if len(overlays) > 0 && overlays[0] != nil {
		if amount, ok := overlays[0][claim.reference]; ok {
			if amount <= 0 {
				return 0, domain.ErrUnavailable
			}
			return amount, nil
		}
	}
	if claim.kind == batchClaimRefund && claim.refund != nil {
		return payoutBatchAmount(*claim.refund, overlays...)
	}
	if claim.amountMinor <= 0 {
		return 0, domain.ErrUnavailable
	}
	return claim.amountMinor, nil
}

func payoutBatchAmount(claim RefundClaim, overlays ...map[string]int64) (int64, error) {
	if len(overlays) > 0 && overlays[0] != nil {
		if amount, ok := overlays[0][claim.Reference]; ok {
			if amount <= 0 {
				return 0, domain.ErrUnavailable
			}
			return amount, nil
		}
	}
	if claim.residualMinor == nil || *claim.residualMinor <= 0 {
		return 0, domain.ErrUnavailable
	}
	return *claim.residualMinor, nil
}

func payoutInstructionEndToEndID(claimReference string) (string, error) {
	value := strings.TrimSpace(claimReference)
	if value == "" {
		return "", domain.ErrUnavailable
	}
	return value, nil
}

func payoutBatchInstructionView(currency string, digits int,
	row storedPayoutInstruction,
) (PayoutInstruction, error) {
	money, err := domain.NewMoney(currency, digits, row.AmountMinor)
	refund := strings.TrimSpace(row.ClaimReference)
	tourist := strings.TrimSpace(row.TouristClaimReference)
	reimbursement := strings.TrimSpace(row.OperatorReimbursementReference)
	deposit := strings.TrimSpace(row.VerificationDepositReference)
	if err != nil || row.AmountMinor <= 0 || row.LineNumber <= 0 ||
		payoutInstructionReferenceCount(refund, tourist, reimbursement, deposit) != 1 ||
		strings.TrimSpace(row.PayoutAccountReference) == "" || strings.TrimSpace(row.EndToEndID) == "" ||
		!payoutInstructionStateKnown(row.State) {
		return PayoutInstruction{}, domain.ErrUnavailable
	}
	return PayoutInstruction{
		LineNumber: row.LineNumber, ClaimReference: row.ClaimReference,
		TouristClaimReference:          row.TouristClaimReference,
		OperatorReimbursementReference: row.OperatorReimbursementReference,
		VerificationDepositReference:   row.VerificationDepositReference,
		PayoutAccountReference:         row.PayoutAccountReference,
		EndToEndID:                     row.EndToEndID,
		Amount:                         money.String(), State: row.State,
	}, nil
}

func payoutInstructionReferenceCount(refund, tourist, reimbursement, deposit string) int {
	count := 0
	for _, reference := range []string{refund, tourist, reimbursement, deposit} {
		if reference != "" {
			count++
		}
	}
	return count
}

func payoutInstructionStateKnown(state string) bool {
	return state == PayoutInstructionStateQueued || state == PayoutInstructionStateWithdrawn ||
		state == PayoutInstructionStateSent || state == PayoutInstructionStateSettled
}

func payoutBatchRowValid(row storedPayoutBatch, instructionCount int) error {
	if strings.TrimSpace(row.Reference) == "" || row.Revision < 1 || row.TotalMinor <= 0 ||
		instructionCount == 0 || strings.TrimSpace(row.PreparedBy) == "" ||
		!payoutBatchStateKnown(row.State) {
		return domain.ErrUnavailable
	}
	if err := payoutBatchFileValid(row); err != nil {
		return err
	}
	if !payoutBatchTerminalFieldsValid(row) {
		return domain.ErrUnavailable
	}
	return nil
}

func payoutInstructionStateKnown(state string) bool {
	switch state {
	case PayoutInstructionStateQueued, PayoutInstructionStateWithdrawn,
		PayoutInstructionStateSent, PayoutInstructionStateSettled,
		PayoutInstructionStateFailed, PayoutInstructionStateRecalled,
		PayoutInstructionStateUnclaimed:
		return true
	default:
		return false
	}
}

func payoutBatchStateKnown(state string) bool {
	switch state {
	case PayoutBatchStatePrepared, PayoutBatchStateWithdrawn,
		PayoutBatchStateReleased, PayoutBatchStateCancelled,
		PayoutBatchStateAccepted, PayoutBatchStatePartSettled, PayoutBatchStateSettled:
		return true
	default:
		return false
	}
}

func payoutBatchTerminalFieldsValid(row storedPayoutBatch) bool {
	withdrawnSet := payoutWithdrawnSet(row)
	releasedSet := payoutReleasedSet(row)
	cancelledSet := payoutCancelledSet(row)
	switch row.State {
	case PayoutBatchStatePrepared:
		return !withdrawnSet && !releasedSet && !cancelledSet
	case PayoutBatchStateWithdrawn:
		return payoutWithdrawnComplete(row) && !releasedSet && !cancelledSet
	case PayoutBatchStateReleased, PayoutBatchStateAccepted,
		PayoutBatchStatePartSettled, PayoutBatchStateSettled:
		return payoutReleasedComplete(row) && !withdrawnSet && !cancelledSet
	case PayoutBatchStateCancelled:
		return payoutCancelledComplete(row) && !withdrawnSet && !releasedSet
	default:
		return false
	}
}

func payoutPresent(value string) bool {
	return strings.TrimSpace(value) != ""
}

func payoutWithdrawnSet(row storedPayoutBatch) bool {
	return payoutPresent(row.WithdrawnBy) || row.WithdrawnAt != nil
}

func payoutWithdrawnComplete(row storedPayoutBatch) bool {
	return payoutPresent(row.WithdrawnBy) && row.WithdrawnAt != nil
}

func payoutReleasedSet(row storedPayoutBatch) bool {
	return payoutPresent(row.ReleasedBy) || row.ReleasedAt != nil ||
		payoutPresent(row.Signature) || payoutPresent(row.SigningKeyID)
}

func payoutReleasedComplete(row storedPayoutBatch) bool {
	return payoutPresent(row.ReleasedBy) && row.ReleasedAt != nil &&
		payoutPresent(row.Signature) && payoutPresent(row.SigningKeyID)
}

func payoutCancelledSet(row storedPayoutBatch) bool {
	return payoutPresent(row.CancelledBy) || row.CancelledAt != nil
}

func payoutCancelledComplete(row storedPayoutBatch) bool {
	return payoutPresent(row.CancelledBy) && row.CancelledAt != nil
}

func payoutInstructionViews(row storedPayoutBatch,
	instructions []storedPayoutInstruction,
) ([]PayoutInstruction, int64, error) {
	ordered := slices.Clone(instructions)
	slices.SortFunc(ordered, func(a, b storedPayoutInstruction) int { return a.LineNumber - b.LineNumber })
	items := make([]PayoutInstruction, 0, len(ordered))
	sum := int64(0)
	for i, item := range ordered {
		if item.LineNumber != i+1 || item.AmountMinor <= 0 || item.AmountMinor > math.MaxInt64-sum {
			return nil, 0, domain.ErrUnavailable
		}
		view, err := payoutBatchInstructionView(row.Currency, row.FractionalDigits, item)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, view)
		sum += item.AmountMinor
	}
	return items, sum, nil
}

func payoutBatchSummaryView(row storedPayoutBatch) (PayoutBatchSummary, error) {
	if err := payoutBatchRowValid(row, row.InstructionCount); err != nil {
		return PayoutBatchSummary{}, err
	}
	total, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.TotalMinor)
	if err != nil {
		return PayoutBatchSummary{}, domain.ErrUnavailable
	}
	control, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.ControlSumMinor)
	if err != nil {
		return PayoutBatchSummary{}, domain.ErrUnavailable
	}
	return PayoutBatchSummary{
		Reference: row.Reference, State: row.State, Currency: row.Currency,
		Total: total.String(), InstructionCount: row.InstructionCount,
		ControlSum: control.String(), PreparedBy: domain.PrincipalID(row.PreparedBy),
		PreparedAt: row.PreparedAt.UTC().Truncate(time.Microsecond), Revision: row.Revision,
	}, nil
}

func payoutBatchView(row storedPayoutBatch, instructions []storedPayoutInstruction) (PayoutBatch, error) {
	if err := payoutBatchRowValid(row, len(instructions)); err != nil {
		return PayoutBatch{}, err
	}
	total, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.TotalMinor)
	if err != nil {
		return PayoutBatch{}, domain.ErrUnavailable
	}
	items, sum, err := payoutInstructionViews(row, instructions)
	if err != nil || sum != row.TotalMinor || len(items) != row.InstructionCount {
		return PayoutBatch{}, domain.ErrUnavailable
	}
	view := PayoutBatch{
		Reference: row.Reference, State: row.State, Currency: row.Currency, Total: total.String(),
		FileSHA256: row.FileSHA256, InstructionCount: row.InstructionCount,
		ControlSum: total.String(), PreparedBy: domain.PrincipalID(row.PreparedBy),
		PreparedAt: row.PreparedAt.UTC().Truncate(time.Microsecond),
		Revision:   row.Revision, Instructions: items,
	}
	if row.ReleasedBy != "" {
		view.ReleasedBy = domain.PrincipalID(row.ReleasedBy)
	}
	if row.ReleasedAt != nil {
		at := row.ReleasedAt.UTC().Truncate(time.Microsecond)
		view.ReleasedAt = &at
	}
	if row.Signature != "" {
		view.Signature = row.Signature
		view.SigningKeyID = row.SigningKeyID
	}
	if row.CancelledBy != "" {
		view.CancelledBy = domain.PrincipalID(row.CancelledBy)
	}
	if row.CancelledAt != nil {
		at := row.CancelledAt.UTC().Truncate(time.Microsecond)
		view.CancelledAt = &at
	}
	if row.WithdrawnBy != "" {
		view.WithdrawnBy = domain.PrincipalID(row.WithdrawnBy)
	}
	if row.WithdrawnAt != nil {
		at := row.WithdrawnAt.UTC().Truncate(time.Microsecond)
		view.WithdrawnAt = &at
	}
	return view, nil
}

type payoutHistoryInput struct {
	action        string
	actor         auth.Principal
	requestID     string
	previousState string
	fields        []string
}

func payoutBatchRecord(in payoutHistoryInput, pack *countrypack.Pack,
	before *PayoutBatch, after PayoutBatch,
) HistoryChange {
	var beforeValue any
	if before != nil {
		beforeValue = *before
	}
	return HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: payoutBatchTargetKind, TargetRevision: after.Revision,
			Action: in.action, Actor: in.actor.ID, Office: string(in.actor.Office), Outcome: audit.OutcomeSuccess,
			PreviousState: in.previousState, NextState: after.State, ChangedFields: in.fields,
			Purpose: payoutBatchPurpose, BasisReference: pack.Edition,
			Channel: channelForPaymentActor(in.actor), CorrelationReference: in.requestID,
		},
		Before: beforeValue, After: after,
	}
}

func payoutInstructionTarget(batchReference, claimReference string) string {
	return batchReference + ":" + claimReference
}

func payoutInstructionReferenceForView(item PayoutInstruction) string {
	if strings.TrimSpace(item.OperatorReimbursementReference) != "" {
		return item.OperatorReimbursementReference
	}
	if strings.TrimSpace(item.TouristClaimReference) != "" {
		return item.TouristClaimReference
	}
	if strings.TrimSpace(item.VerificationDepositReference) != "" {
		return item.VerificationDepositReference
	}
	return item.ClaimReference
}

func payoutInstructionRecord(in payoutHistoryInput, pack *countrypack.Pack,
	batchReference string, before *PayoutInstruction, after PayoutInstruction,
) HistoryChange {
	var beforeValue any
	if before != nil {
		beforeValue = *before
	}
	return HistoryChange{
		Record: audit.HistoryRecord{
			Target:     payoutInstructionTarget(batchReference, payoutInstructionReferenceForView(after)),
			TargetKind: payoutInstructionTargetKind, Action: in.action,
			Actor: in.actor.ID, Office: string(in.actor.Office), Outcome: audit.OutcomeSuccess,
			PreviousState: in.previousState, NextState: after.State, ChangedFields: in.fields,
			Purpose: payoutBatchPurpose, BasisReference: pack.Edition,
			Channel: channelForPaymentActor(in.actor), CorrelationReference: in.requestID,
		},
		Before: beforeValue, After: after,
	}
}

func payoutBatchIssue(pointer, detail string) api.FieldError {
	return api.FieldError{Pointer: pointer, Reason: string(domain.ReasonClaimNotQueued), Detail: detail}
}

func payoutBatchInvalidState() error {
	return domain.NewConflict(domain.ReasonInvalidState, payoutBatchStatePointer, payoutBatchWithdrawDetail)
}

func payoutBatchNotPreparer() error {
	return domain.NewForbidden(domain.ReasonOwnerOnly, payoutBatchWithdrawPointer, payoutBatchPreparerDetail)
}
