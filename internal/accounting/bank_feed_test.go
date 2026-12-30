package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func bankFeedFixture(t *testing.T, family, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("bankfile", "testdata", family, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decodeBankStatement(t *testing.T, body string) BankStatement {
	t.Helper()
	var loaded BankStatement
	if err := json.Unmarshal([]byte(body), &loaded); err != nil {
		t.Fatal(err)
	}
	return loaded
}

func entryLineCount(t *testing.T, st *Store, account, entryReference string) int {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM bank_statement_line
		WHERE bank_account=$1 AND entry_reference=$2`, account, entryReference).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestBankFeedNotificationAndLaterStatementKeepOneLine(t *testing.T) {
	t.Parallel()
	f := bankSetup(t).withCollectionFormat(t, "camt")
	notification := decodeBankStatement(t, f.upload(t, f.actor, "collections",
		bankFeedFixture(t, "camt054", "republic_of_example_notification_1.xml"), http.StatusOK, "", ""))
	if notification.Kind != "notification" || notification.SequenceNo != 1 ||
		notification.StatementOn != "2026-02-28" || notification.OpeningBalance != "" ||
		notification.ClosingBalance != "" || len(notification.Lines) != 2 {
		t.Fatalf("notification = %+v", notification)
	}
	if _, lines := f.counts(t); lines != 2 {
		t.Fatalf("lines after notification = %d, want 2", lines)
	}
	statement := decodeBankStatement(t, f.upload(t, f.actor, "collections",
		camtFixture(t, "republic_of_example_statement_1.xml"), http.StatusOK, "", ""))
	if statement.Kind != "statement" || statement.OpeningBalance != "1000.00" ||
		statement.ClosingBalance != "2050.00" {
		t.Fatalf("statement = %+v", statement)
	}
	if statements, lines := f.counts(t); statements != 2 || lines != 2 {
		t.Fatalf("stored after both = %d files, %d lines", statements, lines)
	}
	query := BankStatementLinesQuery{Store: f.store, Pack: f.pack}
	lines, err := query.ReportedLines(t.Context(), statement.BankAccount, 0)
	if err != nil || len(lines) != 4 || lines[0].Kind != notification.Kind || lines[2].Kind != statement.Kind ||
		lines[0].EntryReference != lines[2].EntryReference || lines[0].ID >= lines[2].ID {
		t.Fatalf("reported entries = %+v, %v", lines, err)
	}
	tail, err := query.ReportedLines(t.Context(), statement.BankAccount, lines[2].ID)
	if err != nil || len(tail) != 1 || tail[0] != lines[3] {
		t.Fatalf("remaining entries = %+v, %v", tail, err)
	}
	for _, reference := range []string{"EXAMPLE-E-001", "EXAMPLE-E-002"} {
		if count := entryLineCount(t, f.store, "collections", reference); count != 1 {
			t.Fatalf("lines for %s = %d, want 1", reference, count)
		}
	}
}

func TestBankFeedStatementThenNotificationKeepOneLine(t *testing.T) {
	t.Parallel()
	f := bankSetup(t).withCollectionFormat(t, "camt")
	f.upload(t, f.actor, "collections",
		camtFixture(t, "republic_of_example_statement_1.xml"), http.StatusOK, "", "")
	notification := decodeBankStatement(t, f.upload(t, f.actor, "collections",
		bankFeedFixture(t, "camt054", "republic_of_example_notification_1.xml"), http.StatusOK, "", ""))
	if notification.Kind != "notification" || len(notification.Lines) != 2 {
		t.Fatalf("notification = %+v", notification)
	}
	if statements, lines := f.counts(t); statements != 2 || lines != 2 {
		t.Fatalf("stored after both = %d files, %d lines", statements, lines)
	}
	if count := entryLineCount(t, f.store, "collections", "EXAMPLE-E-001"); count != 1 {
		t.Fatalf("lines for EXAMPLE-E-001 = %d, want 1", count)
	}
}

func TestBankFeedBatchSplitsItemsAndCountsMoneyOnce(t *testing.T) {
	t.Parallel()
	f := bankSetup(t).withCollectionFormat(t, "camt")
	loaded := decodeBankStatement(t, f.upload(t, f.actor, "collections",
		bankFeedFixture(t, "camt054", "republic_of_example_batch_notification_1.xml"), http.StatusOK, "", ""))
	want := []BankStatementLine{
		{LineReference: "1", EntryReference: "EXAMPLE-B-001", ValueOn: "2026-02-20", Amount: "1200.00",
			ReferenceText: "Batch receipt", State: bankStatementLineUnexplained, Revision: 1},
		{LineReference: "2", EntryReference: "EXAMPLE-B-001-I1", BatchEntryReference: "EXAMPLE-B-001",
			ValueOn: "2026-02-20", Amount: "800.00", ReferenceText: "Item one",
			State: bankStatementLineUnexplained, Revision: 1},
		{LineReference: "3", EntryReference: "EXAMPLE-B-001-I2", BatchEntryReference: "EXAMPLE-B-001",
			ValueOn: "2026-02-20", Amount: "400.00", ReferenceText: "Item two",
			State: bankStatementLineUnexplained, Revision: 1},
	}
	if loaded.Kind != "notification" || len(loaded.Lines) != len(want) {
		t.Fatalf("batch notification = %+v", loaded)
	}
	for i, line := range loaded.Lines {
		if !reflect.DeepEqual(line, want[i]) {
			t.Fatalf("line %d = %+v, want %+v", i, line, want[i])
		}
	}
	read := decodeBankStatement(t, f.get(t, f.actor, loaded.Reference, http.StatusOK, ""))
	for i, line := range read.Lines {
		if !reflect.DeepEqual(line, want[i]) {
			t.Fatalf("read line %d = %+v, want %+v", i, line, want[i])
		}
	}
	var items, parents, total int64
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM bank_statement_line WHERE parent_line_id IS NOT NULL),
		(SELECT count(DISTINCT parent_line_id) FROM bank_statement_line WHERE parent_line_id IS NOT NULL),
		(SELECT COALESCE(sum(amount_minor), 0) FROM bank_statement_line WHERE parent_line_id IS NULL)`).
		Scan(&items, &parents, &total)
	if err != nil {
		t.Fatal(err)
	}
	if items != 2 || parents != 1 || total != 120000 {
		t.Fatalf("batch counts = %d items, %d parents, top-level total %d", items, parents, total)
	}
}

func TestBankFeedIntradayLeavesStatementBalancesUnchanged(t *testing.T) {
	t.Parallel()
	f := bankSetup(t).withCollectionFormat(t, "camt")
	statement := decodeBankStatement(t, f.upload(t, f.actor, "collections",
		camtFixture(t, "republic_of_example_statement_1.xml"), http.StatusOK, "", ""))
	intraday := decodeBankStatement(t, f.upload(t, f.actor, "collections",
		bankFeedFixture(t, "camt052", "republic_of_example_intraday_1.xml"), http.StatusOK, "", ""))
	if intraday.Kind != "intraday" || intraday.SequenceNo != 2 || intraday.StatementOn != "2026-02-28" ||
		intraday.OpeningBalance != "" || intraday.ClosingBalance != "" || len(intraday.Lines) != 1 ||
		intraday.Lines[0].EntryReference != "EXAMPLE-I-001" || intraday.Lines[0].Amount != "500.00" {
		t.Fatalf("intraday report = %+v", intraday)
	}
	assertBookedStatementPage(t, f, statement)
	read := decodeBankStatement(t, f.get(t, f.actor, statement.Reference, http.StatusOK, ""))
	if read.OpeningBalance != "1000.00" || read.ClosingBalance != "2050.00" {
		t.Fatalf("statement balances changed to %s/%s", read.OpeningBalance, read.ClosingBalance)
	}
	next := decodeBankStatement(t, f.upload(t, f.actor, "collections",
		camtFixture(t, "republic_of_example_statement_2.xml"), http.StatusOK, "", ""))
	if next.Kind != "statement" || next.SequenceNo != 2 || next.OpeningBalance != "2050.00" {
		t.Fatalf("next statement = %+v", next)
	}
}

func TestBankFeedRefusesMalformedFilesAndDuplicates(t *testing.T) {
	t.Parallel()
	f := bankSetup(t).withCollectionFormat(t, "camt")
	notificationFile := bankFeedFixture(t, "camt054", "republic_of_example_notification_1.xml")
	f.upload(t, f.actor, "collections", notificationFile, http.StatusOK, "", "")
	f.upload(t, f.actor, "collections", notificationFile, http.StatusConflict, "statement_already_loaded", "/file")

	malformed := []byte(`<Document xmlns="urn:iso:std:iso:20022:tech:xsd:camt.054.001.08">` +
		`<BkToCstmrDbtCdtNtfctn><Ntfctn><Id>X</Id><ElctrncSeqNb>1</ElctrncSeqNb></Ntfctn></BkToCstmrDbtCdtNtfctn></Document>`)
	f.upload(t, f.actor, "collections", malformed, http.StatusUnprocessableEntity, "file_malformed", "/file")
	f.upload(t, f.actor, "collections",
		camtFixture(t, "republic_of_example_unknown_namespace.xml"),
		http.StatusUnprocessableEntity, "file_format_unknown", "/file")
	if statements, lines := f.counts(t); statements != 1 || lines != 2 {
		t.Fatalf("stored after refusals = %d files, %d lines", statements, lines)
	}
}

func TestBankFeedBatchParentMustExist(t *testing.T) {
	t.Parallel()
	_, err := batchLineParent(map[string]int64{}, "B-1")
	var issues requestIssues
	if !errors.As(err, &issues) || len(issues) != 1 || !strings.Contains(issues[0].Detail, "B-1") {
		t.Fatalf("missing batch parent = %v", err)
	}
	parent, err := batchLineParent(map[string]int64{"B-1": 7}, "B-1")
	if err != nil || parent == nil || *parent != 7 {
		t.Fatalf("batch parent = %v, %v", parent, err)
	}
}

func assertBookedStatementPage(t *testing.T, f bankFixture, statement BankStatement) {
	t.Helper()
	q := BankStatementLinesQuery{Store: f.store, Pack: f.pack}
	if _, err := q.BookedLines(t.Context(), statement.BankAccount, -1); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("negative booking cursor = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.BookedLines(cancelled, statement.BankAccount, 0); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled booking read = %v", err)
	}
	lines, err := q.BookedLines(t.Context(), statement.BankAccount, 0)
	if err != nil || len(lines) != len(statement.Lines) || len(lines) != 2 {
		t.Fatalf("booked lines = %+v, %v", lines, err)
	}
	page, err := q.BookedLines(t.Context(), statement.BankAccount, lines[0].ID)
	if err != nil || len(page) != 1 || page[0] != lines[1] || page[0].EntryReference != statement.Lines[1].EntryReference {
		t.Fatalf("booked lines after first = %+v, %v", page, err)
	}
}
