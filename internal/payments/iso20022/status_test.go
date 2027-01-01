package iso20022

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const statusTestNamespace = "urn:iso:std:iso:20022:tech:xsd:pain.002.001.10"

func statusTestDocument(body string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?><Document xmlns="` +
		statusTestNamespace + `"><CstmrPmtStsRpt>` + body + `</CstmrPmtStsRpt></Document>`)
}

func statusTestBody(group, tx string) string {
	return `<GrpHdr><MsgId>STATUS-1</MsgId><CreDtTm>2026-12-15T12:05:00Z</CreDtTm></GrpHdr>` +
		`<OrgnlGrpInfAndSts><OrgnlMsgId>PBT-1</OrgnlMsgId>` +
		`<OrgnlMsgNmId>pain.001.001.09</OrgnlMsgNmId><GrpSts>` + group +
		`</GrpSts></OrgnlGrpInfAndSts><OrgnlPmtInfAndSts><OrgnlPmtInfId>PBT-1</OrgnlPmtInfId>` +
		tx + `</OrgnlPmtInfAndSts>`
}

func TestParseStatusReadsReportAndAliases(t *testing.T) {
	t.Parallel()
	tx := `<TxInfAndSts><OrgnlEndToEndId>RFC-1</OrgnlEndToEndId><TxSts>acsc</TxSts>` +
		`<StsRsnInf><Rsn><Cd>AC04</Cd></Rsn></StsRsnInf></TxInfAndSts>` +
		`<TxInfAndSts><OrgnlEndToEndId>RFC-2</OrgnlEndToEndId><TxSts>PDNG</TxSts></TxInfAndSts>`
	report, err := ParseStatus(statusTestDocument(statusTestBody("accp", tx)))
	if err != nil {
		t.Fatal(err)
	}
	if report.MessageID != "STATUS-1" ||
		!report.CreatedAt.Equal(time.Date(2026, 12, 15, 12, 5, 0, 0, time.UTC)) ||
		report.OriginalMessageID != "PBT-1" || report.OriginalMessage != "pain.001.001.09" ||
		report.GroupStatus != "ACCP" || len(report.Transactions) != 2 {
		t.Fatalf("report = %+v", report)
	}
	first := report.Transactions[0]
	if first.EndToEndID != "RFC-1" || first.Status != "ACSC" || first.Reason != "AC04" {
		t.Fatalf("first transaction = %+v", first)
	}
	if second := report.Transactions[1]; second.EndToEndID != "RFC-2" || second.Status != "PDNG" || second.Reason != "" {
		t.Fatalf("second transaction = %+v", second)
	}
	for _, parse := range []func([]byte) (StatusReport, error){ReadStatus, ReadStatusReport} {
		again, err := parse(statusTestDocument(statusTestBody("ACCP", "")))
		if err != nil || again.OriginalMessageID != "PBT-1" || len(again.Transactions) != 0 {
			t.Fatalf("alias report = %+v, %v", again, err)
		}
	}
}

func TestParseStatusAcceptsEarlierNamespaceAndMultipleGroups(t *testing.T) {
	t.Parallel()
	data := strings.Replace(string(statusTestDocument(statusTestBody("ACCP", ""))),
		statusTestNamespace, "urn:iso:std:iso:20022:tech:xsd:pain.002.001.09", 1)
	data = strings.Replace(data,
		`</OrgnlPmtInfAndSts>`,
		`</OrgnlPmtInfAndSts><OrgnlPmtInfAndSts><OrgnlPmtInfId>PBT-1</OrgnlPmtInfId>`+
			`<TxInfAndSts><OrgnlEndToEndId>RFC-3</OrgnlEndToEndId><TxSts>ACSC</TxSts></TxInfAndSts>`+
			`</OrgnlPmtInfAndSts>`, 1)
	report, err := ParseStatus([]byte(data))
	if err != nil || len(report.Transactions) != 1 ||
		report.Transactions[0].EndToEndID != "RFC-3" {
		t.Fatalf("earlier namespace report = %+v, %v", report, err)
	}
}

