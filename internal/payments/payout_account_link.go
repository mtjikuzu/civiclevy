package payments

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Payout account link API paths.
const (
	PayoutAccountLinksPath        = "/api/v1/payout-account-links"
	PayoutAccountLinkApprovalPath = PayoutAccountLinksPath + "/{link}/approval"
)

// PayoutAccountLinkApprovalTargetKind is the pack approval schedule kind for
// named taxpayers sharing one payout account blind index.
const PayoutAccountLinkApprovalTargetKind = "payout_account_link"

// Payout account link states.
const (
	PayoutAccountLinkStatePending  = "pending"
	PayoutAccountLinkStateApproved = "approved"
)

const (
	payoutAccountLinkTargetKind   = PayoutAccountLinkApprovalTargetKind
	payoutAccountLinkPurpose      = "payout_account_link"
	payoutAccountLinkRecorded     = "payout_account_link_recorded"
	payoutAccountLinkApproved     = "payout_account_link_approved"
	payoutAccountLinkVoted        = "payout_account_link_approval"
	payoutAccountLinkAmount       = "0.00"
	payoutAccountLinkRefPrefix    = "payoutlink-"
	payoutAccountLinkAccountPtr   = "/account_reference"
	payoutAccountLinkTaxpayersPtr = "/taxpayers"
	payoutAccountLinkReasonBlank  = "missing"
)

// CreatePayoutAccountLinkRequest names an existing payout account and the
// taxpayers an officer certifies may share its blind index.
type CreatePayoutAccountLinkRequest struct {
	AccountReference string   `json:"account_reference"`
	Taxpayers        []string `json:"taxpayers"`
}

// PayoutAccountLink is one officer-recorded sharing approval for an account.
type PayoutAccountLink struct {
	Reference        string             `json:"reference"`
	AccountReference string             `json:"account_reference"`
	Taxpayers        []string           `json:"taxpayers"`
	State            string             `json:"state"`
	RecordedBy       domain.PrincipalID `json:"recorded_by"`
	RecordedOffice   string             `json:"recorded_office"`
	RecordedAt       time.Time          `json:"recorded_at"`
	ApprovedBy       domain.PrincipalID `json:"approved_by,omitempty"`
	ApprovedAt       *time.Time         `json:"approved_at,omitempty"`
	Revision         int                `json:"revision"`
}

type payoutLinkHistory struct {
	actor         auth.Principal
	requestID     string
	action        string
	previousState string
	before        *PayoutAccountLink
	after         PayoutAccountLink
	changed       []string
}

func normalizePayoutAccountLinkRequest(req CreatePayoutAccountLinkRequest) (string, []string, error) {
	reference := strings.TrimSpace(req.AccountReference)
	var issues []api.FieldError
	if reference == "" {
		issues = append(issues, api.FieldError{
			Pointer: payoutAccountLinkAccountPtr, Reason: payoutAccountLinkReasonBlank,
			Detail: "account_reference is required",
		})
	}
	taxpayers, taxpayerIssue := normalizePayoutAccountLinkTaxpayers(req.Taxpayers)
	if taxpayerIssue != nil {
		issues = append(issues, *taxpayerIssue)
	}
	if len(issues) > 0 {
		return "", nil, newPayoutValidationError(issues...)
	}
	return reference, taxpayers, nil
}

func normalizePayoutAccountLinkTaxpayers(raw []string) ([]string, *api.FieldError) {
	seen := make(map[string]bool, len(raw))
	taxpayers := make([]string, 0, len(raw))
	for _, value := range raw {
		taxpayer := strings.TrimSpace(value)
		if taxpayer == "" {
			return nil, &api.FieldError{
				Pointer: payoutAccountLinkTaxpayersPtr, Reason: payoutAccountLinkReasonBlank,
				Detail: "taxpayer references must not be blank",
			}
		}
		if !seen[taxpayer] {
			seen[taxpayer] = true
			taxpayers = append(taxpayers, taxpayer)
		}
	}
	if len(taxpayers) < 2 {
		return nil, &api.FieldError{
			Pointer: payoutAccountLinkTaxpayersPtr, Reason: "taxpayers_required",
			Detail: "At least two different taxpayers are required.",
		}
	}
	slices.Sort(taxpayers)
	return taxpayers, nil
}

