package acctest

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Load folds the whole journal in posting order from a single snapshot. Until
// the liability and credit tables supply references, their decimal IDs are keys.
func Load(ctx context.Context, db store.DBTX) (Ledger, error) {
	return load(ctx, db, nil)
}

// LoadAsOf folds only journals recorded at or before the cutoff, reconstructing
// the balance as it stood when that journal prefix was the whole ledger.
func LoadAsOf(ctx context.Context, db store.DBTX, cutoff time.Time) (Ledger, error) {
	return load(ctx, db, &cutoff)
}

func load(ctx context.Context, db store.DBTX, cutoff *time.Time) (Ledger, error) {
	var recordedBefore any
	if cutoff != nil {
		recordedBefore = *cutoff
	}
	rows, err := db.Query(ctx, `
		SELECT j.journal_reference, e.business_reference, coalesce(l.line_no, 0),
		       coalesce(l.ledger_account, ''), coalesce(l.side, ''), coalesce(l.amount_minor, 0),
		       coalesce(a.account_reference, ''), coalesce(l.liability_id::text, ''),
		       coalesce(l.component, ''), coalesce(l.credit_id::text, ''),
		       coalesce(l.bank_account, ''), l.id IS NULL
		FROM accounting.ledger_journal j
		JOIN accounting.ledger_entry e ON e.journal_id = j.id
		LEFT JOIN accounting.ledger_line l ON l.entry_id = e.id
		LEFT JOIN accounting.taxpayer_account a ON a.id = l.account_id
		WHERE ($1::timestamptz IS NULL OR j.recorded_at <= $1)
		ORDER BY j.id, e.id, l.line_no`, recordedBefore)
	if err != nil {
		return Ledger{}, err
	}
	var lines []Line
	var line Line
	var nilLine bool
	_, err = pgx.ForEachRow(rows, []any{&line.Journal, &line.Entry, &line.LineNo,
		&line.LedgerAccount, &line.Side, &line.AmountMinor, &line.Account,
		&line.Liability, &line.Component, &line.Credit, &line.BankAccount, &nilLine}, func() error {
		if nilLine {
			lines = append(lines, Line{Journal: line.Journal, Entry: line.Entry, NilEntry: true})
		} else {
			lines = append(lines, line)
		}
		return nil
	})
	if err != nil {
		return Ledger{}, err
	}
	return Fold(lines), nil
}

// LoadChains reads the stored account chains in the same shape as Fold.Chains.
func LoadChains(ctx context.Context, db store.DBTX) (map[string][]Link, error) {
	rows, err := db.Query(ctx, `
		SELECT coalesce(a.account_reference, ''), j.journal_reference, c.revision,
		       c.previous_sha256, c.sha256
		FROM accounting.account_chain c
		JOIN accounting.ledger_journal j ON j.id = c.journal_id
		LEFT JOIN accounting.taxpayer_account a ON a.id = c.account_id
		ORDER BY c.account_id, c.revision`)
	if err != nil {
		return nil, err
	}
	chains := make(map[string][]Link)
	var ref, journal string
	var revision int
	var previous, hash []byte
	_, err = pgx.ForEachRow(rows, []any{&ref, &journal, &revision, &previous, &hash}, func() error {
		link := Link{Journal: journal, Revision: revision}
		copy(link.Previous[:], previous)
		copy(link.Hash[:], hash)
		chains[ref] = append(chains[ref], link)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return chains, nil
}
