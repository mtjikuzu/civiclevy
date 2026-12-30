package payments

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	thirdPartyApprovalAmount   = "0.00"
	thirdPartyApprovalPointer  = "/third_party_approval"
	thirdPartyBasisField       = "third_party_basis"
	thirdPartyApprovalField    = "third_party_approval_state"
	thirdPartyApprovalVoteName = "third_party_approval"
	thirdPartyEvidenceDetail   = "Supply the 64-digit hexadecimal SHA-256 hash of the third-party evidence."
)

func validateThirdPartyCreate(req CreatePayoutAccountRequest,
	pack *countrypack.Pack,
) (string, string, error) {
	var issues []api.FieldError
	basis, basisIssue, ok := validateThirdPartyBasis(req.Basis, pack)
	if !ok {
		issues = append(issues, basisIssue)
	}
	evidence, ok := normalizeSHA256(req.EvidenceSHA256)
	if !ok {
		issues = append(issues, evidenceRequiredIssue(thirdPartyEvidenceDetail))
	}
	return basis, evidence, newPayoutValidationError(issues...)
}

func (s *PayoutAccountService) insertThirdParty(ctx context.Context, actor auth.Principal,
	requestID string, in createAsStaffInput,
) (PayoutAccount, error) {
	basis, evidence, err := validateThirdPartyCreate(in.req, s.pack)
	if err != nil {
		return PayoutAccount{}, err
	}
	now := s.clock.Now().UTC()
	recordedAt := now
	row := storedPayoutAccount{
		Reference: newPayoutAccountReference(), Taxpayer: in.taxpayer, HolderName: in.holder,
		AccountIdentifierLastFour: payoutIdentifierLastFour(in.identifier),
		AccountIdentifierLength:   utf8.RuneCountInString(in.identifier),
		State:                     PayoutAccountStateUnverified,
		PackVersion:               s.pack.Edition,
		ThirdParty:                true, ThirdPartyBasis: basis,
		ThirdPartyEvidenceSHA256: evidence,
		ThirdPartyApprovalState:  ThirdPartyApprovalPending,
		ThirdPartyRecordedBy:     string(actor.ID),
		ThirdPartyRecordedOffice: string(actor.Office),
		ThirdPartyRecordedAt:     &recordedAt,
		Revision:                 1, CreatedAt: now, UpdatedAt: now,
	}
	target := OpenReview{
		TargetKind: ThirdPartyApprovalTargetKind, TargetReference: row.Reference,
		Maker: actor.ID, Amount: thirdPartyApprovalAmount,
	}
	pin, err := pinApprovalReview(s.pack, target)
	if err != nil {
		return PayoutAccount{}, err
	}
	raw, err := json.Marshal(pin)
	if err != nil {
		return PayoutAccount{}, err
	}
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		key := store.ProfileKey(tx)
		sealed, err := key.Seal([]byte(in.identifier))
		if err != nil {
			return err
		}
		row.AccountIdentifierCipher = sealed
		row.AccountIdentifierIndex = key.BlindIndex(payoutAccountIndexKind, in.identifier)
		state, err := s.registeredPayoutAccountState(ctx, tx,
			row.AccountIdentifierIndex, in.taxpayer, in.kind)
		if err != nil {
			return err
		}
		row.State = state
		if err := insertPayoutAccount(ctx, tx, row); err != nil {
			return err
		}
		if _, err := insertApproval(ctx, tx, target, raw, now); err != nil {
			return err
		}
		return s.writeCreateHistory(ctx, tx, actor, requestID, row)
	})
	if err != nil {
		return PayoutAccount{}, err
	}
	return payoutAccountView(row), nil
}

// ApproveThirdParty records one officer approval on a third-party payout
// account. Two distinct officers must approve before the account may be
// verified.
func (s *PayoutAccountService) ApproveThirdParty(ctx context.Context, actor auth.Principal,
	requestID, reference string,
) (PayoutAccount, error) {
	if err := s.available(); err != nil {
		return PayoutAccount{}, err
	}
	cmd := thirdPartyApprovalCommand{
		actor: actor, requestID: requestID, reference: strings.TrimSpace(reference),
	}
	var result PayoutAccount
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		account, err := s.approveThirdPartyTx(ctx, tx, cmd)
		if err != nil {
			return err
		}
		result = account
		return nil
	})
	if err != nil {
		return PayoutAccount{}, err
	}
	return result, nil
}