func newPayoutAccountLinkReference() string {
	return payoutAccountLinkRefPrefix + strings.ToLower(rand.Text())
}

func payoutAccountLinkView(rows []payoutAccountLinkRecord) PayoutAccountLink {
	first := rows[0]
	out := PayoutAccountLink{
		Reference: first.Reference, AccountReference: first.AccountReference,
		Taxpayers: make([]string, 0, len(rows)),
		State:     first.State, RecordedBy: first.RecordedBy,
		RecordedOffice: first.RecordedOffice, RecordedAt: first.RecordedAt,
		Revision: first.Revision,
	}
	for _, row := range rows {
		out.Taxpayers = append(out.Taxpayers, row.Taxpayer)
	}
	if first.State == PayoutAccountLinkStateApproved {
		out.ApprovedBy = first.ApprovedBy
		if first.ApprovedAt != nil {
			approvedAt := *first.ApprovedAt
			out.ApprovedAt = &approvedAt
		}
	}
	return out
}

func payoutAccountLinkClosed() error {
	return domain.NewConflict(domain.ReasonInvalidState, "/state",
		"The payout account link is no longer open.")
}

// RecordPayoutAccountLink records named taxpayers an officer certifies may
// share one payout account blind index. A second officer completes the review.
func (s *PayoutAccountService) RecordPayoutAccountLink(ctx context.Context,
	actor auth.Principal, requestID string, req CreatePayoutAccountLinkRequest,
) (PayoutAccountLink, error) {
	if err := s.available(); err != nil {
		return PayoutAccountLink{}, err
	}
	if !s.canManagePayments(actor) {
		return PayoutAccountLink{}, domain.NewForbidden(domain.ReasonRoleMissing,
			"/roles", paymentRoleRequiredDetail)
	}
	if strings.TrimSpace(string(actor.Office)) == "" {
		return PayoutAccountLink{}, domain.NewForbidden(domain.ReasonOfficeScope,
			"/office", "Recording a payout account link requires an active office.")
	}
	accountReference, taxpayers, err := normalizePayoutAccountLinkRequest(req)
	if err != nil {
		return PayoutAccountLink{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	reference := newPayoutAccountLinkReference()
	var result PayoutAccountLink
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		index, err := loadPayoutAccountIndex(ctx, tx, accountReference)
		if err != nil {
			return err
		}
		if err := lockPayoutIndex(ctx, tx, index); err != nil {
			return err
		}
		record := payoutAccountLinkRecord{
			State: PayoutAccountLinkStatePending, RecordedBy: actor.ID,
			RecordedOffice: string(actor.Office), RecordedAt: now, Revision: 1,
		}
		if err := insertPayoutAccountLinks(ctx, tx, reference, accountReference,
			index, taxpayers, record); err != nil {
			return err
		}
		if err := s.openPayoutLinkApproval(ctx, tx, actor.ID, reference, now); err != nil {
			return err
		}
		rows, err := loadPayoutAccountLinks(ctx, tx, reference)
		if err != nil {
			return err
		}
		result = payoutAccountLinkView(rows)
		return s.writePayoutLinkHistory(ctx, tx, payoutLinkHistory{
			actor: actor, requestID: requestID, action: payoutAccountLinkRecorded,
			after: result, changed: []string{"taxpayers", payoutAccountStateField},
		})
	})
	if err != nil {
		return PayoutAccountLink{}, err
	}
	return result, nil
}

func (s *PayoutAccountService) openPayoutLinkApproval(ctx context.Context, tx pgx.Tx,
	maker domain.PrincipalID, reference string, at time.Time,
) error {
	target := OpenReview{
		TargetKind: PayoutAccountLinkApprovalTargetKind, TargetReference: reference,
		Maker: maker, Amount: payoutAccountLinkAmount,
	}
	pin, err := pinApprovalReview(s.pack, target)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(pin)
	if err != nil {
		return err
	}
	if _, err := insertApproval(ctx, tx, target, raw, at); err != nil {
		return approvalInsertError(err)
	}
	return nil
}

