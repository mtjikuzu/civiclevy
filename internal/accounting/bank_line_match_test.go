package accounting

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const reconciliationLocked = string(domain.ReasonReconciliationLocked)

func matchLinePath(line string) string {
	return "/api/v1/bank-statement-lines/" + line + "/match"
}

func explanationPath(line string) string {
	return "/api/v1/bank-statement-lines/" + line + "/explanation"
}

type lineCase struct {
	principal          auth.Principal
	key                string
	method, path, body string
	status             int
	reason, pointer    string
}

func runLine(t *testing.T, handler http.Handler, c lineCase) string {
	t.Helper()
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "bank-line-match"), c.principal)
	req := httptest.NewRequestWithContext(ctx, c.method, c.path, strings.NewReader(c.body))
	if c.key != "" {
		req.Header.Set("Idempotency-Key", c.key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return assertBankResponse(t, rec, c.status, c.reason, c.pointer)
}

func postLine(p auth.Principal, path, body string, status int, reason, pointer string) lineCase {
	return lineCase{principal: p, method: http.MethodPost, path: path, body: body,
		status: status, reason: reason, pointer: pointer}
}

func deleteLine(p auth.Principal, path string, status int, reason string) lineCase {
	return lineCase{principal: p, method: http.MethodDelete, path: path,
		status: status, reason: reason}
}

func (c lineCase) withKey(key string) lineCase {
	c.key = key
	return c
}

func manualMatchSetup(t *testing.T, valueOn string, receipts ...string) (matchingFixture, string, string) {
	t.Helper()
	m := matchingSetup(t)
	treasury := checker(matchTreasuryID, treasuryRole)
	for i, amount := range receipts {
		postMatchVoucher(t, m.requestFixture, receiptDraftBody(amount), fmt.Sprintf("26RV%06d", i+1))
	}
	const statementAmount = "900.00"
	file := statementCSV(1, matchStatementOn, "0.00", statementAmount,
		statementLineCSV(matchEntryRef, valueOn, statementAmount, ""))
	created := m.bank().upload(t, treasury, matchBank, file, http.StatusOK, "", "")
	statement := decodeBankStatement(t, created)
	return m, statement.Reference, matchEntryRef
}

func cashRefByAmount(t *testing.T, lines []cashLine, amount string) string {
	t.Helper()
	for _, line := range lines {
		if line.Amount == amount {
			return line.Reference
		}
	}
	t.Fatalf("no cash line of %s in %+v", amount, lines)
	return ""
}

func readStatementLine(t *testing.T, m matchingFixture, treasury auth.Principal, statementRef string) BankStatementLine {
	t.Helper()
	listed := m.bank().get(t, treasury, statementRef, http.StatusOK, "")
	statement := decodeBankStatement(t, listed)
	if len(statement.Lines) != 1 {
		t.Fatalf("statement lines = %+v", statement.Lines)
	}
	return statement.Lines[0]
}

func receiptRowCount(t *testing.T, m matchingFixture) int {
	t.Helper()
	var count int
	if err := m.service.store.QueryRow(t.Context(), `SELECT count(*) FROM receipt`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestManualMatchSumsCashLinesToStatementLine(t *testing.T) {
	t.Parallel()
	m, statementRef, entry := manualMatchSetup(t, matchValueDate, "400.00", "490.00", "500.00")
	treasury := checker(matchTreasuryID, treasuryRole)
	m.useChart()
	lines := matchLines(t, m)
	ref400, ref490, ref500 := cashRefByAmount(t, lines, "400.00"),
		cashRefByAmount(t, lines, "490.00"), cashRefByAmount(t, lines, "500.00")
	stmtID := statementLineID(t, m.service.store, entry)
	path := matchLinePath(strconv.FormatInt(stmtID, 10))

	mismatch := fmt.Sprintf(`{"ledger_lines":[%q,%q]}`, ref400, ref490)
	runLine(t, m.statements, postLine(treasury, path, mismatch,
		http.StatusUnprocessableEntity, matchAmountMismatch, ledgerLinesField))
	if matches := readBankMatches(t, m.service.store); len(matches) != 0 {
		t.Fatalf("mismatch matched lines = %+v", matches)
	}

	body := fmt.Sprintf(`{"ledger_lines":[%q,%q]}`, ref400, ref500)
	matched := runLine(t, m.statements, postLine(treasury, path, body, http.StatusOK, "", "").withKey("manual-match"))
	if runLine(t, m.statements, postLine(treasury, path, body, http.StatusOK, "", "").withKey("manual-match")) != matched {
		t.Fatal("idempotent replay returned different work")
	}
	runLine(t, m.statements, postLine(treasury, path, mismatch,
		http.StatusConflict, "idempotency_key_conflict", "").withKey("manual-match"))

	var got BankStatementLine
	if err := json.Unmarshal([]byte(matched), &got); err != nil {
		t.Fatal(err)
	}
	wantRefs := []string{ref400, ref500}
	if got.State != bankStatementLineMatched || got.LineReference != strconv.FormatInt(stmtID, 10) ||
		!reflect.DeepEqual(got.LedgerLines, wantRefs) {
		t.Fatalf("matched line = %+v, want ledger lines %v", got, wantRefs)
	}
	matches := readBankMatches(t, m.service.store)
	if len(matches) != 2 {
		t.Fatalf("matches = %+v, want two", matches)
	}
	for _, match := range matches {
		if match.statementLineID != stmtID || match.method != bankMatchManual ||
			match.actor != matchTreasuryID {
			t.Fatalf("match = %+v", match)
		}
	}
	read := readStatementLine(t, m, treasury, statementRef)
	if read.State != bankStatementLineMatched || !reflect.DeepEqual(read.LedgerLines, wantRefs) {
		t.Fatalf("read matched line = %+v", read)
	}
	if receiptRowCount(t, m) != 0 {
		t.Fatal("matching created a receipt")
	}
}

func TestManualMatchRefusesMatchedLinesAndLocks(t *testing.T) {
	t.Parallel()
	m, statementRef, entry := manualMatchSetup(t, matchValueDate, "400.00", "500.00")
	treasury := checker(matchTreasuryID, treasuryRole)
	m.useChart()
	lines := matchLines(t, m)
	ref400, ref500 := cashRefByAmount(t, lines, "400.00"), cashRefByAmount(t, lines, "500.00")
	stmtOne := statementLineID(t, m.service.store, entry)
	pathOne := matchLinePath(strconv.FormatInt(stmtOne, 10))
	body := fmt.Sprintf(`{"ledger_lines":[%q,%q]}`, ref400, ref500)
	runLine(t, m.statements, postLine(treasury, pathOne, body, http.StatusOK, "", ""))
	runLine(t, m.statements, postLine(treasury, pathOne, body,
		http.StatusConflict, lineAlreadyMatched, statementLineField))

	second := statementCSV(2, matchStatementOn, "900.00", "1300.00",
		statementLineCSV(matchEntryTwo, matchValueDate, "400.00", ""))
	m.bank().upload(t, treasury, matchBank, second, http.StatusOK, "", "")
	stmtTwo := statementLineID(t, m.service.store, matchEntryTwo)
	pathTwo := matchLinePath(strconv.FormatInt(stmtTwo, 10))
	runLine(t, m.statements, postLine(treasury, pathTwo,
		fmt.Sprintf(`{"ledger_lines":[%q]}`, ref400),
		http.StatusConflict, lineAlreadyMatched, ledgerLinesField))

	addBankReconciliationRequest(t, m.requestFixture, matchBank, "2026-02-01", "2026-12-31", completedState)
	runLine(t, m.statements, deleteLine(treasury, pathOne, http.StatusConflict, reconciliationLocked))
	runLine(t, m.statements, postLine(treasury, pathTwo,
		fmt.Sprintf(`{"ledger_lines":[%q]}`, ref500),
		http.StatusConflict, reconciliationLocked, ""))
	runLine(t, m.statements, postLine(treasury, explanationPath(strconv.FormatInt(stmtTwo, 10)),
		`{"reason":"Bank charge awaiting its voucher"}`,
		http.StatusConflict, reconciliationLocked, ""))
	read := readStatementLine(t, m, treasury, statementRef)
	if read.State != bankStatementLineMatched || len(read.LedgerLines) != 2 {
		t.Fatalf("locked match changed: %+v", read)
	}
}

func TestRemoveManualMatchAllowsRematch(t *testing.T) {
	t.Parallel()
	m, statementRef, entry := manualMatchSetup(t, matchValueDate, "400.00", "500.00")
	treasury := checker(matchTreasuryID, treasuryRole)
	m.useChart()
	lines := matchLines(t, m)
	ref400, ref500 := cashRefByAmount(t, lines, "400.00"), cashRefByAmount(t, lines, "500.00")
	stmtID := statementLineID(t, m.service.store, entry)
	path := matchLinePath(strconv.FormatInt(stmtID, 10))
	body := fmt.Sprintf(`{"ledger_lines":[%q,%q]}`, ref400, ref500)
	runLine(t, m.statements, postLine(treasury, path, body, http.StatusOK, "", ""))

	removed := runLine(t, m.statements, deleteLine(treasury, path, http.StatusOK, ""))
	var got BankStatementLine
	if err := json.Unmarshal([]byte(removed), &got); err != nil {
		t.Fatal(err)
	}
	if got.State != bankStatementLineUnexplained || len(got.LedgerLines) != 0 {
		t.Fatalf("removed match line = %+v", got)
	}
	if matches := readBankMatches(t, m.service.store); len(matches) != 2 {
		t.Fatalf("match history = %+v, want two rows", matches)
	}
	var removals int
	if err := m.service.store.QueryRow(t.Context(),
		`SELECT count(*) FROM bank_match_removal`).Scan(&removals); err != nil || removals != 2 {
		t.Fatalf("removals = %d, %v", removals, err)
	}
	if read := readStatementLine(t, m, treasury, statementRef); read.State != bankStatementLineUnexplained ||
		len(read.LedgerLines) != 0 {
		t.Fatalf("read removed line = %+v", read)
	}

	addBankReconciliationRequest(t, m.requestFixture, matchBank, "2026-02-01", "2026-11-30", pendingState)
	runLine(t, m.statements, deleteLine(treasury, path, http.StatusOK, ""))
	matched := runLine(t, m.statements, postLine(treasury, path, body, http.StatusOK, "", ""))
	if err := json.Unmarshal([]byte(matched), &got); err != nil ||
		got.State != bankStatementLineMatched || len(got.LedgerLines) != 2 {
		t.Fatalf("rematched line = %s, %v", matched, err)
	}
	var live int
	if err := m.service.store.QueryRow(t.Context(), `SELECT count(*) FROM bank_match m
		WHERE NOT EXISTS (SELECT 1 FROM bank_match_removal r WHERE r.match_id = m.id)`).Scan(&live); err != nil ||
		live != 2 {
		t.Fatalf("live matches = %d, %v", live, err)
	}
	if _, err := m.service.store.Exec(t.Context(),
		`UPDATE bank_match_removal SET actor = 'other'`); err == nil {
		t.Fatal("bank match removal update accepted")
	}
	if _, err := m.service.store.Exec(t.Context(), `DELETE FROM bank_match_removal`); err == nil {
		t.Fatal("bank match removal delete accepted")
	}
	ledgerID := ledgerLineID(t, ref400)
	_, err := m.service.store.Exec(t.Context(), `INSERT INTO bank_match
		(statement_line_id, ledger_line_id, method, actor) VALUES ($1, $2, $3, $4)`,
		stmtID, ledgerID, bankMatchManual, matchTreasuryID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "bank_match_ledger_line_live" {
		t.Fatalf("duplicate live match error = %v", err)
	}
}

func TestExplainDifferenceAndUnexplainedLine(t *testing.T) {
	t.Parallel()
	m, statementRef, entry := manualMatchSetup(t, matchFarDate)
	treasury := checker(matchTreasuryID, treasuryRole)
	stmtID := statementLineID(t, m.service.store, entry)
	if read := readStatementLine(t, m, treasury, statementRef); read.State != bankStatementLineUnexplained ||
		len(read.LedgerLines) != 0 || read.ExplainedReason != "" {
		t.Fatalf("left line = %+v", read)
	}
	if matches := readBankMatches(t, m.service.store); len(matches) != 0 {
		t.Fatalf("left line matched = %+v", matches)
	}
	if receiptRowCount(t, m) != 0 {
		t.Fatal("left bank line created a receipt")
	}

	explainPath := explanationPath(strconv.FormatInt(stmtID, 10))
	body := `{"reason":"  Bank charge awaiting its voucher  "}`
	explained := runLine(t, m.statements, postLine(treasury, explainPath, body, http.StatusOK, "", ""))
	var got BankStatementLine
	if err := json.Unmarshal([]byte(explained), &got); err != nil {
		t.Fatal(err)
	}
	if got.State != bankStatementLineExplained || got.ExplainedReason != "Bank charge awaiting its voucher" ||
		got.Revision != 2 {
		t.Fatalf("explained line = %+v", got)
	}
	if read := readStatementLine(t, m, treasury, statementRef); read.State != bankStatementLineExplained ||
		read.ExplainedReason != "Bank charge awaiting its voucher" {
		t.Fatalf("read explained line = %+v", read)
	}
	for _, invalid := range []string{`{}`, `{"reason":"   "}`} {
		runLine(t, m.statements, postLine(treasury, explainPath, invalid,
			http.StatusUnprocessableEntity, string(domain.CodeInvalid), explanationReasonField))
	}

	postMatchVoucher(t, m.requestFixture, receiptDraftBody("900.00"), matchReceiptOne)
	m.useChart()
	cash := matchLines(t, m)
	ref := cashRefByAmount(t, cash, "900.00")
	matched := runLine(t, m.statements, postLine(treasury, matchLinePath(strconv.FormatInt(stmtID, 10)),
		fmt.Sprintf(`{"ledger_lines":[%q]}`, ref), http.StatusOK, "", ""))
	got = BankStatementLine{}
	if err := json.Unmarshal([]byte(matched), &got); err != nil ||
		got.State != bankStatementLineMatched || got.ExplainedReason != "" ||
		!reflect.DeepEqual(got.LedgerLines, []string{ref}) {
		t.Fatalf("matched explained line = %s, %v", matched, err)
	}
	runLine(t, m.statements, postLine(treasury, explainPath, body,
		http.StatusConflict, lineAlreadyMatched, statementLineField))
}

func TestManualMatchAccessValidationAndNotFound(t *testing.T) {
	t.Parallel()
	m, _, entry := manualMatchSetup(t, matchValueDate, "400.00")
	treasury := checker(matchTreasuryID, treasuryRole)
	m.useChart()
	cash := matchLines(t, m)
	ref := cashRefByAmount(t, cash, "400.00")
	stmtID := statementLineID(t, m.service.store, entry)
	path := matchLinePath(strconv.FormatInt(stmtID, 10))
	explainPath := explanationPath(strconv.FormatInt(stmtID, 10))
	good := fmt.Sprintf(`{"ledger_lines":[%q]}`, ref)
	const reasonBody = `{"reason":"Bank charge awaiting its voucher"}`

	runLine(t, m.statements, postLine(auth.Principal{}, path, good, http.StatusUnauthorized, "", ""))
	runLine(t, m.statements, deleteLine(auth.Principal{}, path, http.StatusUnauthorized, ""))
	runLine(t, m.statements, postLine(auth.Principal{}, explainPath, reasonBody, http.StatusUnauthorized, "", ""))
	runLine(t, m.statements, postLine(checker("officer-a", officer), path, good,
		http.StatusForbidden, string(domain.ReasonRoleMissing), ""))
	runLine(t, m.statements, postLine(checker("applicant", auth.RoleApplicant), explainPath, reasonBody,
		http.StatusForbidden, string(domain.ReasonRoleMissing), ""))
	unassigned := treasury
	unassigned.Office = ""
	unassigned.Offices = nil
	runLine(t, m.statements, postLine(unassigned, path, good,
		http.StatusForbidden, string(domain.ReasonOfficeScope), ""))
	runLine(t, m.statements, deleteLine(unassigned, path,
		http.StatusForbidden, string(domain.ReasonOfficeScope)))
	runLine(t, m.statements, postLine(unassigned, explainPath, reasonBody,
		http.StatusForbidden, string(domain.ReasonOfficeScope), ""))

	runLine(t, m.statements, lineCase{principal: treasury, method: http.MethodGet, path: path,
		status: http.StatusMethodNotAllowed})
	runLine(t, m.statements, lineCase{principal: treasury, method: http.MethodGet, path: explainPath,
		status: http.StatusMethodNotAllowed})
	runLine(t, m.statements, lineCase{principal: treasury, method: http.MethodPut, path: explainPath,
		body: reasonBody, status: http.StatusMethodNotAllowed})

	for _, bad := range []string{"999999", "abc", "0"} {
		runLine(t, m.statements, postLine(treasury, matchLinePath(bad), good, http.StatusNotFound, "", ""))
		runLine(t, m.statements, deleteLine(treasury, matchLinePath(bad), http.StatusNotFound, ""))
		runLine(t, m.statements, postLine(treasury, explanationPath(bad), reasonBody, http.StatusNotFound, "", ""))
	}
	for _, malformed := range []string{"not json", `{"ledger_lines":["1"],"extra":1}`} {
		runLine(t, m.statements, postLine(treasury, path, malformed, http.StatusBadRequest, "", ""))
	}
	for _, malformed := range []string{"not json", `{"reason":"x","extra":1}`} {
		runLine(t, m.statements, postLine(treasury, explainPath, malformed, http.StatusBadRequest, "", ""))
	}
	var revenue string
	if err := m.service.store.QueryRow(t.Context(),
		`SELECT id::text FROM ledger_line WHERE ledger_account='4100' LIMIT 1`).Scan(&revenue); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		`{}`, `{"ledger_lines":[]}`, `{"ledger_lines":[""]}`, `{"ledger_lines":["0"]}`,
		`{"ledger_lines":["abc"]}`, fmt.Sprintf(`{"ledger_lines":[%q,%q]}`, ref, ref),
		`{"ledger_lines":["999999"]}`, fmt.Sprintf(`{"ledger_lines":[%q]}`, revenue),
	} {
		runLine(t, m.statements, postLine(treasury, path, invalid,
			http.StatusUnprocessableEntity, string(domain.CodeInvalid), ledgerLinesField))
	}

	empty := NewBankStatementHandler(nil, &countrypack.Pack{}, nil)
	runLine(t, empty, postLine(treasury, path, good, http.StatusServiceUnavailable, "", ""))
	runLine(t, empty, deleteLine(treasury, path, http.StatusServiceUnavailable, ""))
	runLine(t, empty, postLine(treasury, explainPath, reasonBody, http.StatusServiceUnavailable, "", ""))
}

func TestBankMatchConflictMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		err      error
		conflict bool
	}{
		{name: "live match", err: &pgconn.PgError{Code: "23505", ConstraintName: "bank_match_ledger_line_live"}, conflict: true},
		{name: "other constraint", err: &pgconn.PgError{Code: "23505", ConstraintName: "other"}},
		{name: "other code", err: &pgconn.PgError{Code: "23514", ConstraintName: "bank_match_ledger_line_live"}},
		{name: "plain", err: errors.New("plain")},
	}
	for _, tc := range cases {
		got := bankMatchConflict(tc.err)
		if tc.conflict {
			var conflict domain.ConflictError
			if !errors.As(got, &conflict) || conflict.Conflict().Reason != lineAlreadyMatched ||
				conflict.Conflict().Pointer != ledgerLinesField {
				t.Fatalf("%s conflict = %v", tc.name, got)
			}
			continue
		}
		if !errors.Is(got, tc.err) {
			t.Fatalf("%s changed error to %v", tc.name, got)
		}
	}
}
