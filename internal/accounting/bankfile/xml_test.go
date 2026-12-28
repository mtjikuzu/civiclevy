package bankfile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	camtNamespace  = "urn:iso:std:iso:20022:tech:xsd:camt.053.001.08"
	xmlFilePointer = "/file"
	xmlClosing     = "10.00"
)

func readCamtFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "camt053", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func camtDocXML(statement string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>` +
		`<Document xmlns="` + camtNamespace + `"><BkToCstmrStmt>` + statement + `</BkToCstmrStmt></Document>`
}

func camtStatementXML(closing string, entries ...string) string {
	return `<Stmt><ElctrncSeqNb>1</ElctrncSeqNb><CreDtTm>2026-02-28T18:30:00Z</CreDtTm>` +
		`<Bal><Tp><CdOrPrtry><Cd>OPBD</Cd></CdOrPrtry></Tp><Amt Ccy="example">0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal>` +
		`<Bal><Tp><CdOrPrtry><Cd>CLBD</Cd></CdOrPrtry></Tp><Amt Ccy="example">` + closing + `</Amt><CdtDbtInd>CRDT</CdtDbtInd><Dt><Dt>2026-02-28</Dt></Dt></Bal>` +
		strings.Join(entries, "") + `</Stmt>`
}

func camtEntryXML(amount string) string {
	return `<Ntry><NtryRef>E-1</NtryRef><Amt Ccy="example">` + amount + `</Amt>` +
		`<CdtDbtInd>CRDT</CdtDbtInd><Sts><Cd>BOOK</Cd></Sts><ValDt><Dt>2026-02-10</Dt></ValDt></Ntry>`
}

func assertIssueDetail(t *testing.T, label string, err error, want string) {
	t.Helper()
	var got *Error
	if !errors.As(err, &got) {
		t.Fatalf("%s: error = %v, not a parse error", label, err)
	}
	if !strings.Contains(got.Detail, want) {
		t.Fatalf("%s: detail = %q, want it to name %q", label, got.Detail, want)
	}
}

func TestParseXMLRepublicOfExampleStatement(t *testing.T) {
	t.Parallel()
	got, err := ParseXML(readCamtFixture(t, "republic_of_example_statement_1.xml"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.SequenceNo != 1 || got.StatementOn != "2026-02-28" ||
		got.OpeningBalance != 100000 || got.ClosingBalance != 205000 || len(got.Lines) != 2 {
		t.Fatalf("statement = %+v", got)
	}
	want := []Line{
		{EntryReference: "EXAMPLE-E-001", ValueOn: "2026-02-10", Amount: 120000, ReferenceText: "Receipt from Example taxpayer"},
		{EntryReference: "EXAMPLE-E-002", ValueOn: "2026-02-11", Amount: -15000, ReferenceText: "Example bank fee"},
	}
	for i, line := range got.Lines {
		if line != want[i] {
			t.Fatalf("line %d = %+v, want %+v", i, line, want[i])
		}
	}
}

func TestParseDetectsXMLContent(t *testing.T) {
	t.Parallel()
	fixture := readCamtFixture(t, "republic_of_example_statement_1.xml")
	withoutDeclaration := bytes.TrimPrefix(fixture, []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n"))
	got, err := Parse(append([]byte("\xef\xbb\xbf \n\t"), withoutDeclaration...), 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.SequenceNo != 1 || len(got.Lines) != 2 {
		t.Fatalf("statement = %+v", got)
	}
	csv, err := Parse([]byte(validCSV), 2)
	if err != nil || csv.SequenceNo != 12 || len(csv.Lines) != 2 {
		t.Fatalf("csv statement = %+v, %v", csv, err)
	}
}

func TestParseXMLReadsStructuredReferenceAndReturnDetails(t *testing.T) {
	t.Parallel()
	got, err := ParseXML(readCamtFixture(t, "republic_of_example_references_1.xml"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Lines) != 2 {
		t.Fatalf("lines = %+v", got.Lines)
	}
	want := []Line{
		{
			EntryReference: "EXAMPLE-REF-001", ValueOn: "2026-02-10", Amount: 20000,
			ReferenceText: "Receipt for example invoice", CreditorReference: "RF18539007547034",
		},
		{
			EntryReference: "EXAMPLE-RET-001", ValueOn: "2026-02-12", Amount: -5000,
			ReferenceText: "Returned example payment", ReturnReasonCode: "AC01",
			OriginalEntryReference: "EXAMPLE-ORIG-ENTRY", OriginalEndToEndReference: "EXAMPLE-ORIG-E2E",
		},
	}
	for i, line := range got.Lines {
		if line != want[i] {
			t.Fatalf("line %d = %+v, want %+v", i, line, want[i])
		}
	}
}

func TestParseXMLReadsExplicitOriginalReferencesAndItemDetails(t *testing.T) {
	t.Parallel()
	entry := `<Ntry><NtryRef>RET-1</NtryRef><Amt Ccy="example">10.00</Amt><CdtDbtInd>DBIT</CdtDbtInd>` +
		`<Sts><Cd>BOOK</Cd></Sts><ValDt><Dt>2026-02-10</Dt></ValDt>` +
		`<OrgnlNtryRef>ORIG-ENTRY</OrgnlNtryRef><OrgnlEndToEndId>ORIG-E2E</OrgnlEndToEndId>` +
		`<NtryDtls><TxDtls><RtrInf><Rsn><Cd>AM04</Cd></Rsn></RtrInf></TxDtls></NtryDtls></Ntry>`
	statement := camtStatementXML("0.00", entry)
	statement = strings.Replace(statement, ">0.00<", ">10.00<", 1)
	got, err := ParseXML([]byte(camtDocXML(statement)), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Lines) != 1 {
		t.Fatalf("lines = %+v", got.Lines)
	}
	line := got.Lines[0]
	if line.ReturnReasonCode != "AM04" || line.OriginalEntryReference != "ORIG-ENTRY" ||
		line.OriginalEndToEndReference != "ORIG-E2E" {
		t.Fatalf("return line = %+v", line)
	}
}

func TestParseXMLMissingClosingBalanceNamesElement(t *testing.T) {
	t.Parallel()
	_, err := Parse(readCamtFixture(t, "republic_of_example_missing_closing_balance.xml"), 2)
	assertIssue(t, "missing closing", err, xmlFilePointer, ReasonFileMalformed)
	assertIssueDetail(t, "missing closing", err, "CLBD")
}

func TestParseXMLUnknownNamespace(t *testing.T) {
	t.Parallel()
	_, err := Parse(readCamtFixture(t, "republic_of_example_unknown_namespace.xml"), 2)
	assertIssue(t, "unknown namespace", err, xmlFilePointer, ReasonFileFormatUnknown)
	assertIssueDetail(t, "unknown namespace", err, "camt.999.001.08")
}

func TestParseXMLRefusesMalformedDocuments(t *testing.T) {
	t.Parallel()
	validEntry := camtEntryXML(xmlClosing)
	cases := map[string]struct {
		file    string
		pointer string
		reason  string
		detail  string
	}{
		"not well formed":       {`<Document xmlns="` + camtNamespace + `">`, xmlFilePointer, ReasonFileMalformed, "well formed"},
		"wrong root":            {`<Envelope xmlns="` + camtNamespace + `"/>`, xmlFilePointer, ReasonFileMalformed, "Document"},
		"missing namespace":     {`<Document><BkToCstmrStmt/></Document>`, xmlFilePointer, ReasonFileFormatUnknown, ""},
		"short version":         {`<Document xmlns="urn:iso:std:iso:20022:tech:xsd:camt.053.001.8"/>`, xmlFilePointer, ReasonFileFormatUnknown, ""},
		"non digit version":     {`<Document xmlns="urn:iso:std:iso:20022:tech:xsd:camt.053.001.xx"/>`, xmlFilePointer, ReasonFileFormatUnknown, ""},
		"no statements":         {camtDocXML(""), xmlFilePointer, ReasonFileMalformed, "Stmt"},
		"two statements":        {camtDocXML(camtStatementXML(xmlClosing, validEntry) + camtStatementXML(xmlClosing, validEntry)), xmlFilePointer, ReasonFileMalformed, "Stmt"},
		"bad sequence":          {camtDocXML(strings.Replace(camtStatementXML(xmlClosing, validEntry), "<ElctrncSeqNb>1</ElctrncSeqNb>", "<ElctrncSeqNb>0</ElctrncSeqNb>", 1)), xmlFilePointer, ReasonFileMalformed, "ElctrncSeqNb"},
		"missing opening":       {camtDocXML(`<Stmt><ElctrncSeqNb>1</ElctrncSeqNb><CreDtTm>2026-02-28T18:30:00Z</CreDtTm></Stmt>`), xmlFilePointer, ReasonFileMalformed, "OPBD"},
		"duplicate opening":     {camtDocXML(`<Stmt><ElctrncSeqNb>1</ElctrncSeqNb><Bal><Tp><CdOrPrtry><Cd>OPBD</Cd></CdOrPrtry></Tp><Amt>0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal><Bal><Tp><CdOrPrtry><Cd>OPBD</Cd></CdOrPrtry></Tp><Amt>0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal></Stmt>`), xmlFilePointer, ReasonFileMalformed, "OPBD"},
		"duplicate closing":     {camtDocXML(`<Stmt><ElctrncSeqNb>1</ElctrncSeqNb><Bal><Tp><CdOrPrtry><Cd>CLBD</Cd></CdOrPrtry></Tp><Amt>0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal><Bal><Tp><CdOrPrtry><Cd>CLBD</Cd></CdOrPrtry></Tp><Amt>0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal></Stmt>`), xmlFilePointer, ReasonFileMalformed, "CLBD"},
		"bad opening amount":    {camtDocXML(strings.Replace(camtStatementXML(xmlClosing, validEntry), ">0.00<", ">0.001<", 1)), xmlFilePointer, ReasonFileMalformed, "Amt"},
		"bad opening indicator": {camtDocXML(strings.Replace(camtStatementXML(xmlClosing, validEntry), "<CdtDbtInd>CRDT</CdtDbtInd>", "<CdtDbtInd>XXXX</CdtDbtInd>", 1)), xmlFilePointer, ReasonFileMalformed, "CdtDbtInd"},
		"duplicate reference":   {camtDocXML(camtStatementXML("20.00", validEntry, validEntry)), "/lines", ReasonDuplicateEntryReference, "entry_reference"},
		"total mismatch":        {camtDocXML(camtStatementXML("20.00", validEntry)), "/closing_balance", ReasonStatementTotalMismatch, "opening"},
		"missing entry date":    {camtDocXML(camtStatementXML(xmlClosing, `<Ntry><NtryRef>E-1</NtryRef><Amt>10.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Ntry>`)), xmlFilePointer, ReasonFileMalformed, "ValDt"},
		"bad entry date":        {camtDocXML(camtStatementXML(xmlClosing, `<Ntry><NtryRef>E-1</NtryRef><Amt>10.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><ValDt><Dt>2026-02-30</Dt></ValDt></Ntry>`)), xmlFilePointer, ReasonFileMalformed, "ValDt"},
		"missing entry ref":     {camtDocXML(camtStatementXML(xmlClosing, `<Ntry><Amt>10.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><ValDt><Dt>2026-02-10</Dt></ValDt></Ntry>`)), xmlFilePointer, ReasonFileMalformed, "NtryRef"},
		"bad entry amount":      {camtDocXML(camtStatementXML(xmlClosing, `<Ntry><NtryRef>E-1</NtryRef><Amt>10.001</Amt><CdtDbtInd>CRDT</CdtDbtInd><ValDt><Dt>2026-02-10</Dt></ValDt></Ntry>`)), xmlFilePointer, ReasonFileMalformed, "Amt"},
		"bad entry indicator":   {camtDocXML(camtStatementXML(xmlClosing, `<Ntry><NtryRef>E-1</NtryRef><Amt>10.00</Amt><CdtDbtInd>XXXX</CdtDbtInd><ValDt><Dt>2026-02-10</Dt></ValDt></Ntry>`)), xmlFilePointer, ReasonFileMalformed, "CdtDbtInd"},
		"missing statement day": {camtDocXML(`<Stmt><ElctrncSeqNb>1</ElctrncSeqNb><Bal><Tp><CdOrPrtry><Cd>OPBD</Cd></CdOrPrtry></Tp><Amt>0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal><Bal><Tp><CdOrPrtry><Cd>CLBD</Cd></CdOrPrtry></Tp><Amt>0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal></Stmt>`), xmlFilePointer, ReasonFileMalformed, "CreDtTm"},
		"bad statement day":     {camtDocXML(`<Stmt><ElctrncSeqNb>1</ElctrncSeqNb><CreDtTm>not-a-day</CreDtTm><Bal><Tp><CdOrPrtry><Cd>OPBD</Cd></CdOrPrtry></Tp><Amt>0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal><Bal><Tp><CdOrPrtry><Cd>CLBD</Cd></CdOrPrtry></Tp><Amt>0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal></Stmt>`), xmlFilePointer, ReasonFileMalformed, "CreDtTm"},
	}
	for name, tc := range cases {
		_, err := Parse([]byte(tc.file), 2)
		assertIssue(t, name, err, tc.pointer, tc.reason)
		if tc.detail != "" {
			assertIssueDetail(t, name, err, tc.detail)
		}
	}
}

func TestParseXMLBookedEntriesReferencesAndDates(t *testing.T) {
	t.Parallel()
	file := camtDocXML(`<Stmt>
		<ElctrncSeqNb>2</ElctrncSeqNb>
		<Bal><Tp><CdOrPrtry><Cd>OPBD</Cd></CdOrPrtry></Tp><Amt>5.00</Amt><CdtDbtInd>DBIT</CdtDbtInd><Dt><DtTm>2026-03-30T18:00:00Z</DtTm></Dt></Bal>
		<Bal><Tp><CdOrPrtry><Cd>CLBD</Cd></CdOrPrtry></Tp><Amt>10.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><Dt><DtTm>2026-03-31T18:00:00Z</DtTm></Dt></Bal>
		<Ntry><Amt>1.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><Sts><Cd>PDNG</Cd></Sts><ValDt><Dt>2026-03-01</Dt></ValDt></Ntry>
		<Ntry><AcctSvcrRef>E-ACCT</AcctSvcrRef><Amt>2.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><BookgDt><DtTm>2026-03-02T10:00:00</DtTm></BookgDt><AddtlNtryInf>From booking date</AddtlNtryInf></Ntry>
		<Ntry><Amt>3.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><ValDt><DtTm>2026-03-03T10:00:00</DtTm></ValDt><NtryDtls><TxDtls><Refs><EndToEndId>E-END</EndToEndId></Refs><AddtlTxInf>Transaction info</AddtlTxInf></TxDtls></NtryDtls></Ntry>
		<Ntry><Amt>4.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><ValDt><Dt>2026-03-04</Dt></ValDt><NtryDtls><TxDtls><Refs><TxId>E-TX</TxId></Refs><RmtInf><Ustrd>First note</Ustrd><Ustrd>Second note</Ustrd></RmtInf></TxDtls></NtryDtls></Ntry>
		<Ntry><Amt>3.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><ValDt><Dt>2026-03-05</Dt></ValDt><NtryDtls><TxDtls><Refs><InstrId>E-INSTR</InstrId></Refs></TxDtls></NtryDtls></Ntry>
		<Ntry><Amt>1.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><ValDt><Dt>2026-03-06</Dt></ValDt><NtryDtls><TxDtls><Refs><MsgId>E-MSG</MsgId></Refs></TxDtls></NtryDtls></Ntry>
		<Ntry><Amt>2.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><BookgDt><Dt>2026-03-07</Dt></BookgDt><NtryDtls><TxDtls><Refs><EndToEndId>E-LAST</EndToEndId></Refs><RmtInf/></TxDtls></NtryDtls></Ntry>
	</Stmt>`)
	got, err := ParseXML([]byte(file), 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.StatementOn != "2026-03-31" || got.OpeningBalance != -500 || got.ClosingBalance != 1000 || len(got.Lines) != 6 {
		t.Fatalf("statement = %+v", got)
	}
	want := []Line{
		{EntryReference: "E-ACCT", ValueOn: "2026-03-02", Amount: 200, ReferenceText: "From booking date"},
		{EntryReference: "E-END", ValueOn: "2026-03-03", Amount: 300, ReferenceText: "Transaction info"},
		{EntryReference: "E-TX", ValueOn: "2026-03-04", Amount: 400, ReferenceText: "First note Second note"},
		{EntryReference: "E-INSTR", ValueOn: "2026-03-05", Amount: 300, ReferenceText: ""},
		{EntryReference: "E-MSG", ValueOn: "2026-03-06", Amount: 100, ReferenceText: ""},
		{EntryReference: "E-LAST", ValueOn: "2026-03-07", Amount: 200, ReferenceText: ""},
	}
	for i, line := range want {
		if got.Lines[i] != line {
			t.Fatalf("line %d = %+v, want %+v", i, got.Lines[i], line)
		}
	}
}

func TestParseXMLUsesCreationDateFallback(t *testing.T) {
	t.Parallel()
	file := camtDocXML(`<Stmt><ElctrncSeqNb>1</ElctrncSeqNb><CreDtTm>2026-02-28</CreDtTm>
		<Bal><Tp><CdOrPrtry><Cd>OPBD</Cd></CdOrPrtry></Tp><Amt>0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal>
		<Bal><Tp><CdOrPrtry><Cd>CLBD</Cd></CdOrPrtry></Tp><Amt>0.00</Amt><CdtDbtInd>CRDT</CdtDbtInd></Bal>
	</Stmt>`)
	got, err := ParseXML([]byte(file), 2)
	if err != nil || got.StatementOn != "2026-02-28" || len(got.Lines) != 0 {
		t.Fatalf("statement = %+v, %v", got, err)
	}
}

func TestParseXMLRefusesOverflowingSumAndBadXML(t *testing.T) {
	t.Parallel()
	var entries strings.Builder
	for i := range 1000 {
		entries.WriteString(`<Ntry><NtryRef>E-` + strconv.Itoa(i) + `</NtryRef><Amt>99999999999999.99</Amt><CdtDbtInd>CRDT</CdtDbtInd><ValDt><Dt>2026-02-10</Dt></ValDt></Ntry>`)
	}
	_, err := ParseXML([]byte(camtDocXML(camtStatementXML("0.00", entries.String()))), 2)
	assertIssue(t, "overflow", err, "/closing_balance", ReasonFileMalformed)

	_, err = ParseXML([]byte("not xml <"), 2)
	assertIssue(t, "bad xml", err, xmlFilePointer, ReasonFileMalformed)
}
