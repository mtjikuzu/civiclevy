package acctest_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func journalDB(t *testing.T) *pgx.Conn {
	t.Helper()
	db := acctest.Database(t, storetest.AccountingURL)
	execSQL(t, db, `
		SET ROLE civiclevy_accounting_runtime;
		SET search_path = accounting;
		INSERT INTO accounting_period (period, fiscal_year) VALUES ('2026-02', 2026);
		INSERT INTO ledger_account
		    (code, name, level, class, normal_side, leaf, taxpayer_level, component, manual_allowed, gfs_code, active)
		VALUES ('recv', 'Receivable', 1, 'asset', 'debit', true, true, 'TAXLB', false, '1', true),
		       ('rev', 'Revenue', 1, 'revenue', 'credit', true, false, '', false, '2', true),
		       ('root', 'Parent', 1, 'asset', 'debit', false, false, '', false, '3', true),
		       ('old', 'Retired', 1, 'asset', 'debit', true, false, '', false, '4', false);
		INSERT INTO taxpayer_account (registration_reference, taxpayer_reference, tax_type, currency)
		VALUES ('reg-1', 'tp-1', 'vat', 'local')`)
	return db
}

func execSQL(t *testing.T, db *pgx.Conn, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("got %v, want SQLSTATE %s", err, code)
	}
}

const (
	begin      = "BEGIN"
	commit     = "COMMIT"
	rollback   = "ROLLBACK"
	assessment = "assessment"
	addLine    = `INSERT INTO ledger_line (entry_id, line_no, ledger_account, side, amount_minor, account_id)
		VALUES ($1, $2, $3, $4, $5, $6)`
	addJournal = `INSERT INTO ledger_journal
		(journal_reference, recorded_at, posting_period, actor, pack_version)
		VALUES ($1, '2026-02-16 12:00Z', '2026-02', 'system', 'example') RETURNING id`
	addEntry = `INSERT INTO ledger_entry
		(journal_id, source, kind, business_reference, content_sha256, effective_on, currency, nil, reverses_entry_id)
		VALUES ($1, 'filing', $2, $3, repeat('a', 64), '2026-02-20', 'local', $4, $5) RETURNING id`
	addPair = `INSERT INTO ledger_line (entry_id, line_no, ledger_account, side, amount_minor, account_id)
		VALUES ($1, 1, 'recv', 'debit', 100, 1), ($1, 2, 'rev', 'credit', $2, NULL)`
	checkViolation = "23514"
)

func insertID(t *testing.T, db *pgx.Conn, query string, args ...any) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(t.Context(), query, args...).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func startEntry(t *testing.T, db *pgx.Conn, isNil bool) int64 {
	t.Helper()
	execSQL(t, db, begin)
	journal := insertID(t, db, addJournal, "J1")
	return insertID(t, db, addEntry, journal, assessment, "R1", isNil, nil)
}

