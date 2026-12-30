package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	approvalColumns   = `id, target_kind, target_reference, maker, state, pinned_schedule, opened_at, closed_at`
	approvalTable     = "payments.approval"
	approvalVoteTable = "payments.approval_vote"
)

func insertApproval(ctx context.Context, db store.DBTX, target OpenReview,
	raw []byte, at time.Time,
) (Approval, error) {
	review, _, err := scanApproval(db.QueryRow(ctx, `INSERT INTO `+approvalTable+`
		(target_kind, target_reference, maker, state, pinned_schedule, opened_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+approvalColumns,
		target.TargetKind, target.TargetReference, target.Maker,
		ApprovalOpen, raw, at))
	return review, err
}

func loadApprovalForUpdate(ctx context.Context, tx pgx.Tx, id int64) (Approval, pinnedApproval, error) {
	review, pin, err := scanApproval(tx.QueryRow(ctx, `SELECT `+approvalColumns+` FROM `+
		approvalTable+` WHERE id = $1 FOR UPDATE`, id))
	if err == nil {
		err = guardRefundDecision(ctx, tx, review.TargetKind, review.TargetReference)
	}
	return review, pin, err
}

func lockApprovalByTarget(ctx context.Context, tx pgx.Tx, kind, target string) (Approval, pinnedApproval, error) {
	return scanApproval(tx.QueryRow(ctx, `SELECT `+approvalColumns+` FROM `+
		approvalTable+` WHERE target_kind = $1 AND target_reference = $2 FOR UPDATE`, kind, target))
}

func loadApprovalByTarget(ctx context.Context, db store.DBTX, kind, target string) (Approval, pinnedApproval, error) {
	return scanApproval(db.QueryRow(ctx, `SELECT `+approvalColumns+` FROM `+
		approvalTable+` WHERE target_kind = $1 AND target_reference = $2`, kind, target))
}

func reopenApproval(ctx context.Context, tx pgx.Tx, id int64, maker domain.PrincipalID) error {
	tag, err := tx.Exec(ctx, `UPDATE `+approvalTable+`
		SET state = $2, closed_at = NULL, maker = $3
		WHERE id = $1 AND state = $4`, id, ApprovalOpen, maker, ApprovalClosed)
	if err == nil && tag.RowsAffected() != 1 {
		return approvalClosed()
	}
	return err
}

func scanApproval(row pgx.Row) (Approval, pinnedApproval, error) {
	var review Approval
	var raw []byte
	err := row.Scan(&review.ID, &review.TargetKind, &review.TargetReference,
		&review.Maker, &review.State, &raw, &review.OpenedAt, &review.ClosedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Approval{}, pinnedApproval{}, domain.ErrNotFound
	}
	if err != nil {
		return Approval{}, pinnedApproval{}, err
	}
	pin, err := decodePinnedApproval(raw)
	if err != nil {
		return Approval{}, pinnedApproval{}, err
	}
	review.Chain = pin.Chain
	review.Amount = pin.Amount
	review.Edition = pin.Edition
	review.Checksum = pin.Checksum
	return review, pin, nil
}

func loadApprovalVotes(ctx context.Context, tx pgx.Tx, id int64) ([]approval.Vote, error) {
	rows, err := tx.Query(ctx, `SELECT actor, role FROM `+approvalVoteTable+
		` WHERE approval_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var votes []approval.Vote
	for rows.Next() {
		var vote approval.Vote
		if err := rows.Scan(&vote.Signer, &vote.Role); err != nil {
			return nil, err
		}
		votes = append(votes, vote)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return votes, nil
}

func insertApprovalVote(ctx context.Context, tx pgx.Tx, approvalID int64,
	role string, actor domain.PrincipalID, at time.Time,
) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+approvalVoteTable+`
		(approval_id, role, actor, voted_at) VALUES ($1, $2, $3, $4)`,
		approvalID, role, actor, at)
	return err
}

func closeApproval(ctx context.Context, tx pgx.Tx, id int64, at time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE `+approvalTable+`
		SET state = $2, closed_at = $3 WHERE id = $1`,
		id, ApprovalClosed, at)
	return err
}
