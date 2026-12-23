package registration

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func pendingLetters(ctx context.Context, tx pgx.Tx, office string) ([]printItem, error) {
	rows, err := tx.Query(ctx, `SELECT q.notice_id::text,n.family FROM letter_print_queue q
 JOIN owner_notice n ON n.id=q.notice_id WHERE q.office=$1 AND q.batch_reference IS NULL ORDER BY q.notice_id`, office)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (printItem, error) {
		var item printItem
		err := r.Scan(&item.Reference, &item.Family)
		return item, err
	})
}

func letterID(ref string) (int64, error) {
	id, err := strconv.ParseInt(ref, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != ref {
		return 0, domain.ErrNotFound
	}
	return id, nil
}

func storedLetter(ctx context.Context, tx pgx.Tx, office, ref string) ([]byte, error) {
	id, err := letterID(ref)
	if err != nil {
		return nil, err
	}
	var sealed []byte
	err = tx.QueryRow(ctx, `SELECT sealed_pdf FROM letter_print_queue WHERE office=$1 AND notice_id=$2`, office, id).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return store.ProfileKey(tx).Open(sealed)
}

// Lock the scoped row before deciding whether this is a replay. A competing
// batch must return the first receipt without appending another history row.
func printLetter(ctx context.Context, tx pgx.Tx, office, ref, batch string) (printItem, bool, error) {
	item := printItem{Reference: ref}
	id, err := letterID(ref)
	if err != nil {
		return item, false, err
	}
	err = tx.QueryRow(ctx, `SELECT n.family,COALESCE(q.batch_reference,'') FROM letter_print_queue q
 JOIN owner_notice n ON n.id=q.notice_id WHERE q.office=$1 AND q.notice_id=$2 FOR UPDATE OF q`, office, id).Scan(&item.Family, &item.Batch)
	if errors.Is(err, pgx.ErrNoRows) {
		return item, false, domain.ErrNotFound
	}
	if err != nil || item.Batch != "" {
		return item, false, err
	}
	tag, err := tx.Exec(ctx, `UPDATE letter_print_queue SET batch_reference=$3,revision=revision+1 WHERE notice_id=$1 AND office=$2 AND revision=1`, id, office, batch)
	if err != nil {
		return item, false, err
	}
	if tag.RowsAffected() != 1 {
		return item, false, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "letter print queue item changed concurrently")
	}
	item.Batch = batch
	return item, true, nil
}
