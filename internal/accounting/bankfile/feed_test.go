package bankfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	camt054Namespace = "urn:iso:std:iso:20022:tech:xsd:camt.054.001.08"
	camt052Namespace = "urn:iso:std:iso:20022:tech:xsd:camt.052.001.08"
	feedXMLPointer   = "/file"
)

func readFeedFixture(t *testing.T, family, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", family, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func camtFeedDocXML(family, root, body string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>` +
		`<Document xmlns="urn:iso:std:iso:20022:tech:xsd:camt.` + family + `.001.08"><` + root + `>` +
		body + `</` + root + `></Document>`
}

func camtFeedElementXML(tag, seq, creation string, entries ...string) string {
	return `<` + tag + `><Id>FEED-1</Id><ElctrncSeqNb>` + seq + `</ElctrncSeqNb><CreDtTm>` + creation +
		`</CreDtTm>` + strings.Join(entries, "") + `</` + tag + `>`
}

func camtFeedEntryXML(ref, amount, indicator string, details ...string) string {
	return `<Ntry><NtryRef>` + ref + `</NtryRef><Amt Ccy="example">` + amount + `</Amt>` +
		`<CdtDbtInd>` + indicator + `</CdtDbtInd><Sts><Cd>BOOK</Cd></Sts>` +
		`<ValDt><Dt>2026-02-10</Dt></ValDt><AcctSvcrRef>` + ref + `</AcctSvcrRef>` +
		strings.Join(details, "") + `</Ntry>`
}

func camtTxDetailXML(ref, amount, indicator string) string {
	refs := ""
	if ref != "" {
		refs = `<Refs><EndToEndId>` + ref + `</EndToEndId></Refs>`
	}
	return `<NtryDtls><TxDtls>` + refs + `<Amt Ccy="example">` + amount + `</Amt>` +
		`<CdtDbtInd>` + indicator + `</CdtDbtInd></TxDtls></NtryDtls>`
}

