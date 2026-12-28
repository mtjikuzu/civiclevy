package bankfile

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	mt940TestFile   = "/file"
	mt940TestLines  = "/lines"
	mt940TestClose  = "/closing_balance"
	mt940ScaleTwo   = 2
	mt940ValidStart = ":20:REF-1\n:25:EX00EXAMPLE0000000001\n:28C:1/1\n" +
		":60F:C260101EXA0,00\n"
	mt940ValidEnd = ":62F:C260101EXA10,00\n-\n"
	mt940OneLine  = ":61:260101C10,00NMSCE-1\n:86:Example text\n"
)

func readMT940Fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "mt940", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseMT940GoldenMatchesCamt053Lines(t *testing.T) {
	t.Parallel()
	got, err := ParseMT940(readMT940Fixture(t, "republic_of_example_statement_1.mt940"), mt940ScaleTwo)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindStatement || got.Format != FormatMT940 || got.SequenceNo != 1 ||
		got.StatementOn != "2026-02-28" || got.OpeningBalance != 100000 ||
		got.ClosingBalance != 205000 || len(got.Lines) != 2 {
		t.Fatalf("statement = %+v", got)
	}
	want := []Line{
		{EntryReference: "EXAMPLE-E-001", ValueOn: "2026-02-10", Amount: 120000,
			ReferenceText: "Receipt from Example taxpayer"},
		{EntryReference: "EXAMPLE-E-002", ValueOn: "2026-02-11", Amount: -15000,
			ReferenceText: "Example bank fee"},
	}
	for i, line := range got.Lines {
		if line != want[i] {
			t.Fatalf("line %d = %+v, want %+v", i, line, want[i])
		}
	}
	camt, err := ParseXML(readCamtFixture(t, "republic_of_example_statement_1.xml"), mt940ScaleTwo)
	if err != nil {
		t.Fatal(err)
	}
	if len(camt.Lines) != len(got.Lines) {
		t.Fatalf("camt lines = %d, mt940 lines = %d", len(camt.Lines), len(got.Lines))
	}
	for i := range want {
		if camt.Lines[i] != got.Lines[i] {
			t.Fatalf("line %d differs: camt %+v, mt940 %+v", i, camt.Lines[i], got.Lines[i])
		}
	}
}

func TestParseMT940GoldenMatchesCamt053References(t *testing.T) {
	t.Parallel()
	got, err := ParseMT940(readMT940Fixture(t, "republic_of_example_references_1.mt940"), mt940ScaleTwo)
	if err != nil {
		t.Fatal(err)
	}
	camt, err := ParseXML(readCamtFixture(t, "republic_of_example_references_1.xml"), mt940ScaleTwo)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Lines) != 2 || len(camt.Lines) != 2 {
		t.Fatalf("mt940 lines = %+v, camt lines = %+v", got.Lines, camt.Lines)
	}
	want := []Line{
		{EntryReference: "EXAMPLE-REF-001", ValueOn: "2026-02-10", Amount: 20000,
			ReferenceText: "Receipt for example invoice", CreditorReference: "RF18539007547034"},
		{EntryReference: "EXAMPLE-RET-001", ValueOn: "2026-02-12", Amount: -5000,
			ReferenceText: "Returned example payment", ReturnReasonCode: "AC01",
			OriginalEntryReference: "EXAMPLE-ORIG-ENTRY", OriginalEndToEndReference: "EXAMPLE-ORIG-E2E"},
	}
	for i, line := range want {
		if got.Lines[i] != line || camt.Lines[i] != line {
			t.Fatalf("line %d = mt940 %+v, camt %+v, want %+v", i, got.Lines[i], camt.Lines[i], line)
		}
	}
}