// ApprovePayoutAccountLink records the second officer's approval of a link.
func (s *PayoutAccountService) ApprovePayoutAccountLink(ctx context.Context,
	actor auth.Principal, requestID, reference string,
) (PayoutAccountLink, error) {
	if err := s.available(); err != nil {
		return PayoutAccountLink{}, err
	}
	if !s.canManagePayments(actor) {
		return PayoutAccountLink{}, domain.NewForbidden(domain.ReasonRoleMissing,
			"/roles", paymentRoleRequiredDetail)
	}
	reference = strings.TrimSpace(reference)
	var result PayoutAccountLink
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = s.approvePayoutAccountLinkTx(ctx, tx,
			linkApprovalCommand{actor: actor, requestID: requestID, reference: reference})
		return err
	})
	if err != nil {
		return PayoutAccountLink{}, err
	}
	return result, nil
}

type linkApprovalCommand struct {
	actor     auth.Principal
	requestID string
	reference string
}

func (s *PayoutAccountService) approvePayoutAccountLinkTx(ctx context.Context, tx pgx.Tx,
	cmd linkApprovalCommand,
) (PayoutAccountLink, error) {
	rows, err := lockPayoutAccountLinks(ctx, tx, cmd.reference)
	if err != nil {
		return PayoutAccountLink{}, err
	}
	if rows[0].State != PayoutAccountLinkStatePending {
		return PayoutAccountLink{}, payoutAccountLinkClosed()
	}
	approvalID, err := lockPayoutLinkApproval(ctx, tx, cmd.reference)
	if err != nil {
		return PayoutAccountLink{}, err
	}
	voted, err := s.approval.voteTx(ctx, tx, CastVote{ApprovalID: approvalID, Actor: cmd.actor})
	if err != nil {
		return PayoutAccountLink{}, err
	}
	before := payoutAccountLinkView(rows)
	action, changed := payoutAccountLinkVoted, []string{"approval_vote"}
	if voted.Complete {
		if err := approvePayoutAccountLinks(ctx, tx, cmd.reference, cmd.actor.ID,
			s.clock.Now().UTC().Truncate(time.Microsecond)); err != nil {
			return PayoutAccountLink{}, err
		}
		rows, err = loadPayoutAccountLinks(ctx, tx, cmd.reference)
		if err != nil {
			return PayoutAccountLink{}, err
		}
		action = payoutAccountLinkApproved
		changed = []string{payoutAccountStateField, "approved_by", "approved_at", "revision"}
	}
	result := payoutAccountLinkView(rows)
	err = s.writePayoutLinkHistory(ctx, tx, payoutLinkHistory{
		actor: cmd.actor, requestID: cmd.requestID, action: action,
		previousState: PayoutAccountLinkStatePending, before: &before,
		after: result, changed: changed,
	})
	return result, err
}

func lockPayoutLinkApproval(ctx context.Context, tx pgx.Tx, reference string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM payments.approval
		WHERE target_kind = $1 AND target_reference = $2 FOR UPDATE`,
		PayoutAccountLinkApprovalTargetKind, reference).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.NewConflict(domain.ReasonInvalidState, "/approval",
			"The payout account link approval is not open.")
	}
	return id, err
}

func (s *PayoutAccountService) writePayoutLinkHistory(ctx context.Context, tx pgx.Tx,
	change payoutLinkHistory,
) error {
	record := audit.HistoryRecord{
		Target: change.after.Reference, TargetKind: payoutAccountLinkTargetKind,
		TargetRevision: change.after.Revision, Action: change.action,
		Actor: change.actor.ID, Office: string(change.actor.Office),
		Outcome: audit.OutcomeSuccess, PreviousState: change.previousState,
		NextState: change.after.State, ChangedFields: change.changed,
		Purpose: payoutAccountLinkPurpose, BasisReference: s.pack.Edition,
		Channel: audit.ChannelStaff, CorrelationReference: change.requestID,
	}
	if change.before != nil && change.before.Revision > 0 {
		record.PreviousRevision = change.before.Revision
	}
	var before any
	if change.before != nil {
		before = *change.before
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: record, Before: before, After: change.after,
	})
}
