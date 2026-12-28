package bankfile

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

const validCSV = "sequence_no,statement_on,opening_balance,closing_balance\n" +
	"12,2026-02-28,100.00,145.50\n" +
	"entry_reference,value_on,amount,reference_text\n" +
	"E-001,2026-02-10,50.00,Receipt from TP-1\n" +
	"E-002,2026-02-11,-4.50,Bank fee\n"

func TestParseCSVStatement(t *testing.T) {
	t.Parallel()
	got, err := ParseCSV([]byte("\xef\xbb\xbf"+validCSV), 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.SequenceNo != 12 || got.StatementOn != "2026-02-28" ||
		got.OpeningBalance != 10000 || got.ClosingBalance != 14550 || len(got.Lines) != 2 {
		t.Fatalf("statement = %+v", got)
	}
	want := []Line{
		{EntryReference: "E-001", ValueOn: "2026-02-10", Amount: 5000, ReferenceText: "Receipt from TP-1"},
		{EntryReference: "E-002", ValueOn: "2026-02-11", Amount: -450, ReferenceText: "Bank fee"},
	}
	for i, line := range got.Lines {
		if line != want[i] {
			t.Fatalf("line %d = %+v, want %+v", i, line, want[i])
		}
	}
}

func TestParseCSVCarriesStructuredReferenceColumn(t *testing.T) {
	t.Parallel()
	file := "sequence_no,statement_on,opening_balance,closing_balance\n" +
		"1,2026-02-28,0.00,50.00\n" +
		"entry_reference,value_on,amount,reference_text,reference\n" +
		"E-001,2026-02-10,50.00,Receipt from TP-1,RF18539007547034\n"
	got, err := ParseCSV([]byte(file), 2)
	if err != nil {
		t.Fatal(err)
	}
	want := Line{
		EntryReference: "E-001", ValueOn: "2026-02-10", Amount: 5000,
		ReferenceText: "Receipt from TP-1", CreditorReference: "RF18539007547034",
	}
	if len(got.Lines) != 1 || got.Lines[0] != want {
		t.Fatalf("lines = %+v, want [%+v]", got.Lines, want)
	}
}

func TestParseCSVAllowsEmptyStatementAndScaleZero(t *testing.T) {
	t.Parallel()
	empty := "sequence_no,statement_on,opening_balance,closing_balance\r\n" +
		"1,2026-03-01,0,0\r\n" +
		"entry_reference,value_on,amount,reference_text\r\n"
	got, err := ParseCSV([]byte(empty), 0)
	if err != nil || got.SequenceNo != 1 || got.Lines == nil || len(got.Lines) != 0 {
		t.Fatalf("statement = %+v, %v", got, err)
	}
}

func TestParseCSVRefusesMalformedFiles(t *testing.T) {
	t.Parallel()
	header := "sequence_no,statement_on,opening_balance,closing_balance\n"
	lineHeader := "entry_reference,value_on,amount,reference_text\n"
	row := "1,2026-02-28,100.00,100.00\n"
	cases := map[string]struct {
		file    string
		pointer string
	}{
		"unreadable":       {"\"unterminated", "/file"},
		"too short":        {header + row, "/file"},
		"statement header": {"wrong,statement_on,opening_balance,closing_balance\n" + row + lineHeader, "/file"},
		"line header":      {header + row + "wrong,value_on,amount,reference_text\n", "/file"},
		"wrong width":      {header + "1,2026-02-28,100.00\n" + lineHeader, "/file"},
		"line row width":   {header + row + "entry_reference,value_on,amount,reference_text,reference\nE-1,2026-02-10,0.00,text\n", "/file"},
		"sequence":         {header + "x,2026-02-28,100.00,100.00\n" + lineHeader, "/sequence_no"},
		"zero sequence":    {header + "0,2026-02-28,100.00,100.00\n" + lineHeader, "/sequence_no"},
		"statement date":   {header + "1,2026-02-30,100.00,100.00\n" + lineHeader, "/statement_on"},
		"opening money":    {header + "1,2026-02-28,100.001,100.00\n" + lineHeader, "/opening_balance"},
		"closing money":    {header + "1,2026-02-28,100.00,+1.00\n" + lineHeader, "/closing_balance"},
		"blank reference":  {header + row + lineHeader + ",2026-02-10,0.00,text\n", "/lines"},
		"line date":        {header + row + lineHeader + "E-1,2026-02-30,0.00,text\n", "/lines"},
		"line amount":      {header + row + lineHeader + "E-1,2026-02-10,1.000,text\n", "/lines"},
		"line sign":        {header + row + lineHeader + "E-1,2026-02-10,--1.00,text\n", "/lines"},
	}
	for name, tc := range cases {
		_, err := ParseCSV([]byte(tc.file), 2)
		assertIssue(t, name, err, tc.pointer, ReasonFileMalformed)
	}
}

func TestParseCSVRefusesDuplicateAndUnbalancedLines(t *testing.T) {
	t.Parallel()
	header := "sequence_no,statement_on,opening_balance,closing_balance\n" +
		"1,2026-02-28,0.00,20.00\n" +
		"entry_reference,value_on,amount,reference_text\n"
	duplicate := header + "E-1,2026-02-10,10.00,one\nE-1,2026-02-10,10.00,two\n"
	_, err := ParseCSV([]byte(duplicate), 2)
	assertIssue(t, "duplicate", err, "/lines", ReasonDuplicateEntryReference)

	unbalanced := header + "E-1,2026-02-10,10.00,one\nE-2,2026-02-10,5.00,two\n"
	_, err = ParseCSV([]byte(unbalanced), 2)
	assertIssue(t, "total", err, "/closing_balance", ReasonStatementTotalMismatch)
}

func TestParseCSVRefusesOverflowingSum(t *testing.T) {
	t.Parallel()
	var file strings.Builder
	file.WriteString("sequence_no,statement_on,opening_balance,closing_balance\n")
	file.WriteString("1,2026-02-28,0.00,0.00\n")
	file.WriteString("entry_reference,value_on,amount,reference_text\n")
	for i := range 1000 {
		file.WriteString("E-" + strconv.Itoa(i) + ",2026-02-10,99999999999999.99,item\n")
	}
	_, err := ParseCSV([]byte(file.String()), 2)
	assertIssue(t, "overflow", err, "/closing_balance", ReasonFileMalformed)
}

func assertIssue(t *testing.T, label string, err error, pointer, reason string) {
	t.Helper()
	var got *Error
	if !errors.As(err, &got) || got.Pointer != pointer || got.Reason != reason || got.Error() != reason || got.Detail == "" {
		t.Fatalf("%s: error = %v, want %s at %s", label, err, reason, pointer)
	}
}
