package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

const (
	matchBank          = "collections"
	matchTreasuryID    = "treasury-a"
	matchRef           = "REF-A"
	matchAmount        = "1500.00"
	matchSmall         = "500.00"
	matchPaymentAmount = "700.00"
	matchReceiptOne    = "26RV000001"
	matchReceiptTwo    = "26RV000002"
	matchPaymentOne    = "26PV000001"
	matchEntryRef      = "E-REF-001"
	matchEntryTwo      = "E-TWO-001"
	matchEntryDate     = "E-DATE-001"
	matchEntryPositive = "E-POS-001"
	matchEntryNegative = "E-NEG-001"
	matchStatementOn   = "2026-02-28"
	matchValueDate     = "2026-02-16"
	matchWithinDate    = "2026-02-18"
	matchOutsideDate   = "2026-02-22"
	matchFarDate       = "2026-02-10"
	matchReceiptDraft  = `{"type":"receipt","lines":[
		{"ledger_account":"1010","side":"debit","amount":%q},
		{"ledger_account":"4100","side":"credit","amount":%q}]}`
	matchPaymentDraft = `{"type":"payment","lines":[
		{"ledger_account":"5100","side":"debit","amount":%q},
		{"ledger_account":"1010","side":"credit","amount":%q}]}`
	matchReferenceBody = `{"bank_reference":%q}`
)

type matchingFixture struct {
	requestFixture
	statements http.Handler
}

type bankMatchRecord struct {
	statementLineID int64
	ledgerLineID    int64
	method          string
	actor           string
}

func matchingSetup(t *testing.T) matchingFixture {
	t.Helper()
	f := voucherSetup(t)
	return matchingFixture{
		requestFixture: f,
		statements:     NewBankStatementHandler(f.service.store, f.service.pack, f.service.clock),
	}
}

func (m *matchingFixture) useChart() {
	m.handler = NewChartHandler(m.service.store, m.service.pack, audit.NewWriter(m.service.clock))
}

func (m matchingFixture) bank() bankFixture {
	return bankFixture{handler: m.statements, store: m.service.store}
}

func postMatchVoucher(t *testing.T, f requestFixture, draft, voucher string) {
	t.Helper()
	d := voucherDraft(t, f, draft)
	path := RequestsPath + d.Reference
	f.submitVoucher(t, path, revOne, voucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, http.StatusOK, "")
}

func receiptDraftBody(amount string) string {
	return fmt.Sprintf(matchReceiptDraft, amount, amount)
}

func paymentDraftBody(amount string) string {
	return fmt.Sprintf(matchPaymentDraft, amount, amount)
}

func addMatchReference(t *testing.T, f requestFixture, treasury auth.Principal, line, reference string) {
	t.Helper()
	f.call(t, treasury, cashLinePath(line), fmt.Sprintf(matchReferenceBody, reference), http.StatusOK, "")
}

func matchLines(t *testing.T, m matchingFixture) []cashLine {
	t.Helper()
	return readCashLines(t, m.requestFixture, collectionsJournal, checker(matchTreasuryID, treasuryRole))
}