func TestParseMT940RefusesMalformedFields(t *testing.T) {
	t.Parallel()
	valid := mt940ValidStart + mt940OneLine + mt940ValidEnd
	cases := map[string]struct {
		file string
		ptr  string
		why  string
	}{
		"missing closing":  {mt940ValidStart + mt940OneLine, mt940TestFile, ReasonFileMalformed},
		"missing opening":  {":20:REF-1\n:25:EX00EXAMPLE0000000001\n:28C:1/1\n" + mt940ValidEnd, mt940TestFile, ReasonFileMalformed},
		"bad sequence":     {strings.Replace(valid, ":28C:1/1", ":28C:zero", 1), mt940TestFile, ReasonFileMalformed},
		"zero sequence":    {strings.Replace(valid, ":28C:1/1", ":28C:0/1", 1), mt940TestFile, ReasonFileMalformed},
		"long sequence":    {strings.Replace(valid, ":28C:1/1", ":28C:123456/1", 1), mt940TestFile, ReasonFileMalformed},
		"zero inner seq":   {strings.Replace(valid, ":28C:1/1", ":28C:1/0", 1), mt940TestFile, ReasonFileMalformed},
		"many sequence":    {strings.Replace(valid, ":28C:1/1", ":28C:1/1/1", 1), mt940TestFile, ReasonFileMalformed},
		"duplicate seq":    {strings.Replace(valid, ":28C:1/1\n", ":28C:1/1\n:28C:1/1\n", 1), mt940TestFile, ReasonFileMalformed},
		"duplicate open":   {strings.Replace(valid, ":60F:C260101EXA0,00\n", ":60F:C260101EXA0,00\n:60F:C260101EXA0,00\n", 1), mt940TestFile, ReasonFileMalformed},
		"duplicate close":  {strings.Replace(valid, mt940ValidEnd, ":62F:C260101EXA10,00\n:62F:C260101EXA10,00\n", 1), mt940TestFile, ReasonFileMalformed},
		"open before seq":  {strings.Replace(valid, ":28C:1/1\n:60F:C260101EXA0,00", ":60F:C260101EXA0,00\n:28C:1/1", 1), mt940TestFile, ReasonFileMalformed},
		"line before open": {strings.Replace(valid, ":60F:C260101EXA0,00\n", "", 1), mt940TestFile, ReasonFileMalformed},
		"line after close": {strings.Replace(valid, mt940ValidEnd, ":62F:C260101EXA10,00\n"+mt940OneLine+"-\n", 1), mt940TestFile, ReasonFileMalformed},
		"bad open mark":    {strings.Replace(valid, ":60F:C", ":60F:X", 1), mt940TestFile, ReasonFileMalformed},
		"bad open date":    {strings.Replace(valid, "C260101", "C261332", 1), mt940TestFile, ReasonFileMalformed},
		"bad open ccy":     {strings.Replace(valid, "EXA0,00", "EX0,00", 1), mt940TestFile, ReasonFileMalformed},
		"bad open money":   {strings.Replace(valid, "EXA0,00", "EXA0.00", 1), mt940TestFile, ReasonFileMalformed},
		"bad close mark":   {strings.Replace(valid, ":62F:C", ":62F:", 1), mt940TestFile, ReasonFileMalformed},
		"bad line date":    {strings.Replace(valid, ":61:260101C", ":61:260132C", 1), mt940TestFile, ReasonFileMalformed},
		"bad entry date":   {strings.Replace(valid, ":61:260101C", ":61:2601011310C", 1), mt940TestFile, ReasonFileMalformed},
		"bad line mark":    {strings.Replace(valid, "260101C10,00", "260101X10,00", 1), mt940TestFile, ReasonFileMalformed},
		"bad line amount":  {strings.Replace(valid, "C10,00", "C10.00", 1), mt940TestFile, ReasonFileMalformed},
		"bad line scale":   {strings.Replace(valid, "C10,00", "C10,000", 1), mt940TestFile, ReasonFileMalformed},
		"bad line type":    {strings.Replace(valid, "NMSCE-1", "nmscE-1", 1), mt940TestFile, ReasonFileMalformed},
		"short line":       {strings.Replace(valid, mt940OneLine, ":61:260101\n", 1), mt940TestFile, ReasonFileMalformed},
		"blank reference":  {strings.Replace(valid, "NMSCE-1", "NMSC", 1), mt940TestFile, ReasonFileMalformed},
		"unknown tag":      {strings.Replace(valid, ":86:Example text\n", ":99:Example text\n", 1), mt940TestFile, ReasonFileMalformed},
		"untagged line":    {"Example text\n" + valid, mt940TestFile, ReasonFileMalformed},
		"bad tag syntax":   {":ABC:x\n" + valid, mt940TestFile, ReasonFileMalformed},
		"unbalanced":       {strings.Replace(valid, "EXA10,00", "EXA11,00", 1), mt940TestClose, ReasonStatementTotalMismatch},
		"duplicate ref":    {strings.Replace(valid, mt940ValidEnd, ":61:260101C10,00NMSCE-1\n:86:Other\n"+mt940ValidEnd, 1), mt940TestLines, ReasonDuplicateEntryReference},
	}
	for name, tc := range cases {
		_, err := ParseMT940([]byte(tc.file), mt940ScaleTwo)
		assertIssue(t, name, err, tc.ptr, tc.why)
	}
}