func TestOneMinorUnitImbalanceRollsBackBothViewsAtCommit(t *testing.T) {
	t.Parallel()
	db := journalDB(t)
	entry := startEntry(t, db, false)
	execSQL(t, db, addPair, entry, 99)
	_, err := db.Exec(t.Context(), commit)
	requireCode(t, err, checkViolation)
	var rows int
	err = db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_journal) +
		(SELECT count(*) FROM ledger_entry) + (SELECT count(*) FROM ledger_line)`).Scan(&rows)
	if err != nil || rows != 0 {
		t.Fatalf("rows after rejected posting = %d, %v", rows, err)
	}
}

func TestLineRequiresValidSidePositiveAmountAndMatchingActiveLeaf(t *testing.T) {
	t.Parallel()
	db := journalDB(t)
	for _, tc := range []struct {
		code    string
		account any
		side    string
		amount  int
	}{
		{"recv", nil, acctest.Debit, 1},
		{"rev", 1, acctest.Debit, 1},
		{"root", nil, acctest.Debit, 1},
		{"old", nil, acctest.Debit, 1},
		{"rev", nil, "both", 1},
		{"rev", nil, acctest.Credit, 0},
		{"rev", nil, acctest.Credit, -1},
	} {
		entry := startEntry(t, db, false)
		_, err := db.Exec(t.Context(), addLine, entry, 1, tc.code, tc.side, tc.amount, tc.account)
		requireCode(t, err, checkViolation)
		execSQL(t, db, rollback)
	}
}

func TestOnlyNilEntriesCanHaveNoLines(t *testing.T) {
	t.Parallel()
	db := journalDB(t)
	startEntry(t, db, false)
	_, err := db.Exec(t.Context(), commit)
	requireCode(t, err, checkViolation)

	entry := startEntry(t, db, true)
	execSQL(t, db, addPair, entry, 100)
	_, err = db.Exec(t.Context(), commit)
	requireCode(t, err, checkViolation)

	startEntry(t, db, true)
	execSQL(t, db, commit)
}

func TestDebitLineNumbersMustPrecedeCredits(t *testing.T) {
	t.Parallel()
	db := journalDB(t)
	entry := startEntry(t, db, false)
	execSQL(t, db, addLine, entry, 2, "recv", acctest.Debit, 10, 1)
	execSQL(t, db, addLine, entry, 1, "rev", acctest.Credit, 10, nil)
	_, err := db.Exec(t.Context(), commit)
	requireCode(t, err, checkViolation)
}

func TestMovementKeyAndReversalAreUniqueAcrossJournals(t *testing.T) {
	t.Parallel()
	db := journalDB(t)
	entry := startEntry(t, db, true)
	execSQL(t, db, commit)
	const reverse = "assessment_reversal"
	execSQL(t, db, begin)
	journal := insertID(t, db, addJournal, "J2")
	insertID(t, db, addEntry, journal, reverse, "R2", true, entry)
	execSQL(t, db, commit)

	for _, tc := range []struct {
		kind, ref  string
		target     any
		constraint string
	}{
		{assessment, "R1", nil, "ledger_movement_key"},
		{reverse, "R3", entry, "ledger_reversed_once"},
	} {
		execSQL(t, db, begin)
		journal = insertID(t, db, addJournal, "J3")
		_, err := db.Exec(t.Context(), addEntry, journal, tc.kind, tc.ref, true, tc.target)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != tc.constraint {
			t.Fatalf("got %v, want unique violation on %s", err, tc.constraint)
		}
		execSQL(t, db, rollback)
	}
}

func TestPostedRowsRejectUpdatesAndDeletesEvenForOwner(t *testing.T) {
	t.Parallel()
	db := journalDB(t)
	entry := startEntry(t, db, false)
	execSQL(t, db, addPair, entry, 100)
	execSQL(t, db, commit)
	_, err := db.Exec(t.Context(), addLine, entry, 3, "rev", acctest.Credit, 1, nil)
	requireCode(t, err, checkViolation)

	for _, query := range []string{
		"UPDATE ledger_journal SET actor = 'other'", "DELETE FROM ledger_journal",
		"UPDATE ledger_entry SET reason = 'other'", "DELETE FROM ledger_entry",
		"UPDATE ledger_line SET amount_minor = 1", "DELETE FROM ledger_line",
	} {
		_, err := db.Exec(t.Context(), query)
		requireCode(t, err, "42501")
		execSQL(t, db, "SET ROLE civiclevy_owner")
		_, err = db.Exec(t.Context(), query)
		requireCode(t, err, "P0001")
		execSQL(t, db, "SET ROLE civiclevy_accounting_runtime")
	}
}

func TestLoadFoldsJournalEntryAndLineOrder(t *testing.T) {
	t.Parallel()
	db := journalDB(t)
	execSQL(t, db, acctest.InsertLiability, 42, 1)
	execSQL(t, db, acctest.InsertCredit, 7, 1)
	execSQL(t, db, begin)
	journal := insertID(t, db, addJournal, "J9")
	first := insertID(t, db, addEntry, journal, assessment, "R9", false, nil)
	second := insertID(t, db, addEntry, journal, assessment, "R8", false, nil)
	execSQL(t, db, addPair, second, 100)
	execSQL(t, db, `INSERT INTO ledger_line
		(entry_id, line_no, ledger_account, side, amount_minor, account_id, liability_id, component, credit_id, bank_account)
		VALUES ($1, 3, 'rev', 'credit', 2, NULL, NULL, '', NULL, ''),
		       ($1, 1, 'recv', 'debit', 6, 1, 42, 'TAXLB', NULL, ''),
		       ($1, 2, 'recv', 'credit', 4, 1, NULL, '', 7, 'collections')`, first)
	execSQL(t, db, commit)
	entry := startEntry(t, db, false)
	execSQL(t, db, addPair, entry, 100)
	execSQL(t, db, commit)

	const accountRef = "ACC-1"
	want := acctest.Fold([]acctest.Line{
		{Journal: "J9", Entry: "R9", LineNo: 1, LedgerAccount: "recv", Side: acctest.Debit, AmountMinor: 6, Account: accountRef, Liability: "42", Component: "TAXLB"},
		{Journal: "J9", Entry: "R9", LineNo: 2, LedgerAccount: "recv", Side: acctest.Credit, AmountMinor: 4, Account: accountRef, Credit: "7", BankAccount: "collections"},
		{Journal: "J9", Entry: "R9", LineNo: 3, LedgerAccount: "rev", Side: acctest.Credit, AmountMinor: 2},
		{Journal: "J9", Entry: "R8", LineNo: 1, LedgerAccount: "recv", Side: acctest.Debit, AmountMinor: 100, Account: accountRef},
		{Journal: "J9", Entry: "R8", LineNo: 2, LedgerAccount: "rev", Side: acctest.Credit, AmountMinor: 100},
		{Journal: "J1", Entry: "R1", LineNo: 1, LedgerAccount: "recv", Side: acctest.Debit, AmountMinor: 100, Account: accountRef},
		{Journal: "J1", Entry: "R1", LineNo: 2, LedgerAccount: "rev", Side: acctest.Credit, AmountMinor: 100},
	})
	got, err := acctest.Load(t.Context(), db)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("loaded ledger = %+v, %v, want %+v", got, err, want)
	}
}

func TestLoadReportsFailedReadInsteadOfEmptyBalances(t *testing.T) {
	t.Parallel()
	db := acctest.Database(t, storetest.AccountingURL)
	execSQL(t, db, `REVOKE SELECT ON accounting.ledger_line FROM civiclevy_accounting_runtime;
		SET ROLE civiclevy_accounting_runtime`)
	_, err := acctest.Load(t.Context(), db)
	requireCode(t, err, "42501")
	if err := db.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := acctest.Load(t.Context(), db); err == nil {
		t.Fatal("load succeeded on closed connection")
	}
}
