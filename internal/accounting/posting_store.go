package accounting

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

func (req journalRequest) insertJournal(ctx context.Context, tx pgx.Tx, at time.Time, period, edition string) (postedJournal, error) {
	j := postedJournal{Reference: req.JournalReference, RecordedAt: at}
	if j.Reference == "" {
		var next int64
		if err := tx.QueryRow(ctx, `SELECT nextval('journal_reference_seq')`).Scan(&next); err != nil {
			return postedJournal{}, err
		}
		j.Reference = fmt.Sprintf("JRN-%06d", next)
	}
	err := tx.QueryRow(ctx, `INSERT INTO ledger_journal
		(journal_reference,recorded_at,posting_period,actor,pack_version,voucher_number,reason_code,evidence_sha256)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),NULLIF($8,'')) RETURNING id`,
		j.Reference, at, period, req.Actor, edition, req.Voucher, req.ReasonCode, req.Evidence).Scan(&j.ID)
	return j, err
}

func insertPostingEntry(ctx context.Context, tx pgx.Tx, journalID int64, e resolvedEntry, currency, digest string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO ledger_entry
		(journal_id, source, kind, business_reference, content_sha256, effective_on, currency, nil, reverses_entry_id, reason)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`, journalID, e.Source, e.Kind, e.BusinessReference,
		digest, e.effective, currency, len(e.lines) == 0, e.ReversesEntryID, e.Reason).Scan(&id)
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
	err = tx.SendBatch(ctx, &batch).Close()
	if e, ok := errors.AsType[*pgconn.PgError](err); ok && e.ConstraintName == string(domain.ReasonCreditReserved) {
		return 0, domain.NewConflict(domain.ReasonCreditReserved, "/amount", "The requested credit is reserved.")
	}
	return id, err
}

// Lock even absent keys, including postings without a taxpayer account. Lock
// in a common order and read in a separate statement so a waiting transaction
// sees the winner's commit. Hash collisions only cause extra waiting.
func replayJournal(ctx context.Context, tx pgx.Tx, entries []postingEntry, digests []string) (postedJournal, error) {
	var sources, kinds, refs []string
	for _, e := range entries {
		sources = append(sources, e.Source)
		kinds = append(kinds, e.Kind)
		refs = append(refs, e.BusinessReference)
	}
	const keys = `unnest($1::text[], $2::text[], $3::text[]) WITH ORDINALITY
		AS requested(source, kind, business_reference, pos)`
	tag, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(lock_id) FROM (
		SELECT hashtextextended('accounting.entry:' || source || ':' || kind || ':' || business_reference, 0) AS lock_id
		FROM `+keys+` GROUP BY source, kind, business_reference ORDER BY lock_id
	) locks`, sources, kinds, refs)
	if err != nil {
		return postedJournal{}, fmt.Errorf("lock posting keys: %w", err)
	}
	if tag.RowsAffected() != int64(len(entries)) {
		return postedJournal{}, ErrBusinessReferenceConflict
	}
	rows, err := tx.Query(ctx, `SELECT j.id, j.journal_reference, j.recorded_at, e.id, e.content_sha256
		FROM `+keys+`
		JOIN ledger_entry e USING (source, kind, business_reference)
		JOIN ledger_journal j ON j.id = e.journal_id
		ORDER BY requested.pos`, sources, kinds, refs)
	if err != nil {
		return postedJournal{}, err
	}
	return matchJournal(rows, digests)
}

// A single atomic request cannot mix new and posted entries or draw its
// entries from different journals. Entry IDs follow the request order.
func matchJournal(rows pgx.Rows, digests []string) (postedJournal, error) {
	var j postedJournal
	var journalID, entryID int64
	var digest string
	_, err := pgx.ForEachRow(rows, []any{&journalID, &j.Reference, &j.RecordedAt, &entryID, &digest}, func() error {
		if digest != digests[len(j.EntryIDs)] || (j.ID != 0 && j.ID != journalID) {
			return ErrBusinessReferenceConflict
		}
		j.ID = journalID
		j.EntryIDs = append(j.EntryIDs, entryID)
		return nil
	})
	if err != nil {
		return postedJournal{}, err
	}
	if j.ID != 0 && len(j.EntryIDs) != len(digests) {
		return postedJournal{}, ErrBusinessReferenceConflict
	}
	j.RecordedAt = j.RecordedAt.UTC()
	return j, nil
}

// A new liability needs a due date even if its first entry has no lines.
type initialDueDate struct {
	liabilityID                  int64
	dueOn, statutoryDueOn, cause string
}

func recordInitialDueDates(ctx context.Context, tx pgx.Tx, at time.Time, dates []initialDueDate) ([]int64, error) {
	ids := make([]int64, len(dates))
	for i, d := range dates {
		_, err := tx.Exec(ctx, `INSERT INTO liability_due_date (liability_id,due_on,statutory_due_on,cause,recorded_at)
			VALUES ($1,$2::text::date,$3::text::date,$4,$5)`, d.liabilityID, d.dueOn, d.statutoryDueOn, d.cause, at)
		if err != nil {
			return nil, err
		}
		ids[i] = d.liabilityID
	}
	return ids, nil
}
