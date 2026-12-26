package accounting

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Lock before allocating a journal reference, in the same order as the
// chain append. ANY visits each account once even across several entries.
func lockPostingAccounts(ctx context.Context, tx pgx.Tx, ids []int64, currency string) error {
	if len(ids) == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `SELECT id FROM taxpayer_account
		WHERE id = ANY($1) AND currency = $2
		ORDER BY account_reference COLLATE "C" FOR NO KEY UPDATE`, ids, currency)
	if err == nil && tag.RowsAffected() != int64(len(ids)) {
		return domain.ErrNotFound
	}
	return err
}

func insertJournal(ctx context.Context, tx pgx.Tx, actor domain.PrincipalID, at time.Time, period, edition string) (postedJournal, error) {
	var next int64
	if err := tx.QueryRow(ctx, `SELECT nextval('journal_reference_seq')`).Scan(&next); err != nil {
		return postedJournal{}, err
	}
	j := postedJournal{Reference: fmt.Sprintf("JRN-%06d", next), RecordedAt: at}
	err := tx.QueryRow(ctx, `INSERT INTO ledger_journal
		(journal_reference,recorded_at,posting_period,actor,pack_version)
		VALUES ($1,$2,$3,$4,$5) RETURNING id`, j.Reference, at, period, actor, edition).Scan(&j.ID)
	return j, err
}

func insertPostingEntry(ctx context.Context, tx pgx.Tx, journalID int64, e resolvedEntry, currency string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO ledger_entry
		(journal_id, source, kind, business_reference, content_sha256, effective_on, currency, nil, reverses_entry_id, reason)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`, journalID, e.Source, e.Kind, e.BusinessReference,
		e.ContentSHA256, e.effective, currency, len(e.lines) == 0, e.ReversesEntryID, e.Reason).Scan(&id)
	if err != nil || len(e.lines) == 0 {
		return id, err
	}
	var batch pgx.Batch
	for i, l := range e.lines {
		batch.Queue(`INSERT INTO ledger_line
			(entry_id, line_no, ledger_account, side, amount_minor, account_id, liability_id, credit_id, component, bank_account, tax_type)
			VALUES ($1,$2,$3,$4,$5,NULLIF($6::bigint,0),NULLIF($7::bigint,0),NULLIF($8::bigint,0),$9,$10,$11)`,
			id, i+1, l.code, l.side, l.minor, l.AccountID, l.LiabilityID, l.CreditID, l.component, l.bank, l.taxType)
	}
	return id, tx.SendBatch(ctx, &batch).Close()
}