func readBankMatches(t *testing.T, store *Store) []bankMatchRecord {
	t.Helper()
	rows, err := store.Query(t.Context(),
		`SELECT statement_line_id, ledger_line_id, method, actor FROM bank_match ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	matches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (bankMatchRecord, error) {
		var match bankMatchRecord
		err := row.Scan(&match.statementLineID, &match.ledgerLineID, &match.method, &match.actor)
		return match, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func statementLineID(t *testing.T, store *Store, reference string) int64 {
	t.Helper()
	var id int64
	err := store.QueryRow(t.Context(),
		`SELECT id FROM bank_statement_line WHERE entry_reference = $1`, reference).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func ledgerLineID(t *testing.T, reference string) int64 {
	t.Helper()
	id, err := strconv.ParseInt(reference, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func assertBankMatchAppendOnly(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Exec(t.Context(), `UPDATE bank_match SET method = 'manual'`); err == nil {
		t.Fatal("bank match update accepted")
	}
	if _, err := store.Exec(t.Context(), `DELETE FROM bank_match`); err == nil {
		t.Fatal("bank match delete accepted")
	}
}

func statementLineCSV(entryReference, valueOn, amount, reference string) string {
	return strings.Join([]string{entryReference, valueOn, amount, reference}, ",")
}

func TestAutomaticMatchByReferenceAndRepeat(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	treasury := checker(matchTreasuryID, treasuryRole)
	postMatchVoucher(t, m.requestFixture, receiptDraftBody(matchAmount), matchReceiptOne)
	m.useChart()
	lines := matchLines(t, m)
	if len(lines) != 1 {
		t.Fatalf("cash lines = %+v", lines)
	}
	addMatchReference(t, m.requestFixture, treasury, lines[0].Reference, matchRef)
	if matches := readBankMatches(t, m.service.store); len(matches) != 0 {
		t.Fatalf("matches before statement = %+v", matches)
	}

	file := statementCSV(1, matchStatementOn, "0.00", matchAmount,
		statementLineCSV(matchEntryRef, matchFarDate, matchAmount, matchRef))
	m.bank().upload(t, treasury, matchBank, file, http.StatusOK, "", "")
	want := bankMatchRecord{
		statementLineID: statementLineID(t, m.service.store, matchEntryRef),
		ledgerLineID:    ledgerLineID(t, lines[0].Reference),
		method:          bankMatchAutomatic,
		actor:           matchTreasuryID,
	}
	if matches := readBankMatches(t, m.service.store); len(matches) != 1 || matches[0] != want {
		t.Fatalf("matches = %+v, want %+v", matches, want)
	}
	assertBankMatchAppendOnly(t, m.service.store)

	second := statementCSV(2, matchStatementOn, matchAmount, matchAmount)
	m.bank().upload(t, treasury, matchBank, second, http.StatusOK, "", "")
	if again := readBankMatches(t, m.service.store); !slices.Equal(again, []bankMatchRecord{want}) {
		t.Fatalf("matches after repeat = %+v", again)
	}
}

func TestBankReferenceAdditionRunsAutomaticMatch(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	treasury := checker(matchTreasuryID, treasuryRole)
	postMatchVoucher(t, m.requestFixture, receiptDraftBody(matchAmount), matchReceiptOne)
	file := statementCSV(1, matchStatementOn, "0.00", matchAmount,
		statementLineCSV(matchEntryRef, matchFarDate, matchAmount, matchRef))
	m.bank().upload(t, treasury, matchBank, file, http.StatusOK, "", "")
	if matches := readBankMatches(t, m.service.store); len(matches) != 0 {
		t.Fatalf("matches before reference = %+v", matches)
	}

	m.useChart()
	lines := matchLines(t, m)
	addMatchReference(t, m.requestFixture, treasury, lines[0].Reference, matchRef)
	matches := readBankMatches(t, m.service.store)
	if len(matches) != 1 || matches[0].method != bankMatchAutomatic ||
		matches[0].actor != matchTreasuryID ||
		matches[0].ledgerLineID != ledgerLineID(t, lines[0].Reference) {
		t.Fatalf("matches after reference = %+v", matches)
	}
}

func TestAutomaticMatchLeavesTwoCandidatesForOfficer(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	treasury := checker(matchTreasuryID, treasuryRole)
	postMatchVoucher(t, m.requestFixture, receiptDraftBody(matchAmount), matchReceiptOne)
	postMatchVoucher(t, m.requestFixture, receiptDraftBody(matchAmount), matchReceiptTwo)
	file := statementCSV(1, matchStatementOn, "0.00", matchAmount,
		statementLineCSV(matchEntryTwo, matchValueDate, matchAmount, ""))
	created := m.bank().upload(t, treasury, matchBank, file, http.StatusOK, "", "")
	if matches := readBankMatches(t, m.service.store); len(matches) != 0 {
		t.Fatalf("two candidates matched = %+v", matches)
	}

	var loaded BankStatement
	if err := json.Unmarshal([]byte(created), &loaded); err != nil {
		t.Fatal(err)
	}
	listed := m.bank().get(t, treasury, loaded.Reference, http.StatusOK, "")
	var statement BankStatement
	if err := json.Unmarshal([]byte(listed), &statement); err != nil {
		t.Fatal(err)
	}
	if len(statement.Lines) != 1 || statement.Lines[0].EntryReference != matchEntryTwo ||
		statement.Lines[0].State != bankStatementLineUnexplained {
		t.Fatalf("listed lines = %+v", statement.Lines)
	}
}

func TestAutomaticMatchByValueDateWithinPackTolerance(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	treasury := checker(matchTreasuryID, treasuryRole)
	postMatchVoucher(t, m.requestFixture, receiptDraftBody(matchSmall), matchReceiptOne)
	file := statementCSV(1, matchStatementOn, "0.00", matchSmall,
		statementLineCSV(matchEntryDate, matchWithinDate, matchSmall, ""))
	m.bank().upload(t, treasury, matchBank, file, http.StatusOK, "", "")
	matches := readBankMatches(t, m.service.store)
	if len(matches) != 1 || matches[0].method != bankMatchAutomatic ||
		matches[0].statementLineID != statementLineID(t, m.service.store, matchEntryDate) {
		t.Fatalf("date tolerance match = %+v", matches)
	}
}

func TestAutomaticMatchChecksSignedAmountAndTolerance(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	treasury := checker(matchTreasuryID, treasuryRole)
	postMatchVoucher(t, m.requestFixture, paymentDraftBody(matchPaymentAmount), matchPaymentOne)
	first := statementCSV(1, matchStatementOn, "0.00", matchPaymentAmount,
		statementLineCSV(matchEntryPositive, matchValueDate, matchPaymentAmount, ""))
	m.bank().upload(t, treasury, matchBank, first, http.StatusOK, "", "")
	second := statementCSV(2, matchStatementOn, matchPaymentAmount, "0.00",
		statementLineCSV(matchEntryNegative, matchOutsideDate, "-"+matchPaymentAmount, ""))
	m.bank().upload(t, treasury, matchBank, second, http.StatusOK, "", "")
	if matches := readBankMatches(t, m.service.store); len(matches) != 0 {
		t.Fatalf("wrong sign or date matched = %+v", matches)
	}
}

func TestMatchBankAccountUnknownBank(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	err := m.service.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return matchBankAccount(ctx, tx, m.service.pack, "absent", matchTreasuryID)
	})
	if !errors.Is(err, errUnknownBank) {
		t.Fatalf("unknown bank error = %v", err)
	}
}

func TestMatchBankAccountReportsQueryFailure(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	err := m.service.store.WithTx(t.Context(), func(_ context.Context, tx pgx.Tx) error {
		return matchBankAccount(cancelled, tx, m.service.pack, matchBank, matchTreasuryID)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled query error = %v", err)
	}
}

func TestMatchLineReportsQueryFailure(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, reference := range []string{"", matchEntryRef} {
		err := m.service.store.WithTx(t.Context(), func(_ context.Context, tx pgx.Tx) error {
			matcher := bankMatcher{tx: tx, ledgerAccount: "1010", bankAccount: matchBank,
				tolerance: 1, actor: matchTreasuryID}
			return matcher.matchLine(cancelled, unmatchedStatementLine{id: 1, entryReference: reference,
				valueOn: matchValueDate, amountMinor: 1})
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled query error for %q = %v", reference, err)
		}
	}
}