func TestParseMT940LineSignsAndOptionalFields(t *testing.T) {
	t.Parallel()
	file := ":20:REF-1\n:25:EX00EXAMPLE0000000001\n:28C:236/001\n:60F:C260122EXA1000,00\n" +
		":61:261023C25000,00S103OWNER-1//BANK-1\n:86:First credit\n" +
		":61:2610241023D8750,50S103OWNER-2//BANK-2\n:86:Second debit\n" +
		":61:261023DP25,00FCHGOWNER-3//BANK-3\n:86:Charge\n" +
		":61:2610221023RD1200,00NCHGNONREF//BANK-4\n:86:Reversal of debit\n" +
		":61:261023RC250,00S103OWNER-5//BANK-5\n:86:Reversal of credit\n" +
		":61:261023C312,40FINTNONREF//BANK-6\nSUPPLEMENTARY DETAILS\n" +
		":62F:C261023EXA18486,90\n-\n"
	got, err := ParseMT940([]byte(file), mt940ScaleTwo)
	if err != nil {
		t.Fatal(err)
	}
	if got.SequenceNo != 236 || got.OpeningBalance != 100000 || got.ClosingBalance != 1848690 {
		t.Fatalf("statement = %+v", got)
	}
	want := []Line{
		{EntryReference: "BANK-1", ValueOn: "2026-10-23", Amount: 2500000, ReferenceText: "First credit"},
		{EntryReference: "BANK-2", ValueOn: "2026-10-24", Amount: -875050, ReferenceText: "Second debit"},
		{EntryReference: "BANK-3", ValueOn: "2026-10-23", Amount: -2500, ReferenceText: "Charge"},
		{EntryReference: "BANK-4", ValueOn: "2026-10-22", Amount: 120000, ReferenceText: "Reversal of debit"},
		{EntryReference: "BANK-5", ValueOn: "2026-10-23", Amount: -25000, ReferenceText: "Reversal of credit"},
		{EntryReference: "BANK-6", ValueOn: "2026-10-23", Amount: 31240, ReferenceText: "SUPPLEMENTARY DETAILS"},
	}
	if len(got.Lines) != len(want) {
		t.Fatalf("lines = %+v", got.Lines)
	}
	for i := range want {
		if got.Lines[i] != want[i] {
			t.Fatalf("line %d = %+v, want %+v", i, got.Lines[i], want[i])
		}
	}
}

func TestParseMT940AcceptsEnvelopeBlankLinesAndOptionalTags(t *testing.T) {
	t.Parallel()
	file := "\xef\xbb\xbf\n \n{1:F01EXAMPLEAXXX0000000000}{2:I940EXAMPLEXXXXN}{4:\n" +
		":13D:2601011200\n:20:REF-1\n:21:REL-1\n:25:EX00EXAMPLE0000000001\n:25P:EXBIC\n" +
		":28C:1\n:60F:C260101EXA0,00\n:61:260101C10,00NMSCE-1\n:86:Line one\nLine two\n" +
		":64:C260101EXA10,00\n:65:C260102EXA10,00\n:62F:C260101EXA10,00\n:86:Statement note\n-}\n"
	got, err := ParseMT940([]byte(file), mt940ScaleTwo)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Lines) != 1 || got.Lines[0].ReferenceText != "Line one Line two" {
		t.Fatalf("statement = %+v", got)
	}
}

