package accounting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type bankFixture struct {
	handler http.Handler
	store   *Store
	actor   auth.Principal
	pack    *countrypack.Pack
	clock   clock.Clock
}

func bankSetup(t *testing.T) bankFixture {
	t.Helper()
	st := accountStore(t)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	f := acctest.New(t)
	actor := auth.Principal{
		ID: "treasury-a", Roles: []auth.Role{"treasury_officer"},
		Office: "A", Offices: []auth.Office{"A"},
	}
	return bankFixture{
		handler: NewBankStatementHandler(st, f.Pack, f.Clock),
		store:   st, actor: actor, pack: f.Pack, clock: f.Clock,
	}
}

func (f bankFixture) limited(limit int64) bankFixture {
	f.handler = NewBankStatementHandler(f.store, f.pack, f.clock, WithBankStatementUploadLimit(limit))
	return f
}

func (f bankFixture) withCollectionFormat(t *testing.T, format string) bankFixture {
	t.Helper()
	pack := *f.pack
	pack.Accounting = f.pack.Accounting
	pack.Accounting.BankAccounts = slices.Clone(f.pack.Accounting.BankAccounts)
	found := false
	for i := range pack.Accounting.BankAccounts {
		if pack.Accounting.BankAccounts[i].Code == "collections" {
			pack.Accounting.BankAccounts[i].StatementFormat = format
			found = true
		}
	}
	if !found {
		t.Fatal("bank account collections not found")
	}
	f.pack = &pack
	f.handler = NewBankStatementHandler(f.store, f.pack, f.clock)
	return f
}

func statementCSV(sequence int, statementOn, opening, closing string, lines ...string) []byte {
	var file strings.Builder
	fmt.Fprintf(&file, "sequence_no,statement_on,opening_balance,closing_balance\n%d,%s,%s,%s\n", sequence, statementOn, opening, closing)
	file.WriteString("entry_reference,value_on,amount,reference_text\n")
	for _, line := range lines {
		file.WriteString(line + "\n")
	}
	return []byte(file.String())
}

func (f bankFixture) upload(t *testing.T, p auth.Principal, account string, content []byte,
	status int, reason, pointer string,
) string {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if account != "" {
		if err := writer.WriteField("bank_account", account); err != nil {
			t.Fatal(err)
		}
	}
	if content != nil {
		part, err := writer.CreateFormFile("file", "statement.csv")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "bank-statement"), p)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, BankStatementsPath, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return assertBankResponse(t, rec, status, reason, pointer)
}

func (f bankFixture) get(t *testing.T, p auth.Principal, ref string,
	status int, reason string,
) string {
	t.Helper()
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "bank-statement-read"), p)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, BankStatementsPath+"/"+ref, nil)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return assertBankResponse(t, rec, status, reason, "")
}

func assertBankResponse(t *testing.T, rec *httptest.ResponseRecorder, status int, reason, pointer string) string {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d: %s", rec.Code, status, rec.Body)
	}
	if status >= 400 && rec.Header().Get("Content-Type") != api.ProblemMediaType {
		t.Fatalf("problem media type missing: %s", rec.Header().Get("Content-Type"))
	}
	if reason != "" {
		var problem api.Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || len(problem.Errors) == 0 {
			t.Fatalf("problem for %s = %s, %v", reason, rec.Body, err)
		}
		if problem.Errors[0].Reason != reason {
			t.Fatalf("reason = %q, want %q: %s", problem.Errors[0].Reason, reason, rec.Body)
		}
		if pointer != "" && problem.Errors[0].Pointer != pointer {
			t.Fatalf("pointer = %q, want %q: %s", problem.Errors[0].Pointer, pointer, rec.Body)
		}
	}
	return rec.Body.String()
}

