package accounting

import (
	"bytes"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestBankStatementMt940MatchesCamt053Lines(t *testing.T) {
	t.Parallel()
	camt := bankSetup(t).withCollectionFormat(t, "camt053")
	mt940 := bankSetup(t).withCollectionFormat(t, "mt940")
	camtLoaded := decodeBankStatement(t, camt.upload(t, camt.actor, "collections",
		camtFixture(t, "republic_of_example_statement_1.xml"), http.StatusOK, "", ""))
	mt940Loaded := decodeBankStatement(t, mt940.upload(t, mt940.actor, "collections",
		mt940Fixture(t, "republic_of_example_statement_1.mt940"), http.StatusOK, "", ""))
	if mt940Loaded.SequenceNo != camtLoaded.SequenceNo ||
		mt940Loaded.StatementOn != camtLoaded.StatementOn ||
		mt940Loaded.OpeningBalance != camtLoaded.OpeningBalance ||
		mt940Loaded.ClosingBalance != camtLoaded.ClosingBalance {
		t.Fatalf("mt940 statement = %+v, camt statement = %+v", mt940Loaded, camtLoaded)
	}
	if !reflect.DeepEqual(mt940Loaded.Lines, camtLoaded.Lines) {
		t.Fatalf("mt940 lines = %+v, camt lines = %+v", mt940Loaded.Lines, camtLoaded.Lines)
	}
}

func TestBankStatementMt940RefusesUnbalancedClosing(t *testing.T) {
	t.Parallel()
	f := bankSetup(t).withCollectionFormat(t, "mt940")
	unbalanced := bytes.Replace(mt940Fixture(t, "republic_of_example_statement_1.mt940"),
		[]byte("EXA2050,00"), []byte("EXA2051,00"), 1)
	f.upload(t, f.actor, "collections", unbalanced,
		http.StatusUnprocessableEntity, "statement_total_mismatch", "/closing_balance")
	if statements, lines := f.counts(t); statements != 0 || lines != 0 {
		t.Fatalf("stored after unbalanced MT940 = %d statements, %d lines", statements, lines)
	}
}

func TestBankStatementRefusesFormatMismatchAndAcceptsMt940(t *testing.T) {
	t.Parallel()
	f := bankSetup(t)
	csv := statementCSV(1, "2026-02-28", "0.00", "10.00", "E-1,2026-02-10,10.00,Receipt")
	body := f.upload(t, f.actor, "refunds", csv,
		http.StatusUnprocessableEntity, "file_format_unknown", "/file")
	detail := bankProblemDetail(t, body)
	if !strings.Contains(detail, "mt940") || !strings.Contains(detail, "csv") {
		t.Fatalf("format mismatch detail = %q", detail)
	}
	if statements, lines := f.counts(t); statements != 0 || lines != 0 {
		t.Fatalf("stored after format refusal = %d statements, %d lines", statements, lines)
	}
	file := mt940Fixture(t, "republic_of_example_statement_1.mt940")
	loaded := decodeBankStatement(t, f.upload(t, f.actor, "refunds", file, http.StatusOK, "", ""))
	if loaded.Kind != "statement" || loaded.BankAccount != "refunds" || len(loaded.Lines) != 2 {
		t.Fatalf("loaded MT940 = %+v", loaded)
	}
	f.upload(t, f.actor, "refunds", file, http.StatusConflict, "statement_already_loaded", "/file")
	next := bytes.Replace(file, []byte(":28C:1/1"), []byte(":28C:3/1"), 1)
	f.upload(t, f.actor, "refunds", next,
		http.StatusUnprocessableEntity, "sequence_gap", "/sequence_no")
	if statements, lines := f.counts(t); statements != 1 || lines != 2 {
		t.Fatalf("stored after guards = %d statements, %d lines", statements, lines)
	}
}