func TestParseCamt054Notification(t *testing.T) {
	t.Parallel()
	got, err := Parse(readFeedFixture(t, "camt054", "republic_of_example_notification_1.xml"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindNotification || got.SequenceNo != 1 || got.StatementOn != "2026-02-28" ||
		got.OpeningBalance != 0 || got.ClosingBalance != 0 || len(got.Lines) != 2 {
		t.Fatalf("notification = %+v", got)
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

func TestParseCamt052IntradayReport(t *testing.T) {
	t.Parallel()
	got, err := Parse(readFeedFixture(t, "camt052", "republic_of_example_intraday_1.xml"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindIntraday || got.SequenceNo != 2 || got.StatementOn != "2026-02-28" ||
		got.OpeningBalance != 0 || got.ClosingBalance != 0 || len(got.Lines) != 1 {
		t.Fatalf("intraday report = %+v", got)
	}
	want := Line{EntryReference: "EXAMPLE-I-001", ValueOn: "2026-02-28", Amount: 50000, ReferenceText: "Intraday receipt"}
	if got.Lines[0] != want {
		t.Fatalf("line = %+v, want %+v", got.Lines[0], want)
	}
}

func TestParseCamt054BatchSplitsItems(t *testing.T) {
	t.Parallel()
	got, err := Parse(readFeedFixture(t, "camt054", "republic_of_example_batch_notification_1.xml"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindNotification || len(got.Lines) != 3 {
		t.Fatalf("batch notification = %+v", got)
	}
	want := []Line{
		{EntryReference: "EXAMPLE-B-001", ValueOn: "2026-02-20", Amount: 120000, ReferenceText: "Batch receipt"},
		{EntryReference: "EXAMPLE-B-001-I1", ValueOn: "2026-02-20", Amount: 80000, ReferenceText: "Item one", BatchEntryReference: "EXAMPLE-B-001"},
		{EntryReference: "EXAMPLE-B-001-I2", ValueOn: "2026-02-20", Amount: 40000, ReferenceText: "Item two", BatchEntryReference: "EXAMPLE-B-001"},
	}
	for i, line := range got.Lines {
		if line != want[i] {
			t.Fatalf("line %d = %+v, want %+v", i, line, want[i])
		}
	}
	total, ok := got.topLevelTotal()
	if !ok || total != 120000 {
		t.Fatalf("top-level total = %d, %v, want 120000", total, ok)
	}
}

func TestParseCamt053BatchCountsMoneyOnce(t *testing.T) {
	t.Parallel()
	entry := `<Ntry><NtryRef>BATCH-1</NtryRef><Amt Ccy="example">1200.00</Amt><CdtDbtInd>CRDT</CdtDbtInd>` +
		`<Sts><Cd>BOOK</Cd></Sts><ValDt><Dt>2026-02-10</Dt></ValDt><NtryDtls>` +
		`<TxDtls><Amt Ccy="example">800.00</Amt></TxDtls>` +
		`<TxDtls><Amt Ccy="example">400.00</Amt></TxDtls>` +
		`</NtryDtls></Ntry>`
	statement := camtStatementXML("2200.00", entry)
	statement = strings.Replace(statement, ">0.00<", ">1000.00<", 1)
	got, err := ParseXML([]byte(camtDocXML(statement)), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Lines) != 3 || got.Lines[1].EntryReference != "BATCH-1-1" ||
		got.Lines[1].BatchEntryReference != "BATCH-1" || got.Lines[1].Amount != 80000 ||
		got.Lines[2].EntryReference != "BATCH-1-2" || got.Lines[2].Amount != 40000 {
		t.Fatalf("batch statement lines = %+v", got.Lines)
	}
	if total, ok := got.topLevelTotal(); !ok || total != 220000 {
		t.Fatalf("top-level total = %d, %v, want 220000", total, ok)
	}
}

func TestParseCamtFeedUsesEntryDateWhenCreationMissing(t *testing.T) {
	t.Parallel()
	file := camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn",
		camtFeedElementXML("Ntfctn", "1", "", camtFeedEntryXML("E-1", "10.00", "CRDT")))
	got, err := Parse([]byte(file), 2)
	if err != nil || got.StatementOn != "2026-02-10" || len(got.Lines) != 1 {
		t.Fatalf("feed = %+v, %v", got, err)
	}
}

func TestParseCamtFeedSkipsNonBookedEntries(t *testing.T) {
	t.Parallel()
	pending := `<Ntry><NtryRef>E-P</NtryRef><Amt Ccy="example">10.00</Amt><CdtDbtInd>CRDT</CdtDbtInd>` +
		`<Sts><Cd>PDNG</Cd></Sts><ValDt><Dt>2026-02-10</Dt></ValDt></Ntry>`
	file := camtFeedDocXML("052", "BkToCstmrAcctRpt",
		camtFeedElementXML("Rpt", "1", "2026-02-28", pending, camtFeedEntryXML("E-1", "10.00", "CRDT")))
	got, err := Parse([]byte(file), 2)
	if err != nil || len(got.Lines) != 1 || got.Lines[0].EntryReference != "E-1" {
		t.Fatalf("report = %+v, %v", got, err)
	}
}

func TestParseCamtFeedRefusesMalformedDocuments(t *testing.T) {
	t.Parallel()
	validEntry := camtFeedEntryXML("E-1", "10.00", "CRDT")
	valid054 := camtFeedElementXML("Ntfctn", "1", "2026-02-28", validEntry)
	valid052 := camtFeedElementXML("Rpt", "1", "2026-02-28", validEntry)
	batchGap := `<Ntry><Amt Ccy="example">1200.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><Sts><Cd>BOOK</Cd></Sts>` +
		`<ValDt><Dt>2026-02-10</Dt></ValDt><NtryDtls>` +
		`<TxDtls><Amt Ccy="example">800.00</Amt></TxDtls>` +
		`<TxDtls><Amt Ccy="example">400.00</Amt></TxDtls>` +
		`</NtryDtls></Ntry>`
	cases := map[string]struct {
		file    string
		pointer string
		reason  string
		detail  string
	}{
		"054 missing notification": {camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn", ""), "", ReasonFileMalformed, "Ntfctn"},
		"054 two notifications":    {camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn", valid054+valid054), "", ReasonFileMalformed, "Ntfctn"},
		"052 missing report":       {camtFeedDocXML("052", "BkToCstmrAcctRpt", ""), "", ReasonFileMalformed, "Rpt"},
		"052 two reports":          {camtFeedDocXML("052", "BkToCstmrAcctRpt", valid052+valid052), "", ReasonFileMalformed, "Rpt"},
		"054 bad xml":              {`<Document xmlns="` + camt054Namespace + `"><BkToCstmrDbtCdtNtfctn>`, "", ReasonFileMalformed, "well formed"},
		"052 bad xml":              {`<Document xmlns="` + camt052Namespace + `"><BkToCstmrAcctRpt>`, "", ReasonFileMalformed, "well formed"},
		"bad sequence":             {camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn", camtFeedElementXML("Ntfctn", "0", "2026-02-28", validEntry)), "", ReasonFileMalformed, "ElctrncSeqNb"},
		"missing date":             {camtFeedDocXML("052", "BkToCstmrAcctRpt", camtFeedElementXML("Rpt", "1", "")), "", ReasonFileMalformed, "CreDtTm"},
		"bad date":                 {camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn", camtFeedElementXML("Ntfctn", "1", "not-a-day", validEntry)), "", ReasonFileMalformed, "CreDtTm"},
		"batch missing reference":  {camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn", camtFeedElementXML("Ntfctn", "1", "2026-02-28", batchGap)), "", ReasonFileMalformed, "NtryRef"},
		"item missing amount": {camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn", camtFeedElementXML("Ntfctn", "1", "2026-02-28",
			`<Ntry><NtryRef>B-1</NtryRef><Amt Ccy="example">1200.00</Amt><CdtDbtInd>CRDT</CdtDbtInd><ValDt><Dt>2026-02-10</Dt></ValDt>`+
				`<NtryDtls><TxDtls><Amt Ccy="example">800.00</Amt></TxDtls><TxDtls></TxDtls>`+
				`<TxDtls><Amt Ccy="example">400.00</Amt></TxDtls></NtryDtls></Ntry>`)), "", ReasonFileMalformed, "Amt"},
		"item sum mismatch": {camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn", camtFeedElementXML("Ntfctn", "1", "2026-02-28",
			camtFeedEntryXML("B-1", "1200.00", "CRDT",
				camtTxDetailXML("I-1", "800.00", "CRDT"), camtTxDetailXML("I-2", "300.00", "CRDT")))), "", ReasonFileMalformed, "sum"},
		"item bad indicator": {camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn", camtFeedElementXML("Ntfctn", "1", "2026-02-28",
			camtFeedEntryXML("B-1", "1200.00", "XXXX",
				camtTxDetailXML("I-1", "800.00", ""), camtTxDetailXML("I-2", "400.00", "")))), "", ReasonFileMalformed, "CdtDbtInd"},
		"duplicate reference": {camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn", camtFeedElementXML("Ntfctn", "1", "2026-02-28", validEntry, validEntry)), "/lines", ReasonDuplicateEntryReference, "entry_reference"},
		"non document root":   {`<Envelope xmlns="` + camt054Namespace + `"/>`, "", ReasonFileMalformed, "Document"},
		"unknown family":      {`<Document xmlns="urn:iso:std:iso:20022:tech:xsd:camt.043.001.08"/>`, "", ReasonFileFormatUnknown, "camt.043.001.08"},
		"short version":       {`<Document xmlns="urn:iso:std:iso:20022:tech:xsd:camt.052.001.8"/>`, "", ReasonFileFormatUnknown, "camt.052.001.8"},
		"wrong middle":        {`<Document xmlns="urn:iso:std:iso:20022:tech:xsd:camt.054.002.08"/>`, "", ReasonFileFormatUnknown, "camt.054.002.08"},
	}
	for name, tc := range cases {
		_, err := Parse([]byte(tc.file), 2)
		pointer := tc.pointer
		if pointer == "" {
			pointer = feedXMLPointer
		}
		assertIssue(t, name, err, pointer, tc.reason)
		assertIssueDetail(t, name, err, tc.detail)
	}
}

func TestParseCamtFeedItemReferenceFallbackAndInheritedDirection(t *testing.T) {
	t.Parallel()
	entry := camtFeedEntryXML("B-1", "1200.00", "DBIT",
		`<NtryDtls><TxDtls><Amt Ccy="example">800.00</Amt></TxDtls>`+
			`<TxDtls><Amt Ccy="example">400.00</Amt></TxDtls></NtryDtls>`)
	file := camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn",
		camtFeedElementXML("Ntfctn", "1", "2026-02-28", entry))
	got, err := Parse([]byte(file), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Lines) != 3 || got.Lines[1].EntryReference != "B-1-1" ||
		got.Lines[1].Amount != -80000 || got.Lines[1].ReferenceText != "" {
		t.Fatalf("itemised lines = %+v", got.Lines)
	}
}

func TestParseCamtFeedKeepsSingleTransactionDetail(t *testing.T) {
	t.Parallel()
	entry := camtFeedEntryXML("E-1", "10.00", "CRDT", `<NtryDtls><TxDtls><Amt Ccy="example">10.00</Amt></TxDtls></NtryDtls>`)
	file := camtFeedDocXML("054", "BkToCstmrDbtCdtNtfctn",
		camtFeedElementXML("Ntfctn", "1", "2026-02-28", entry))
	got, err := Parse([]byte(file), 2)
	if err != nil || len(got.Lines) != 1 {
		t.Fatalf("single detail entry = %+v, %v", got, err)
	}
}
