package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	refundClockPauseTable     = "payments.refund_clock_pause"
	refundInterestNoticeTable = "payments.refund_interest_notice"
	refundInterestClaimState  = "approved"
	refundInterestClaimTable  = "payments.refund_claim"
)

type interestClaim struct {
	Reference string
	TaxType   string
	CreatedAt time.Time
}

type refundInterestNotice struct {
	claim         string
	day           string
	days          int
	instructionID int64
	recordedAt    time.Time
}

type savedPause struct {
	id       int64
	pause    RefundClockPause
	inserted bool
}

func saveRefundClockPause(ctx context.Context, tx pgx.Tx, input validatedPause) (savedPause, error) {
	var saved RefundClockPause
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO `+refundClockPauseTable+`
		(claim_reference, reason, opened_at, closed_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (claim_reference, reason) WHERE closed_at IS NULL DO NOTHING
		RETURNING id, reason, opened_at, closed_at`,
		input.claimReference, input.reason, input.openedAt, input.closedAt).
		Scan(&id, &saved.Reason, &saved.OpenedAt, &saved.ClosedAt)
	if err == nil {
		return savedPause{id: id, pause: normalizePause(saved), inserted: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return savedPause{}, err
	}
	err = tx.QueryRow(ctx, `SELECT id, reason, opened_at, closed_at
		FROM `+refundClockPauseTable+`
		WHERE claim_reference=$1 AND reason=$2 AND closed_at IS NULL`,
		input.claimReference, input.reason).Scan(&id, &saved.Reason, &saved.OpenedAt, &saved.ClosedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return savedPause{}, domain.ErrUnavailable
	}
	if err != nil {
		return savedPause{}, err
	}
	return savedPause{id: id, pause: normalizePause(saved)}, nil
}

func loadRefundClockPauses(ctx context.Context, db store.DBTX, claim string) ([]RefundClockPause, error) {
	rows, err := db.Query(ctx, `SELECT reason, opened_at, closed_at
		FROM `+refundClockPauseTable+` WHERE claim_reference=$1
		ORDER BY opened_at, id`, claim)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pauses := make([]RefundClockPause, 0)
	for rows.Next() {
		var pause RefundClockPause
		if err := rows.Scan(&pause.Reason, &pause.OpenedAt, &pause.ClosedAt); err != nil {
			return nil, err
		}
		pauses = append(pauses, normalizePause(pause))
	}
	return pauses, rows.Err()
}

func normalizePause(pause RefundClockPause) RefundClockPause {
	pause.OpenedAt = pause.OpenedAt.UTC()
	if pause.ClosedAt != nil {
		closed := pause.ClosedAt.UTC()
		pause.ClosedAt = &closed
	}
	return pause
}

type openPauseRow struct {
	ID             int64
	ClaimReference string
	Reason         string
	OpenedAt       time.Time
}

func lockNextOpenPause(ctx context.Context, tx pgx.Tx, afterID int64) (openPauseRow, bool, error) {
	var row openPauseRow
	err := tx.QueryRow(ctx, `SELECT id, claim_reference, reason, opened_at
		FROM `+refundClockPauseTable+`
		WHERE closed_at IS NULL AND id > $1 AND reason != $2
		ORDER BY id LIMIT 1 FOR UPDATE`, afterID, filingHold).
		Scan(&row.ID, &row.ClaimReference, &row.Reason, &row.OpenedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return openPauseRow{}, false, nil
	}
	if err != nil {
		return openPauseRow{}, false, err
	}
	row.OpenedAt = row.OpenedAt.UTC()
	return row, true, nil
}

func lockNextInterestClaim(ctx context.Context, tx pgx.Tx, after string) (interestClaim, bool, error) {
	var claim interestClaim
	err := tx.QueryRow(ctx, `SELECT reference, tax_type, created_at
		FROM `+refundInterestClaimTable+`
		WHERE state IN ($2, $3) AND reference > $1
		ORDER BY reference LIMIT 1 FOR UPDATE`, after, refundInterestClaimState, RefundClaimStateAwaitingFunding).
		Scan(&claim.Reference, &claim.TaxType, &claim.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return interestClaim{}, false, nil
	}
	if err != nil {
		return interestClaim{}, false, err
	}
	claim.CreatedAt = claim.CreatedAt.UTC()
	return claim, true, nil
}

func refundInterestNoticeExists(ctx context.Context, tx pgx.Tx, claim, day string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+refundInterestNoticeTable+`
		WHERE claim_reference = $1 AND notice_day = $2::date)`, claim, day).Scan(&exists)
	return exists, err
}

func insertRefundInterestNotice(ctx context.Context, tx pgx.Tx, notice refundInterestNotice) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+refundInterestNoticeTable+`
		(claim_reference, notice_day, days, instruction_id, recorded_at)
		VALUES ($1, $2::date, $3, $4, $5)
		ON CONFLICT (claim_reference, notice_day) DO NOTHING`,
		notice.claim, notice.day, notice.days, notice.instructionID,
		notice.recordedAt.UTC().Truncate(time.Microsecond))
	return err
}

func closeRefundClockPause(ctx context.Context, tx pgx.Tx, id int64, at time.Time) (RefundClockPause, bool, error) {
	var pause RefundClockPause
	err := tx.QueryRow(ctx, `UPDATE `+refundClockPauseTable+`
		SET closed_at = $2 WHERE id = $1 AND closed_at IS NULL
		RETURNING reason, opened_at, closed_at`, id, at.UTC().Truncate(time.Microsecond)).
		Scan(&pause.Reason, &pause.OpenedAt, &pause.ClosedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return RefundClockPause{}, false, nil
	}
	if err != nil {
		return RefundClockPause{}, false, err
	}
	return normalizePause(pause), true, nil
}