func TestParseMT940InfoVariants(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		raw  string
		want mt940Info
	}{
		"booking fallback": {raw: "?00Only booking?30EXBIC", want: mt940Info{Text: "Only booking"}},
		"purpose fields": {raw: "166?00TRANSFER?20First ?21second?60 third",
			want: mt940Info{Text: "Firstsecondthird"}},
		"subfield return": {raw: "?00RETURN?20Returned item?34AC01",
			want: mt940Info{Text: "Returned item", ReturnReasonCode: "AC01"}},
		"subfield slash": {raw: "?20/REMI/Paid invoice/RTRN/AM04/",
			want: mt940Info{Text: "Paid invoice", ReturnReasonCode: "AM04"}},
		"free lines": {raw: "  First line \n\n Second line ",
			want: mt940Info{Text: "First line Second line"}},
		"slash tags": {raw: "/REMI/Invoice 7/CDTRREF/RF18539007547034/RTRN/AC01/EREF/E2E-1/OREF/ENTRY-1/CREF/CLIENT-1",
			want: mt940Info{Text: "Invoice 7", CreditorReference: "RF18539007547034",
				ReturnReasonCode: "AC01", endToEnd: "E2E-1", OriginalEntryReference: "ENTRY-1",
				clientReference: "CLIENT-1"}},
		"slash cred": {raw: "/CRED/DE98ZZZ09999999999/REMI/Text", want: mt940Info{Text: "Text"}},
		"slash rf cred": {raw: "/CRED/RF18539007547034/SVWZ/Preferred text/REMI/Other",
			want: mt940Info{Text: "Preferred text", CreditorReference: "RF18539007547034"}},
		"gvc": {raw: "EREF+E2E-9KREF+CLIENT-9SVWZ+Example remittance textCRED+RF18539007547034",
			want: mt940Info{Text: "Example remittance text", CreditorReference: "RF18539007547034",
				endToEnd: "E2E-9", clientReference: "CLIENT-9"}},
		"gvc return": {raw: "RTRN+AC01EREF+ORIG-E2EKREF+ORIG-REF",
			want: mt940Info{ReturnReasonCode: "AC01", endToEnd: "ORIG-E2E", clientReference: "ORIG-REF"}},
		"gvc leading": {raw: "Leading KREF+REF-1SVWZ+Text",
			want: mt940Info{Text: "Leading Text", clientReference: "REF-1"}},
	}
	for name, tc := range cases {
		got := parseMT940Info(tc.raw)
		if got != tc.want {
			t.Fatalf("%s: info = %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestParseMT940GVCAndSlashReturnDetailsApplyToLine(t *testing.T) {
	t.Parallel()
	file := mt940ValidStart +
		":61:260101C10,00NRTIREF-1\n:86:RTRN+AC01EREF+ORIG-E2EKREF+ORIG-REF\n" +
		":61:260101D10,00NMSCREF-2\n:86:/REMI/Returned/CDTRREF/RF18539007547034/RTRN/AM04/OREF/ORIG-ENTRY\n" +
		":62F:C260101EXA0,00\n-\n"
	got, err := ParseMT940([]byte(file), mt940ScaleTwo)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Lines) != 2 {
		t.Fatalf("lines = %+v", got.Lines)
	}
	first := got.Lines[0]
	if first.ReturnReasonCode != "AC01" || first.OriginalEndToEndReference != "ORIG-E2E" ||
		first.OriginalEntryReference != "ORIG-REF" {
		t.Fatalf("first line = %+v", first)
	}
	second := got.Lines[1]
	if second.CreditorReference != "RF18539007547034" || second.ReturnReasonCode != "AM04" ||
		second.OriginalEntryReference != "ORIG-ENTRY" {
		t.Fatalf("second line = %+v", second)
	}
}

func TestParseMT940StreamAndNonSeekableReader(t *testing.T) {
	t.Parallel()
	data := readMT940Fixture(t, "republic_of_example_statement_1.mt940")
	var headers []Statement
	var lines []Line
	sink := StreamSink{
		Header: func(header Statement) error { headers = append(headers, header); return nil },
		Line:   func(line Line) error { lines = append(lines, line); return nil },
	}
	got, err := ParseStream(bytes.NewReader(data), mt940ScaleTwo, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(headers) != 1 || headers[0].ClosingBalance != 205000 ||
		headers[0].StatementOn != "2026-02-28" || headers[0].Format != FormatMT940 ||
		len(lines) != 2 || got.ClosingBalance != 205000 {
		t.Fatalf("stream = %+v, headers %+v, lines %+v, %v", got, headers, lines, err)
	}
	headers, lines = nil, nil
	_, err = ParseStream(struct{ io.Reader }{strings.NewReader(string(data))}, mt940ScaleTwo, StreamSink{
		Header: func(header Statement) error { headers = append(headers, header); return nil },
		Line:   func(line Line) error { lines = append(lines, line); return nil },
	})
	if err != nil || len(headers) != 1 || len(lines) != 2 || headers[0].StatementOn != "2026-02-28" {
		t.Fatalf("spooled stream = %+v, %+v, %v", headers, lines, err)
	}
	detected, err := Parse(data, mt940ScaleTwo)
	if err != nil || detected.Format != FormatMT940 || len(detected.Lines) != 2 {
		t.Fatalf("auto detected MT940 = %+v, %v", detected, err)
	}
}

func TestParseMT940StreamReturnsSinkErrors(t *testing.T) {
	t.Parallel()
	data := readMT940Fixture(t, "republic_of_example_statement_1.mt940")
	stop := errors.New("sink stopped")
	_, err := ParseStream(bytes.NewReader(data), mt940ScaleTwo, StreamSink{
		Header: func(Statement) error { return stop },
	})
	if !errors.Is(err, stop) {
		t.Fatalf("header sink error = %v", err)
	}
	_, err = ParseStream(bytes.NewReader(data), mt940ScaleTwo, StreamSink{
		Line: func(Line) error { return stop },
	})
	if !errors.Is(err, stop) {
		t.Fatalf("line sink error = %v", err)
	}
}

func TestParseMT940RefusesOversizedFields(t *testing.T) {
	t.Parallel()
	longLine := strings.Repeat("x", mt940MaxLineBytes+1)
	_, err := ParseMT940([]byte(mt940ValidStart+":86:"+longLine+"\n"+mt940ValidEnd), mt940ScaleTwo)
	assertIssue(t, "long line", err, mt940TestFile, ReasonFileMalformed)

	longField := strings.Repeat("x", mt940MaxFieldBytes+1)
	_, err = ParseMT940([]byte(mt940ValidStart+":86:"+longField+"\n"+mt940ValidEnd), mt940ScaleTwo)
	assertIssue(t, "long field", err, mt940TestFile, ReasonFileMalformed)
}

func TestParseMT940MoneyAndFormatHelpers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		text  string
		scale int
		minor int64
		ok    bool
	}{
		{"10,00", 2, 1000, true}, {"10,5", 2, 1050, true}, {"10", 2, 1000, true},
		{"10,", 0, 10, true}, {"10,", 2, 0, false}, {",10", 2, 0, false},
		{"1,0,0", 2, 0, false}, {"1.00", 2, 0, false}, {"", 2, 0, false},
	}
	for _, tc := range cases {
		got, ok := parseMT940Money(tc.text, tc.scale)
		if got != tc.minor || ok != tc.ok {
			t.Fatalf("parseMT940Money(%q, %d) = %d, %t; want %d, %t",
				tc.text, tc.scale, got, ok, tc.minor, tc.ok)
		}
	}
	for _, tc := range []struct {
		configured, detected string
		want                 bool
	}{
		{FormatCSV, FormatCSV, true}, {FormatCSV, FormatCamt053, false},
		{FormatCamt, FormatCamt052, true}, {FormatCamt, FormatCamt053, true},
		{FormatCamt, FormatCamt054, true}, {FormatCamt, FormatCSV, false},
		{FormatCamt053, FormatCamt053, true}, {FormatMT940, FormatMT940, true},
	} {
		if got := FormatMatches(tc.configured, tc.detected); got != tc.want {
			t.Fatalf("FormatMatches(%q, %q) = %t, want %t",
				tc.configured, tc.detected, got, tc.want)
		}
	}
}

func FuzzParseMT940(f *testing.F) {
	f.Add(readMT940FixtureFuzz(f, "republic_of_example_statement_1.mt940"))
	f.Add(readMT940FixtureFuzz(f, "republic_of_example_references_1.mt940"))
	f.Add([]byte(mt940ValidStart + mt940OneLine + mt940ValidEnd))
	f.Add([]byte(":20:REF\n:28C:1/1\n:60F:C260101EXA0,00\n:61:bad\n:62F:C260101EXA0,00\n"))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = ParseMT940(data, mt940ScaleTwo)
	})
}

func readMT940FixtureFuzz(f *testing.F, name string) []byte {
	f.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "mt940", name))
	if err != nil {
		f.Fatal(err)
	}
	return data
}
