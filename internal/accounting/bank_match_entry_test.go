package accounting

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

type receiptBankFixture struct {
	receiptFixture
	bank bankFixture
}

func newReceiptBankFixture(t *testing.T) receiptBankFixture {
	t.Helper()
	f := newReceiptFixture(t, func(context.Context, pgx.Tx, string, time.Time, InstructionRefused) error {
		return errors.New("unexpected payment refusal")
	})
	return receiptBankFixture{
		receiptFixture: f,
		bank: bankFixture{
			handler: NewBankStatementHandler(f.st, f.Pack, f.Clock),
			store:   f.st, pack: f.Pack,
		},
	}
}

func (f receiptBankFixture) postReceipt(t *testing.T, paymentRef string, minor int64, entryRef string) {
	t.Helper()
	p := f.ClearedPayment(paymentRef, minor)
	p["schema_version"] = 2
	if entryRef != "" {
		p["bank_entry_reference"] = entryRef
	}
	if err := f.deliver(t, "event-"+paymentRef, p); err != nil {
		t.Fatalf("post %s: %v", paymentRef, err)
	}
}

func assertAutomaticMatches(t *testing.T, st *Store, entryReference string, want int) {
	t.Helper()
	var id int64
	var state string
	err := st.QueryRow(t.Context(), `SELECT id, state FROM bank_statement_line WHERE entry_reference = $1`,
		entryReference).Scan(&id, &state)
	if err != nil {
		t.Fatal(err)
	}
	var matches, owned int
	err = st.QueryRow(t.Context(), `SELECT count(*),
			count(*) FILTER (WHERE r.bank_reference = $2)
		FROM bank_match m
		JOIN ledger_line l ON l.id = m.ledger_line_id
		LEFT JOIN cash_reference r ON r.line_id = l.id
		WHERE m.statement_line_id = $1 AND m.method = 'automatic'
		  AND NOT EXISTS (SELECT 1 FROM bank_match_removal removal WHERE removal.match_id = m.id)`,
		id, entryReference).Scan(&matches, &owned)
	if err != nil {
		t.Fatal(err)
	}
	wantState := bankStatementLineUnexplained
	if want > 0 {
		wantState = bankStatementLineMatched
	}
	if state != wantState || matches != want || owned != want {
		t.Fatalf("%s: state=%q matches=%d owned=%d, want %q %d",
			entryReference, state, matches, owned, wantState, want)
	}
}

func uploadMatchedStatement(t *testing.T, f receiptBankFixture, treasury auth.Principal,
	sequence int, opening, closing string, lines ...string,
) {
	t.Helper()
	file := statementCSV(sequence, matchStatementOn, opening, closing, lines...)
	f.bank.upload(t, treasury, matchBank, file, http.StatusOK, "", "")
}

func checkRecordBankEntryReferenceGuards(t *testing.T, f receiptBankFixture) {
	t.Helper()
	poster := journalPoster{pack: f.Pack}
	for _, tc := range []struct {
		bank      string
		entryID   int64
		unknown   bool
		wantError bool
	}{
		{bank: "absent", unknown: true, wantError: true},
		{bank: matchBank, wantError: true},
	} {
		err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return poster.recordBankEntryReference(ctx, tx, tc.entryID, &receiptPosting{
				PaymentCleared: PaymentCleared{
					SchemaVersion: 2, BankAccount: tc.bank, BankEntryReference: "E-GUARD",
				},
			})
		})
		if tc.unknown && !errors.Is(err, errUnknownBank) {
			t.Fatalf("unknown bank error = %v", err)
		}
		if !tc.unknown && (err == nil) != !tc.wantError {
			t.Fatalf("missing cash line error = %v", err)
		}
	}
}

func TestAutomaticMatchUsesReceiptEntryReferences(t *testing.T) {
	t.Parallel()
	f := newReceiptBankFixture(t)
	treasury := checker(matchTreasuryID, treasuryRole)
	f.postReceipt(t, "PAY-SPLIT-1", 70_000, "E-SPLIT")
	f.postReceipt(t, "PAY-SPLIT-2", 30_000, "E-SPLIT")
	f.postReceipt(t, "PAY-ONE", 10_000, "E-ONE")
	f.postReceipt(t, "PAY-TWO", 10_000, "E-TWO")
	f.postReceipt(t, "PAY-SHORT-1", 50_000, "E-SHORT")
	f.postReceipt(t, "PAY-SHORT-2", 40_000, "E-SHORT")

	uploadMatchedStatement(t, f, treasury, 1, "0.00", "1000.00",
		statementLineCSV("E-SPLIT", matchValueDate, "1000.00", ""))
	assertAutomaticMatches(t, f.st, "E-SPLIT", 2)

	uploadMatchedStatement(t, f, treasury, 2, "1000.00", "1200.00",
		statementLineCSV("E-TWO", matchValueDate, "100.00", ""),
		statementLineCSV("E-ONE", matchValueDate, "100.00", ""))
	assertAutomaticMatches(t, f.st, "E-TWO", 1)
	assertAutomaticMatches(t, f.st, "E-ONE", 1)

	uploadMatchedStatement(t, f, treasury, 3, "1200.00", "2200.00",
		statementLineCSV("E-SHORT", matchValueDate, "1000.00", ""))
	assertAutomaticMatches(t, f.st, "E-SHORT", 0)

	uploadMatchedStatement(t, f, treasury, 4, "2200.00", "2300.00",
		statementLineCSV("E-LATE", matchValueDate, "100.00", ""))
	f.postReceipt(t, "PAY-LATE", 10_000, "E-LATE")
	assertAutomaticMatches(t, f.st, "E-LATE", 1)
	checkRecordBankEntryReferenceGuards(t, f)
}