func (f bankFixture) counts(t *testing.T) (int, int) {
	t.Helper()
	var statements, lines int
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM bank_statement), (SELECT count(*) FROM bank_statement_line)`).
		Scan(&statements, &lines)
	if err != nil {
		t.Fatal(err)
	}
	return statements, lines
}

func camtFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("bankfile", "testdata", "camt053", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func mt940Fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("bankfile", "testdata", "mt940", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func bankProblemDetail(t *testing.T, body string) string {
	t.Helper()
	var problem api.Problem
	if err := json.Unmarshal([]byte(body), &problem); err != nil || len(problem.Errors) == 0 {
		t.Fatalf("problem = %s, %v", body, err)
	}
	return problem.Errors[0].Detail
}

func TestBankStatementLoadsCamt053XML(t *testing.T) {
	t.Parallel()
	f := bankSetup(t).withCollectionFormat(t, "camt053")
	created := f.upload(t, f.actor, "collections",
		camtFixture(t, "republic_of_example_statement_1.xml"), http.StatusOK, "", "")
	var loaded BankStatement
	if err := json.Unmarshal([]byte(created), &loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.SequenceNo != 1 || loaded.StatementOn != "2026-02-28" ||
		loaded.OpeningBalance != "1000.00" || loaded.ClosingBalance != "2050.00" || len(loaded.Lines) != 2 {
		t.Fatalf("loaded statement = %+v", loaded)
	}
	want := []BankStatementLine{
		{LineReference: "1", EntryReference: "EXAMPLE-E-001", ValueOn: "2026-02-10", Amount: "1200.00", ReferenceText: "Receipt from Example taxpayer", State: bankStatementLineUnexplained, Revision: 1},
		{LineReference: "2", EntryReference: "EXAMPLE-E-002", ValueOn: "2026-02-11", Amount: "-150.00", ReferenceText: "Example bank fee", State: bankStatementLineUnexplained, Revision: 1},
	}
	for i, line := range loaded.Lines {
		if !reflect.DeepEqual(line, want[i]) {
			t.Fatalf("line %d = %+v, want %+v", i, line, want[i])
		}
	}
	if statements, lines := f.counts(t); statements != 1 || lines != 2 {
		t.Fatalf("stored after load = %d statements, %d lines", statements, lines)
	}

	f.upload(t, f.actor, "collections", camtFixture(t, "republic_of_example_statement_3_gap.xml"),
		http.StatusUnprocessableEntity, "sequence_gap", "/sequence_no")
	if statements, lines := f.counts(t); statements != 1 || lines != 2 {
		t.Fatalf("stored after gap = %d statements, %d lines", statements, lines)
	}

	f.upload(t, f.actor, "collections", camtFixture(t, "republic_of_example_statement_2.xml"),
		http.StatusOK, "", "")
	if statements, lines := f.counts(t); statements != 2 || lines != 3 {
		t.Fatalf("stored after next statement = %d statements, %d lines", statements, lines)
	}
}

func TestBankStatementLoadsStructuredReferenceAndReturnDetails(t *testing.T) {
	t.Parallel()
	f := bankSetup(t).withCollectionFormat(t, "camt053")
	created := f.upload(t, f.actor, "collections",
		camtFixture(t, "republic_of_example_references_1.xml"), http.StatusOK, "", "")
	var loaded BankStatement
	if err := json.Unmarshal([]byte(created), &loaded); err != nil {
		t.Fatal(err)
	}
	want := []BankStatementLine{
		{LineReference: "1", EntryReference: "EXAMPLE-REF-001", ValueOn: "2026-02-10", Amount: "200.00",
			ReferenceText: "Receipt for example invoice", CreditorReference: "RF18539007547034",
			State: bankStatementLineUnexplained, Revision: 1},
		{LineReference: "2", EntryReference: "EXAMPLE-RET-001", ValueOn: "2026-02-12", Amount: "-50.00",
			ReferenceText: "Returned example payment", ReturnReasonCode: "AC01",
			OriginalEntryReference: "EXAMPLE-ORIG-ENTRY", OriginalEndToEndReference: "EXAMPLE-ORIG-E2E",
			State: bankStatementLineUnexplained, Revision: 1},
	}
	if len(loaded.Lines) != len(want) {
		t.Fatalf("loaded lines = %+v", loaded.Lines)
	}
	for i, line := range loaded.Lines {
		if !reflect.DeepEqual(line, want[i]) {
			t.Fatalf("line %d = %+v, want %+v", i, line, want[i])
		}
	}
	read := f.get(t, f.actor, loaded.Reference, http.StatusOK, "")
	var got BankStatement
	if err := json.Unmarshal([]byte(read), &got); err != nil {
		t.Fatal(err)
	}
	for i, line := range got.Lines {
		if !reflect.DeepEqual(line, want[i]) {
			t.Fatalf("read line %d = %+v, want %+v", i, line, want[i])
		}
	}
	booked, err := (BankStatementLinesQuery{Store: f.store, Pack: f.pack}).
		BookedLines(t.Context(), "collections", 0)
	if err != nil || len(booked) != 2 || booked[1].OriginalEntryReference != "EXAMPLE-ORIG-ENTRY" ||
		booked[1].OriginalEndToEndReference != "EXAMPLE-ORIG-E2E" {
		t.Fatalf("booked lines = %+v, err %v", booked, err)
	}
}

func TestBankStatementLoadsCSVReferenceColumn(t *testing.T) {
	t.Parallel()
	f := bankSetup(t)
	file := "sequence_no,statement_on,opening_balance,closing_balance\n" +
		"1,2026-02-28,0.00,10.00\n" +
		"entry_reference,value_on,amount,reference_text,reference\n" +
		"E-REF,2026-02-10,10.00,Receipt,RF18539007547034\n"
	body := f.upload(t, f.actor, "collections", []byte(file), http.StatusOK, "", "")
	var loaded BankStatement
	if err := json.Unmarshal([]byte(body), &loaded); err != nil {
		t.Fatal(err)
	}
	want := BankStatementLine{
		LineReference: "1", EntryReference: "E-REF", ValueOn: "2026-02-10", Amount: "10.00",
		ReferenceText: "Receipt", CreditorReference: "RF18539007547034",
		State: bankStatementLineUnexplained, Revision: 1,
	}
	if len(loaded.Lines) != 1 || !reflect.DeepEqual(loaded.Lines[0], want) {
		t.Fatalf("loaded lines = %+v, want [%+v]", loaded.Lines, want)
	}
}

func TestBankStatementRefusesMalformedCamt053XML(t *testing.T) {
	t.Parallel()
	f := bankSetup(t).withCollectionFormat(t, "camt053")
	missing := f.upload(t, f.actor, "collections",
		camtFixture(t, "republic_of_example_missing_closing_balance.xml"),
		http.StatusUnprocessableEntity, "file_malformed", "/file")
	if detail := bankProblemDetail(t, missing); !strings.Contains(detail, "CLBD") {
		t.Fatalf("missing closing detail = %q, want it to name CLBD", detail)
	}
	f.upload(t, f.actor, "collections",
		camtFixture(t, "republic_of_example_unknown_namespace.xml"),
		http.StatusUnprocessableEntity, "file_format_unknown", "/file")
	if statements, lines := f.counts(t); statements != 0 || lines != 0 {
		t.Fatalf("stored after malformed files = %d statements, %d lines", statements, lines)
	}
}

func TestBankStatementSequenceAndOpeningBalance(t *testing.T) {
	t.Parallel()
	f := bankSetup(t)
	for n := 1; n <= 12; n++ {
		file := statementCSV(n, "2026-02-28",
			fmt.Sprintf("%d.00", (n-1)*10), fmt.Sprintf("%d.00", n*10),
			fmt.Sprintf("E-%d,2026-02-10,10.00,Receipt %d", n, n))
		body := f.upload(t, f.actor, "collections", file, http.StatusOK, "", "")
		var loaded BankStatement
		if err := json.Unmarshal([]byte(body), &loaded); err != nil ||
			loaded.SequenceNo != n || loaded.Reference == "" || len(loaded.Lines) != 1 {
			t.Fatalf("statement %d = %s, %v", n, body, err)
		}
	}

	skipping := statementCSV(14, "2026-03-31", "130.00", "140.00", "E-14,2026-03-10,10.00,Receipt")
	f.upload(t, f.actor, "collections", skipping, http.StatusUnprocessableEntity, "sequence_gap", "/sequence_no")

	repeating := statementCSV(12, "2026-02-27", "110.00", "120.00", "E-12b,2026-02-10,10.00,Receipt")
	f.upload(t, f.actor, "collections", repeating, http.StatusUnprocessableEntity, "sequence_gap", "/sequence_no")

	wrongOpening := statementCSV(13, "2026-03-31", "130.00", "140.00", "E-13,2026-03-10,10.00,Receipt")
	f.upload(t, f.actor, "collections", wrongOpening, http.StatusUnprocessableEntity, "opening_balance_mismatch", "/opening_balance")

	if statements, lines := f.counts(t); statements != 12 || lines != 12 {
		t.Fatalf("stored after refusals = %d statements, %d lines", statements, lines)
	}
	next := statementCSV(13, "2026-03-31", "120.00", "130.00", "E-13,2026-03-10,10.00,Receipt")
	f.upload(t, f.actor, "collections", next, http.StatusOK, "", "")
	if statements, lines := f.counts(t); statements != 13 || lines != 13 {
		t.Fatalf("stored after next = %d statements, %d lines", statements, lines)
	}
}

func TestBankStatementRefusesLoadedFileTwice(t *testing.T) {
	t.Parallel()
	f := bankSetup(t)
	file := statementCSV(1, "2026-02-28", "100.00", "145.50",
		"E-001,2026-02-10,50.00,Receipt from TP-1",
		"E-002,2026-02-11,-4.50,Bank fee")
	first := f.upload(t, f.actor, "collections", file, http.StatusOK, "", "")
	var loaded BankStatement
	if err := json.Unmarshal([]byte(first), &loaded); err != nil {
		t.Fatal(err)
	}
	checkBankStatement(t, loaded)

	f.upload(t, f.actor, "collections", file, http.StatusConflict, "statement_already_loaded", "/file")
	if statements, lines := f.counts(t); statements != 1 || lines != 2 {
		t.Fatalf("stored after duplicate = %d statements, %d lines", statements, lines)
	}
}

func checkBankStatement(t *testing.T, loaded BankStatement) {
	t.Helper()
	if loaded.Reference == "" || loaded.BankAccount != "collections" || loaded.SequenceNo != 1 ||
		loaded.StatementOn != "2026-02-28" || len(loaded.FileSHA256) != 64 ||
		loaded.OpeningBalance != "100.00" || loaded.ClosingBalance != "145.50" ||
		loaded.State != bankStatementLoaded || loaded.Revision != 1 || len(loaded.Lines) != 2 {
		t.Fatalf("loaded statement = %+v", loaded)
	}
	want := []BankStatementLine{
		{LineReference: "1", EntryReference: "E-001", ValueOn: "2026-02-10", Amount: "50.00", ReferenceText: "Receipt from TP-1", State: bankStatementLineUnexplained, Revision: 1},
		{LineReference: "2", EntryReference: "E-002", ValueOn: "2026-02-11", Amount: "-4.50", ReferenceText: "Bank fee", State: bankStatementLineUnexplained, Revision: 1},
	}
	for i, line := range loaded.Lines {
		if !reflect.DeepEqual(line, want[i]) {
			t.Fatalf("line %d = %+v, want %+v", i, line, want[i])
		}
	}
}

func TestBankStatementRefusesTotalMismatchAndDuplicateReference(t *testing.T) {
	t.Parallel()
	f := bankSetup(t)
	unbalanced := statementCSV(1, "2026-02-28", "100.00", "120.00", "E-1,2026-02-10,10.00,Short")
	f.upload(t, f.actor, "collections", unbalanced,
		http.StatusUnprocessableEntity, "statement_total_mismatch", "/closing_balance")
	if statements, lines := f.counts(t); statements != 0 || lines != 0 {
		t.Fatalf("stored after mismatch = %d statements, %d lines", statements, lines)
	}

	duplicate := statementCSV(1, "2026-02-28", "0.00", "20.00",
		"E-1,2026-02-10,10.00,First", "E-1,2026-02-10,10.00,Second")
	f.upload(t, f.actor, "collections", duplicate,
		http.StatusUnprocessableEntity, "duplicate_entry_reference", "/lines")
	if statements, lines := f.counts(t); statements != 0 || lines != 0 {
		t.Fatalf("stored after duplicate = %d statements, %d lines", statements, lines)
	}
}

func TestBankStatementReadAndRefusals(t *testing.T) {
	t.Parallel()
	f := bankSetup(t)
	file := statementCSV(1, "2026-02-28", "100.00", "145.50",
		"E-001,2026-02-10,50.00,Receipt from TP-1",
		"E-002,2026-02-11,-4.50,Bank fee")
	created := f.upload(t, f.actor, "collections", file, http.StatusOK, "", "")
	var loaded BankStatement
	if err := json.Unmarshal([]byte(created), &loaded); err != nil {
		t.Fatal(err)
	}
	read := f.get(t, f.actor, loaded.Reference, http.StatusOK, "")
	var got BankStatement
	if err := json.Unmarshal([]byte(read), &got); err != nil {
		t.Fatal(err)
	}
	checkBankStatement(t, got)
	if got.Reference != loaded.Reference || got.FileSHA256 != loaded.FileSHA256 {
		t.Fatalf("read statement = %+v", got)
	}
	f.get(t, f.actor, "BS-999", http.StatusNotFound, "")

	accountant := f.actor
	accountant.Roles = []auth.Role{"accounting_officer"}
	f.get(t, accountant, loaded.Reference, http.StatusForbidden, "role_missing")
	f.upload(t, accountant, "collections", file, http.StatusForbidden, "role_missing", "")

	unassigned := f.actor
	unassigned.Office = ""
	f.get(t, unassigned, loaded.Reference, http.StatusForbidden, "office_scope")
	f.upload(t, unassigned, "collections", file, http.StatusForbidden, "office_scope", "")

	f.upload(t, f.actor, "absent", file, http.StatusUnprocessableEntity, "bank_account_unknown", "/bank_account")
	f.upload(t, f.actor, "", file, http.StatusUnprocessableEntity, "invalid", "/bank_account")
	f.upload(t, f.actor, "collections", nil, http.StatusUnprocessableEntity, "file_malformed", "/file")
	f.upload(t, f.actor, "collections", []byte("not a csv"), http.StatusUnprocessableEntity, "file_malformed", "/file")
}

func TestBankStatementMethodAndUnavailable(t *testing.T) {
	t.Parallel()
	f := bankSetup(t)
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "method"), f.actor)
	for _, tc := range []struct{ method, path, allow string }{
		{http.MethodGet, BankStatementsPath, http.MethodPost},
		{http.MethodPost, BankStatementsPath + "/BS-1", http.MethodGet},
	} {
		req := httptest.NewRequestWithContext(ctx, tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != tc.allow {
			t.Fatalf("%s %s = %d, allow %q", tc.method, tc.path, rec.Code, rec.Header().Get("Allow"))
		}
	}
	empty := bankFixture{handler: NewBankStatementHandler(nil, &countrypack.Pack{}, nil), actor: f.actor}
	empty.get(t, f.actor, "BS-1", http.StatusServiceUnavailable, "")
	empty.upload(t, f.actor, "collections", []byte("x"), http.StatusServiceUnavailable, "", "")

	for _, req := range []*http.Request{
		httptest.NewRequestWithContext(t.Context(), http.MethodPost, BankStatementsPath, strings.NewReader("{}")),
		httptest.NewRequestWithContext(t.Context(), http.MethodGet, BankStatementsPath+"/BS-1", nil),
	} {
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		assertBankResponse(t, rec, http.StatusUnauthorized, "", "")
	}

	nonMultipart := httptest.NewRequestWithContext(ctx, http.MethodPost, BankStatementsPath, strings.NewReader("{}"))
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, nonMultipart)
	assertBankResponse(t, rec, http.StatusBadRequest, "", "")
}

func TestBankStatementRefusesOversizedUpload(t *testing.T) {
	t.Parallel()
	f := bankSetup(t).limited(1024)
	large := bytes.Repeat([]byte("a"), 1025)
	f.upload(t, f.actor, "collections", large, http.StatusRequestEntityTooLarge, "", "")
}

func largeStatementCSV(sequence, opening, closing, entries int) []byte {
	var file strings.Builder
	fmt.Fprintf(&file, "sequence_no,statement_on,opening_balance,closing_balance\n%d,2026-02-28,%d.00,%d.00\n",
		sequence, opening, closing)
	file.WriteString("entry_reference,value_on,amount,reference_text\n")
	padding := strings.Repeat("x", 1240)
	for i := 1; i <= entries; i++ {
		fmt.Fprintf(&file, "E-%06d,2026-02-10,10.00,%s\n", i, padding)
	}
	return []byte(file.String())
}

func TestBankStatementLargeUploads(t *testing.T) {
	t.Parallel()
	f := bankSetup(t)
	balanced := largeStatementCSV(1, 0, 12000, 1200)
	if len(balanced) <= api.MaxRequestBytes {
		t.Fatalf("balanced file = %d bytes, want above the old 1 MiB limit", len(balanced))
	}
	loaded := decodeBankStatement(t, f.upload(t, f.actor, "collections", balanced, http.StatusOK, "", ""))
	if len(loaded.Lines) != 1200 {
		t.Fatalf("loaded lines = %d, want 1200", len(loaded.Lines))
	}
	if statements, lines := f.counts(t); statements != 1 || lines != 1200 {
		t.Fatalf("stored after large load = %d statements, %d lines", statements, lines)
	}
	limited := f.limited(2 << 20)
	oversized := bytes.Repeat([]byte("a"), (2<<20)+1)
	limited.upload(t, f.actor, "collections", oversized, http.StatusRequestEntityTooLarge, "", "")
	if statements, lines := f.counts(t); statements != 1 || lines != 1200 {
		t.Fatalf("stored after oversized load = %d statements, %d lines", statements, lines)
	}
	unbalanced := largeStatementCSV(2, 12000, 23990, 1200)
	f.upload(t, f.actor, "collections", unbalanced,
		http.StatusUnprocessableEntity, "statement_total_mismatch", "/closing_balance")
	if statements, lines := f.counts(t); statements != 1 || lines != 1200 {
		t.Fatalf("stored after unbalanced large load = %d statements, %d lines", statements, lines)
	}
}

func TestBankStatementConflictMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		err       error
		reason    string
		pointer   string
		conflict  bool
		unchanged bool
	}{
		{name: "file", err: &pgconn.PgError{Code: "23505", ConstraintName: "bank_statement_account_file"},
			reason: "statement_already_loaded", pointer: "/file", conflict: true},
		{name: "sequence", err: &pgconn.PgError{Code: "23505", ConstraintName: "bank_statement_account_sequence"},
			reason: "sequence_gap", pointer: "/sequence_no"},
		{name: "entry", err: &pgconn.PgError{Code: "23505", ConstraintName: "bank_statement_line_entry_key"},
			reason: "duplicate_entry_reference", pointer: "/lines"},
		{name: "other", err: &pgconn.PgError{Code: "23505", ConstraintName: "other"}, unchanged: true},
		{name: "non-unique", err: &pgconn.PgError{Code: "23514"}, unchanged: true},
		{name: "plain", err: errors.New("plain"), unchanged: true},
	}
	for _, tc := range cases {
		got := bankStatementConflict(tc.err)
		if tc.unchanged {
			if !errors.Is(got, tc.err) {
				t.Fatalf("%s changed error to %v", tc.name, got)
			}
			continue
		}
		if tc.conflict {
			var conflict domain.ConflictError
			if !errors.As(got, &conflict) || conflict.Conflict().Reason != domain.Code(tc.reason) ||
				conflict.Conflict().Pointer != tc.pointer {
				t.Fatalf("%s conflict = %v", tc.name, got)
			}
			continue
		}
		issues, ok := errors.AsType[requestIssues](got)
		if !ok || len(issues) != 1 || issues[0].Reason != tc.reason || issues[0].Pointer != tc.pointer {
			t.Fatalf("%s issue = %v", tc.name, got)
		}
	}
}

func TestBankStatementUploadHelpers(t *testing.T) {
	t.Parallel()
	if !errors.Is(bankUploadReadError(&http.MaxBytesError{}), api.ErrBodyTooLarge) {
		t.Fatal("max bytes error was not too large")
	}
	if !errors.Is(bankUploadReadError(errors.New("read")), domain.ErrBadRequest) {
		t.Fatal("read error was not bad request")
	}
	if got := statementFileIssue(errors.New("plain")); got == nil || got.Error() != "plain" {
		t.Fatalf("plain file issue = %v", got)
	}
}

func twoFileUploadBody(t *testing.T, first, second []byte) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("bank_account", "collections"); err != nil {
		t.Fatal(err)
	}
	for _, content := range [][]byte{first, second} {
		part, err := writer.CreateFormFile("file", "statement.csv")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, writer.FormDataContentType()
}

func TestBankStatementUploadReadsFirstFileAndDrainsRepeatedFile(t *testing.T) {
	t.Parallel()
	body, contentType := twoFileUploadBody(t, []byte("first"), []byte("second"))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, BankStatementsPath, body)
	req.Header.Set("Content-Type", contentType)
	upload, err := readBankStatementUpload(httptest.NewRecorder(), req, 1024)
	defer upload.cleanup()
	if err != nil || upload.bankAccount != "collections" || !upload.hasFile || upload.contentPath == "" {
		t.Fatalf("upload = %+v, %v", upload, err)
	}
	data, readErr := os.ReadFile(upload.contentPath)
	if readErr != nil || string(data) != "first" {
		t.Fatalf("stored upload content = %q, %v; want first", data, readErr)
	}
	large, largeType := twoFileUploadBody(t, []byte("first"), bytes.Repeat([]byte("x"), 1025))
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, BankStatementsPath, large)
	req.Header.Set("Content-Type", largeType)
	if _, err := readBankStatementUpload(httptest.NewRecorder(), req, 1024); !errors.Is(err, api.ErrBodyTooLarge) {
		t.Fatalf("repeated oversized file = %v, want %v", err, api.ErrBodyTooLarge)
	}
}

func TestBankStatementLoadPublishesOneLoadedEvent(t *testing.T) {
	t.Parallel()
	f := bankSetup(t)
	file := statementCSV(1, "2026-02-28", "0.00", "30.00",
		"E-1,2026-02-10,10.00,One",
		"E-2,2026-02-11,10.00,Two",
		"E-3,2026-02-12,10.00,Three")
	loaded := decodeBankStatement(t, f.upload(t, f.actor, "collections", file, http.StatusOK, "", ""))
	var count int
	err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM outbox
		WHERE event_type=$1 AND data->>'statement_reference'=$2`,
		BankStatementLoadedType, loaded.Reference).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("loaded events = %d, %v", count, err)
	}
	var event accountingEvent[BankStatementLoaded]
	if err := f.store.QueryRow(t.Context(), `SELECT envelope FROM outbox WHERE event_type=$1`,
		BankStatementLoadedType).Scan(&event); err != nil {
		t.Fatal(err)
	}
	data := event.Data
	if event.SpecVersion != cloudEventsVersion || event.Source != accountingSource ||
		event.Type != BankStatementLoadedType || event.ID != "bank-statement-loaded:"+loaded.Reference ||
		event.Subject != loaded.Reference || event.Revision != 1 || event.Sequence < 1 ||
		event.Time.IsZero() || data.SchemaID != SchemaBankStatementLoaded || data.SchemaVersion != 1 ||
		data.StatementReference != loaded.Reference || data.BankAccount != "collections" ||
		data.Kind != "statement" || data.LineCount != 3 {
		t.Fatalf("bank_statement_loaded event = %+v", event)
	}
	f.upload(t, f.actor, "collections", file, http.StatusConflict, "statement_already_loaded", "/file")
	err = f.store.QueryRow(t.Context(), `SELECT count(*) FROM outbox WHERE event_type=$1`,
		BankStatementLoadedType).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("loaded events after duplicate = %d, %v", count, err)
	}
}

