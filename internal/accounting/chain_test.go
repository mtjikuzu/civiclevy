package accounting

import (
	"crypto/sha256"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestCanonicalChainHashIsRepeatable(t *testing.T) {
	t.Parallel()
	lines := []chainLine{{Journal: "J1", Entry: "R1", LineNo: 1, LedgerAccount: "recv",
		Side: acctest.Debit, AmountMinor: 25, Account: "ACC-1"}}
	var start [sha256.Size]byte
	first, err := canonicalChainContent(start, lines)
	if err != nil {
		t.Fatal(err)
	}
	again, err := canonicalChainContent(start, lines)
	if err != nil || sha256.Sum256(again) != sha256.Sum256(first) {
		t.Fatalf("identical input produced %x then %x, %v", first, again, err)
	}
	lines[0].AmountMinor++
	changed, err := canonicalChainContent(start, lines)
	if err != nil || sha256.Sum256(changed) == sha256.Sum256(first) {
		t.Fatalf("changed amount produced %x after %x, %v", changed, first, err)
	}
}

func chainDB(t *testing.T) *pgx.Conn {
	t.Helper()
	db := acctest.Database(t, storetest.AccountingURL)
	_, err := db.Exec(t.Context(), `
		SET ROLE civiclevy_accounting_runtime;
		SET search_path = accounting;
		INSERT INTO accounting_period (period, fiscal_year) VALUES ('2026-02', 2026);
		INSERT INTO taxpayer_account (registration_reference, taxpayer_reference, tax_type, currency)
		VALUES ('reg-1','tp-1','vat','local'), ('reg-2','tp-2','vat','local');
		INSERT INTO ledger_account
		    (code, name, level, class, normal_side, leaf, taxpayer_level, component, manual_allowed, gfs_code, active)
		VALUES ('recv','Receivable',1,'asset','debit',true,true,'TAXLB',false,'1',true),
		       ('bank','Bank',1,'asset','debit',true,false,'',false,'2',true),
		       ('rev','Revenue',1,'revenue','credit',true,false,'',false,'3',true)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), acctest.InsertLiability, 42, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), acctest.InsertCredit, 7, 1); err != nil {
		t.Fatal(err)
	}
	return db
}

func writeChainJournal(t *testing.T, db *pgx.Conn, ref, lines string) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), db, func(tx pgx.Tx) error {
		ctx := t.Context()
		var journalID int64
		err := tx.QueryRow(ctx, `INSERT INTO ledger_journal
			(journal_reference, recorded_at, posting_period, actor, pack_version)
			VALUES ($1, '2026-02-16 12:00Z', '2026-02', 'system', 'example') RETURNING id`, ref).Scan(&journalID)
		if err != nil {
			return err
		}
		var entryID int64
		err = tx.QueryRow(ctx, `INSERT INTO ledger_entry
			(journal_id, source, kind, business_reference, content_sha256, effective_on, currency, nil)
			VALUES ($1, 'accounting', 'adjustment', $2, repeat('a', 64), '2026-02-16', 'local', $3)
			RETURNING id`, journalID, ref+"/entry", lines == "").Scan(&entryID)
		if err != nil {
			return err
		}
		if lines != "" {
			if _, err := tx.Exec(ctx, lines, entryID); err != nil {
				return err
			}
		}
		return AppendAccountChains(ctx, tx, journalID)
	})
	if err != nil {
		t.Fatal(err)
	}
}

const taxpayerLines = `INSERT INTO ledger_line
	(entry_id, line_no, ledger_account, side, amount_minor, account_id, liability_id, component, credit_id, bank_account)
	VALUES ($1, 4, 'rev', 'credit', 2, NULL, NULL, '', NULL, ''),
	       ($1, 3, 'recv', 'credit', 5, 1, NULL, '', 7, 'collections'),
	       ($1, 2, 'recv', 'debit', 3, 2, NULL, '', NULL, ''),
	       ($1, 1, 'recv', 'debit', 4, 1, 42, 'TAXLB', NULL, '')`

func TestThreeJournalLinksMatchIndependentFold(t *testing.T) {
	t.Parallel()
	db := chainDB(t)
	const chartLines = `INSERT INTO ledger_line (entry_id, line_no, ledger_account, side, amount_minor)
		VALUES ($1, 1, 'bank', 'debit', 10), ($1, 2, 'rev', 'credit', 10)`
	writeChainJournal(t, db, "J1", taxpayerLines)
	writeChainJournal(t, db, "J2", chartLines)
	writeChainJournal(t, db, "J3", taxpayerLines)
	writeChainJournal(t, db, "J4", chartLines)
	writeChainJournal(t, db, "J5", taxpayerLines)

	ctx := t.Context()
	want, err := acctest.Load(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(ctx, `SELECT coalesce(a.account_reference, ''), j.journal_reference,
		c.revision, c.previous_sha256, c.sha256
		FROM account_chain c JOIN ledger_journal j ON j.id = c.journal_id
		LEFT JOIN taxpayer_account a ON a.id = c.account_id ORDER BY c.revision`)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string][]acctest.Link)
	var ref string
	var link acctest.Link
	var previous, hash []byte
	_, err = pgx.ForEachRow(rows, []any{&ref, &link.Journal, &link.Revision, &previous, &hash}, func() error {
		link.Previous = [sha256.Size]byte(previous)
		link.Hash = [sha256.Size]byte(hash)
		got[ref] = append(got[ref], link)
		return nil
	})
	if err != nil || !reflect.DeepEqual(got, want.Chains) {
		t.Fatalf("stored chains = %+v, %v, want %+v", got, err, want.Chains)
	}
	var count int
	err = db.QueryRow(ctx, "SELECT count(*) FROM taxpayer_account WHERE revision = 3").Scan(&count)
	if err != nil || count != 2 {
		t.Fatalf("accounts at revision 3 = %d, %v", count, err)
	}
}

func TestNilJournalUsesAppendOnlyGeneralChain(t *testing.T) {
	t.Parallel()
	db := chainDB(t)
	writeChainJournal(t, db, "nil", "")
	ctx := t.Context()
	var hash []byte
	err := db.QueryRow(ctx, "SELECT sha256 FROM account_chain WHERE account_id = 0 AND revision = 1").Scan(&hash)
	if err != nil || [sha256.Size]byte(hash) != sha256.Sum256(append(make([]byte, sha256.Size), "[]"...)) {
		t.Fatalf("general chain for empty lines = %x, %v", hash, err)
	}
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		return AppendAccountChains(ctx, tx, 1)
	})
	requireChainError(t, err, "23505")
	for _, stmt := range []string{"UPDATE account_chain SET revision = 2", "DELETE FROM account_chain"} {
		_, err = db.Exec(ctx, stmt)
		requireChainError(t, err, "42501")
		if _, err := db.Exec(ctx, "SET ROLE civiclevy_owner"); err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(ctx, stmt)
		requireChainError(t, err, "P0001")
		if _, err := db.Exec(ctx, "SET ROLE civiclevy_accounting_runtime"); err != nil {
			t.Fatal(err)
		}
	}
}

func requireChainError(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("got %v, want SQLSTATE %s", err, code)
	}
}

func TestChainAppendFailsOnUnreadableEvidence(t *testing.T) {
	t.Parallel()
	db := chainDB(t)
	ctx := t.Context()
	writeChainJournal(t, db, "J1", taxpayerLines)
	for _, deny := range []string{
		"REVOKE SELECT ON account_chain FROM civiclevy_accounting_runtime",
		"REVOKE SELECT ON ledger_line FROM civiclevy_accounting_runtime",
	} {
		err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, deny); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime"); err != nil {
				return err
			}
			return AppendAccountChains(ctx, tx, 1)
		})
		requireChainError(t, err, "42501")
	}
}
