package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const noticeColumns = `id,COALESCE(channel,''),state,attempts,revision,next_attempt_at,expires_at`

func scanNotice(row pgx.Row) (noticeDelivery, error) {
	var n noticeDelivery
	err := row.Scan(&n.ID, &n.Channel, &n.State, &n.Attempts, &n.Revision, &n.Next, &n.expires, &n.recipient, &n.body)
	return n, err
}

func dueNotice(ctx context.Context, tx pgx.Tx, now time.Time, limit int32) (noticeDelivery, error) {
	return scanNotice(tx.QueryRow(ctx, `SELECT `+noticeColumns+`,recipient,body FROM owner_notice
 WHERE channel IN ('email','sms') AND (state='pending' OR
 (next_attempt_at <= $1 AND expires_at > $1 AND attempts < $2))
 ORDER BY next_attempt_at NULLS FIRST,id LIMIT 1 FOR UPDATE SKIP LOCKED`, now, limit))
}

func lockNotice(ctx context.Context, tx pgx.Tx, id int64, office string) (noticeDelivery, error) {
	return scanNotice(tx.QueryRow(ctx, `SELECT `+noticeColumns+`,COALESCE(recipient,''),COALESCE(body,'')
 FROM owner_notice WHERE id=$1 AND ($2='' OR office=$2) FOR UPDATE`, id, office))
}

func noticeQueue(ctx context.Context, tx pgx.Tx, office string) ([]noticeDelivery, error) {
	rows, err := tx.Query(ctx, `SELECT `+noticeColumns+` FROM owner_notice WHERE office=$1 ORDER BY id`, office)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (noticeDelivery, error) {
		var n noticeDelivery
		err := row.Scan(&n.ID, &n.Channel, &n.State, &n.Attempts, &n.Revision, &n.Next, &n.expires)
		return n, err
	})
}

func callbackRecorded(ctx context.Context, tx pgx.Tx, id int64, attempt int32, state string) (bool, error) {
	var recorded bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM owner_notice_history
 WHERE notice_id=$1 AND attempt=$2 AND state=$3 AND source='callback')`, id, attempt, state).Scan(&recorded)
	return recorded, err
}

type noticeChange struct {
	actor, source, edition string
	at                     time.Time
}

func saveDelivery(ctx context.Context, tx pgx.Tx, n noticeDelivery, c noticeChange) error {
	tag, err := tx.Exec(ctx, `UPDATE owner_notice SET revision=revision+1,state=$3,attempts=$4,next_attempt_at=$5,expires_at=$6
 WHERE id=$1 AND revision=$2`, n.ID, n.Revision-1, n.State, n.Attempts, n.Next, n.expires)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "notice changed concurrently")
	}
	_, err = tx.Exec(ctx, `INSERT INTO owner_notice_history(notice_id,revision,attempt,state,actor,source,pack_version,recorded_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, n.ID, n.Revision, n.Attempts, n.State, c.actor, c.source, c.edition, c.at)
	return err
}