func TestBankStatementLinesQueryReturnsLinesAfterCursor(t *testing.T) {
	t.Parallel()
	f := bankSetup(t)
	file := []byte("sequence_no,statement_on,opening_balance,closing_balance\n" +
		"1,2026-02-28,0.00,30.00\n" +
		"entry_reference,value_on,amount,reference_text,reference\n" +
		"E-1,2026-02-10,10.00,One,\n" +
		"E-2,2026-02-11,10.00,Two,\n" +
		"E-3,2026-02-12,10.00,Three,RF-EXAMPLE-3\n")
	loaded := decodeBankStatement(t, f.upload(t, f.actor, "collections", file, http.StatusOK, "", ""))
	q := BankStatementLinesQuery{Store: f.store, Pack: f.pack}
	all, err := q.BankStatementLines(t.Context(), " collections ", 0)
	if err != nil || !reflect.DeepEqual(all, loaded.Lines) {
		t.Fatalf("all lines = %+v, want %+v, %v", all, loaded.Lines, err)
	}
	secondID, err := strconv.ParseInt(loaded.Lines[1].LineReference, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	after, err := q.BankStatementLines(t.Context(), "collections", secondID)
	if err != nil || len(after) != 1 || !reflect.DeepEqual(after[0], loaded.Lines[2]) ||
		after[0].CreditorReference != "RF-EXAMPLE-3" {
		t.Fatalf("lines after %d = %+v, want only %+v, %v", secondID, after, loaded.Lines[2], err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.BankStatementLines(cancelled, "collections", 0); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled lines query = %v", err)
	}
}

func TestBankStatementLinesQueryRejectsInvalidInputAndUnknownBank(t *testing.T) {
	t.Parallel()
	fixtures := acctest.New(t)
	validBank := "collections"
	if _, err := (BankStatementLinesQuery{Pack: fixtures.Pack}).
		BankStatementLines(t.Context(), validBank, 0); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("missing store = %v", err)
	}
	if _, err := (BankStatementLinesQuery{Store: &Store{}, Pack: fixtures.Pack}).
		BankStatementLines(t.Context(), " ", 0); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("blank bank account = %v", err)
	}
	if _, err := (BankStatementLinesQuery{Store: &Store{}, Pack: fixtures.Pack}).
		BankStatementLines(t.Context(), validBank, -1); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("negative cursor = %v", err)
	}
	if _, err := (BankStatementLinesQuery{Store: &Store{}, Pack: fixtures.Pack}).
		BankStatementLines(t.Context(), "unknown", 0); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown bank account = %v", err)
	}
}