type thirdPartyApprovalCommand struct {
	actor     auth.Principal
	requestID string
	reference string
}

func (s *PayoutAccountService) approveThirdPartyTx(ctx context.Context, tx pgx.Tx,
	cmd thirdPartyApprovalCommand,
) (PayoutAccount, error) {
	if !s.canManagePayments(cmd.actor) {
		return PayoutAccount{}, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", paymentRoleRequiredDetail)
	}
	row, err := lockPayoutAccount(ctx, tx, cmd.reference)
	if err != nil {
		return PayoutAccount{}, err
	}
	if err := requireOpenThirdPartyApproval(row); err != nil {
		return PayoutAccount{}, err
	}
	approvalID, err := approvalIDForTarget(ctx, tx, ThirdPartyApprovalTargetKind, row.Reference)
	if err != nil {
		return PayoutAccount{}, err
	}
	voted, err := s.approval.voteTx(ctx, tx, CastVote{ApprovalID: approvalID, Actor: cmd.actor})
	if err != nil {
		return PayoutAccount{}, err
	}
	after, err := s.finishThirdPartyApproval(ctx, tx, row, voted.Complete)
	if err != nil {
		return PayoutAccount{}, err
	}
	if err := s.writeThirdPartyHistory(ctx, tx, cmd.actor, cmd.requestID, row, after, voted.Complete); err != nil {
		return PayoutAccount{}, err
	}
	return payoutAccountView(after), nil
}

func requireOpenThirdPartyApproval(row storedPayoutAccount) error {
	if !row.ThirdParty {
		return thirdPartyApprovalConflict("The payout account is not a third-party account.")
	}
	if row.ThirdPartyApprovalState != ThirdPartyApprovalPending {
		return thirdPartyApprovalConflict("The third-party approval is not open.")
	}
	return nil
}

func (s *PayoutAccountService) finishThirdPartyApproval(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, complete bool,
) (storedPayoutAccount, error) {
	if !complete {
		return row, nil
	}
	return updatePayoutAccountThirdPartyState(ctx, tx, row,
		ThirdPartyApprovalApproved, s.clock.Now().UTC())
}

func thirdPartyApprovalConflict(detail string) error {
	return domain.NewConflict(domain.ReasonInvalidState, thirdPartyApprovalPointer, detail)
}

func approvalIDForTarget(ctx context.Context, tx pgx.Tx, kind, reference string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM payments.approval
		WHERE target_kind = $1 AND target_reference = $2 FOR UPDATE`,
		kind, reference).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, thirdPartyApprovalConflict("The third-party approval is not open.")
	}
	return id, err
}

func updatePayoutAccountThirdPartyState(ctx context.Context, tx pgx.Tx,
	before storedPayoutAccount, state string, at time.Time,
) (storedPayoutAccount, error) {
	row, err := scanPayoutAccount(tx.QueryRow(ctx,
		`UPDATE payments.payout_account
		 SET third_party_approval_state = $3, revision = revision + 1, updated_at = $4
		 WHERE reference = $1 AND revision = $2
		 RETURNING `+payoutAccountColumns,
		before.Reference, before.Revision, state, at))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayoutAccount{}, domain.NewConflict(domain.ReasonStaleRevision, "/revision",
			"The payout account changed before this approval committed.")
	}
	return row, err
}

func (s *PayoutAccountService) writeThirdPartyHistory(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, before, after storedPayoutAccount, complete bool,
) error {
	changed := []string{thirdPartyApprovalVoteName}
	next := before.ThirdPartyApprovalState
	if complete {
		changed = []string{thirdPartyApprovalField}
		next = after.ThirdPartyApprovalState
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: before.Reference, TargetKind: payoutAccountTargetKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			Action: payoutThirdPartyVote, Actor: actor.ID, Office: string(actor.Office),
			Outcome: audit.OutcomeSuccess, PreviousState: before.ThirdPartyApprovalState,
			NextState: next, ChangedFields: changed,
			Purpose: payoutAccountPurpose, BasisReference: s.pack.Edition,
			Channel: audit.ChannelStaff, CorrelationReference: requestID,
			TaxpayerReference: after.Taxpayer,
		},
		Before: before, After: after,
	})
}