func TestParseStatusRejectsMalformedDocuments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		data []byte
	}{
		{"empty", []byte("  ")},
		{"broken xml", []byte("<Document")},
		{"wrong root", []byte(`<Other xmlns="` + statusTestNamespace + `"/>`)},
		{"wrong namespace", []byte(`<Document xmlns="urn:other"/>`)},
		{"trailing content", []byte(string(statusTestDocument(statusTestBody("ACCP", ""))) + `<extra/>`)},
		{"missing message id", statusTestDocument(`<GrpHdr><CreDtTm>2026-12-15T12:05:00Z</CreDtTm></GrpHdr>` +
			`<OrgnlGrpInfAndSts><OrgnlMsgId>PBT-1</OrgnlMsgId><GrpSts>ACCP</GrpSts></OrgnlGrpInfAndSts>`)},
		{"missing created", statusTestDocument(`<GrpHdr><MsgId>STATUS-1</MsgId></GrpHdr>` +
			`<OrgnlGrpInfAndSts><OrgnlMsgId>PBT-1</OrgnlMsgId><GrpSts>ACCP</GrpSts></OrgnlGrpInfAndSts>`)},
		{"bad created", statusTestDocument(`<GrpHdr><MsgId>STATUS-1</MsgId><CreDtTm>today</CreDtTm></GrpHdr>` +
			`<OrgnlGrpInfAndSts><OrgnlMsgId>PBT-1</OrgnlMsgId><GrpSts>ACCP</GrpSts></OrgnlGrpInfAndSts>`)},
		{"missing original", statusTestDocument(`<GrpHdr><MsgId>STATUS-1</MsgId>` +
			`<CreDtTm>2026-12-15T12:05:00Z</CreDtTm></GrpHdr><OrgnlGrpInfAndSts><GrpSts>ACCP</GrpSts></OrgnlGrpInfAndSts>`)},
		{"missing group status", statusTestDocument(`<GrpHdr><MsgId>STATUS-1</MsgId>` +
			`<CreDtTm>2026-12-15T12:05:00Z</CreDtTm></GrpHdr><OrgnlGrpInfAndSts><OrgnlMsgId>PBT-1</OrgnlMsgId></OrgnlGrpInfAndSts>`)},
		{"missing transaction id", statusTestDocument(statusTestBody("ACCP",
			`<TxInfAndSts><TxSts>ACSC</TxSts></TxInfAndSts>`))},
		{"missing transaction status", statusTestDocument(statusTestBody("ACCP",
			`<TxInfAndSts><OrgnlEndToEndId>RFC-1</OrgnlEndToEndId></TxInfAndSts>`))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseStatus(tc.data); !errors.Is(err, ErrStatusMalformed) {
				t.Fatalf("ParseStatus error = %v, want ErrStatusMalformed", err)
			}
		})
	}
}

func TestParseStatusTrimsAndParsesFractionalInstants(t *testing.T) {
	t.Parallel()
	data := statusTestDocument(`<GrpHdr><MsgId> STATUS-1 </MsgId>` +
		`<CreDtTm> 2026-12-15T12:05:00.123456Z </CreDtTm></GrpHdr>` +
		`<OrgnlGrpInfAndSts><OrgnlMsgId> PBT-1 </OrgnlMsgId><GrpSts> ACCP </GrpSts></OrgnlGrpInfAndSts>`)
	report, err := ParseStatus(data)
	if err != nil || report.MessageID != "STATUS-1" || report.OriginalMessageID != "PBT-1" ||
		!report.CreatedAt.Equal(time.Date(2026, 12, 15, 12, 5, 0, 123456000, time.UTC)) {
		t.Fatalf("report = %+v, %v", report, err)
	}
}

func TestStatusRejectsAmbiguousFields(t *testing.T) {
	t.Parallel()
	const amount = `<Amt><InstdAmt Ccy="XXX">1.00</InstdAmt></Amt>`
	for _, extra := range []string{
		`<TxSts>RJCT</TxSts>`, `<OrgnlEndToEndId>RFC-2</OrgnlEndToEndId>`,
		`<OrgnlTxRef>` + amount + amount + `</OrgnlTxRef>`,
	} {
		tx := `<TxInfAndSts><OrgnlEndToEndId>RFC-1</OrgnlEndToEndId><TxSts>ACSC</TxSts>` + extra + `</TxInfAndSts>`
		if _, err := ParseStatus(statusTestDocument(statusTestBody("PART", tx))); !errors.Is(err, ErrStatusMalformed) {
			t.Errorf("accepted ambiguous status %s", extra)
		}
	}
}

func TestStatusInstructedAmountAndCurrency(t *testing.T) {
	t.Parallel()
	tx := `<TxInfAndSts><OrgnlEndToEndId>RFC-1</OrgnlEndToEndId><TxSts>ACSC</TxSts>` +
		`<OrgnlTxRef><Amt><InstdAmt Ccy="XXX"> 10.50 </InstdAmt></Amt></OrgnlTxRef></TxInfAndSts>`
	data := statusTestDocument(statusTestBody("PART", tx))
	for _, ns := range []string{statusReportNamespaceV9, statusReportNamespaceV10} {
		report, err := ParseStatus([]byte(strings.Replace(string(data), statusTestNamespace, ns, 1)))
		if err != nil || len(report.Transactions) != 1 {
			t.Fatalf("report = %+v, %v", report, err)
		}
		amount := report.Transactions[0].Amount
		if amount == nil || amount.Currency != testCurrency || amount.Value != "10.50" {
			t.Errorf("amount = %+v", amount)
		}
	}
}

func TestFileCurrency(t *testing.T) {
	t.Parallel()
	file, err := Write(testBatch())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := FileCurrency(file); err != nil || got != testCurrency {
		t.Fatalf("currency = %q, %v", got, err)
	}
	for _, data := range []string{"<", `<Document xmlns="urn:iso:std:iso:20022:tech:xsd:pain.001.001.09"/>`} {
		if got, err := FileCurrency([]byte(data)); err == nil {
			t.Errorf("invalid file currency = %q", got)
		}
	}
}
