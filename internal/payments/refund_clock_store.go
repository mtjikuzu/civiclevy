package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const refundClockPauseTable = "payments.refund_clock_pause"

type savedPause struct {
	pause    RefundClockPause
	inserted bool
}

func saveRefundClockPause(ctx context.Context, tx pgx.Tx, input validatedPause) (savedPause, error) {
	var saved RefundClockPause
	err := tx.QueryRow(ctx, `INSERT INTO `+refundClockPauseTable+`
		(claim_reference, reason, opened_at, closed_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (claim_reference, reason) WHERE closed_at IS NULL DO NOTHING
		RETURNING reason, opened_at, closed_at`,
		input.claimReference, input.reason, input.openedAt, input.closedAt).
		Scan(&saved.Reason, &saved.OpenedAt, &saved.ClosedAt)
	if err == nil {
		return savedPause{pause: normalizePause(saved), inserted: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return savedPause{}, err
	}
	err = tx.QueryRow(ctx, `SELECT reason, opened_at, closed_at
		FROM `+refundClockPauseTable+`
		WHERE claim_reference=$1 AND reason=$2 AND closed_at IS NULL`,
		input.claimReference, input.reason).Scan(&saved.Reason, &saved.OpenedAt, &saved.ClosedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return savedPause{}, domain.ErrUnavailable
	}
	if err != nil {
		return savedPause{}, err
	}
	return savedPause{pause: normalizePause(saved)}, nil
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
		WHERE closed_at IS NULL AND id > $1
		ORDER BY id LIMIT 1 FOR UPDATE`, afterID).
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
