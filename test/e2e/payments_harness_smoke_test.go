package e2e

import (
	"encoding/xml"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/bankfile"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	smokeFileDay         = "2026-02-28"
	smokeStatusMessageID = "STATUS-1"
	smokeOriginalMessage = "PAIN-1"
)

func TestPaymentsHarnessSmoke(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(newMutableClock(testInstant))
	if err != nil {
		t.Fatalf("load test pack: %v", err)
	}
	assertCastMatchesPack(t, pack)
	assertCamt053Builder(t, pack)
	assertCamt054Builder(t, pack)
	assertCamt052Builder(t, pack)
	assertPain002Builder(t, pack)
}

func assertCamt053Builder(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	lines := threeCreditLines()
	file := camt053Statement(pack, camt053Spec{StatementOn: smokeFileDay, OpeningMinor: 100000, Lines: lines})
	parsed := parseBuiltBankFile(t, pack, file)
	if parsed.Kind != bankfile.KindStatement || parsed.Format != bankfile.FormatCamt053 ||
		parsed.SequenceNo != 1 || parsed.StatementOn != smokeFileDay ||
		parsed.OpeningBalance != 100000 || parsed.ClosingBalance != 270000 {
		t.Fatalf("camt.053 statement = %+v", parsed)
	}
	assertBankFileLines(t, parsed.Lines, lines)
}

func assertCamt054Builder(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	lines := []paymentFileLine{
		{
			Reference: "NTF-1", ValueOn: "2026-02-13", AmountMinor: 120000,
			Text: "Notification receipt", CreditorReference: "RF-NTF-1",
		},
		{
			Reference: "NTF-2", ValueOn: "2026-02-14", AmountMinor: -15000,
			Text: "Returned notification payment", ReturnReasonCode: "AC01",
			OriginalReference: "ORIG-NTF-1", OriginalEndToEndReference: "ORIG-NTF-E2E-1",
		},
	}
	file := camt054Notification(pack, camt054Spec{CreatedOn: smokeFileDay, Lines: lines})
	parsed := parseBuiltBankFile(t, pack, file)
	if parsed.Kind != bankfile.KindNotification || parsed.Format != bankfile.FormatCamt054 ||
		parsed.SequenceNo != 1 || parsed.StatementOn != smokeFileDay ||
		parsed.OpeningBalance != 0 || parsed.ClosingBalance != 0 {
		t.Fatalf("camt.054 notification = %+v", parsed)
	}
	assertBankFileLines(t, parsed.Lines, lines)
}

func assertCamt052Builder(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	lines := []paymentFileLine{
		{Reference: "INT-1", ValueOn: "2026-02-15", AmountMinor: 50000, Text: "Intraday receipt"},
	}
	file := camt052Intraday(pack, camt052Spec{CreatedOn: smokeFileDay, Lines: lines})
	parsed := parseBuiltBankFile(t, pack, file)
	if parsed.Kind != bankfile.KindIntraday || parsed.Format != bankfile.FormatCamt052 ||
		parsed.SequenceNo != 1 || parsed.StatementOn != smokeFileDay ||
		parsed.OpeningBalance != 0 || parsed.ClosingBalance != 0 {
		t.Fatalf("camt.052 report = %+v", parsed)
	}
	assertBankFileLines(t, parsed.Lines, lines)
}

func parseBuiltBankFile(t *testing.T, pack *countrypack.Pack, file []byte) bankfile.Statement {
	t.Helper()
	parsed, err := bankfile.Parse(file, pack.FractionalDigits)
	if err != nil {
		t.Fatalf("parse built bank file: %v\n%s", err, file)
	}
	return parsed
}

func assertBankFileLines(t *testing.T, got []bankfile.Line, want []paymentFileLine) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("bank file lines = %d, want %d", len(got), len(want))
	}
	for i := range want {
		expected := bankfile.Line{
			EntryReference:            want[i].Reference,
			ValueOn:                   want[i].ValueOn,
			Amount:                    want[i].AmountMinor,
			ReferenceText:             want[i].Text,
			CreditorReference:         want[i].CreditorReference,
			ReturnReasonCode:          want[i].ReturnReasonCode,
			OriginalEntryReference:    want[i].OriginalReference,
			OriginalEndToEndReference: want[i].OriginalEndToEndReference,
		}
		if got[i] != expected {
			t.Fatalf("bank file line %d = %+v, want %+v", i, got[i], expected)
		}
	}
}

func assertPain002Builder(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	lines := []paymentFileLine{
		{Reference: "E2E-1", ValueOn: "2026-02-10", AmountMinor: 125000, Status: pain002AcceptedStatus},
		{Reference: "E2E-2", ValueOn: "2026-02-11", AmountMinor: 30050, Status: "RJCT", Reason: "AC04"},
	}
	file := pain002Status(pack, pain002Spec{
		MessageID: smokeStatusMessageID, OriginalMessageID: smokeOriginalMessage, Lines: lines,
	})
	var doc pain002Document
	if err := xml.Unmarshal(file, &doc); err != nil {
		t.Fatalf("decode pain.002: %v\n%s", err, file)
	}
	if doc.XMLName.Space != pain002Namespace || doc.Report.Header.MessageID != smokeStatusMessageID ||
		doc.Report.Original.MessageID != smokeOriginalMessage ||
		doc.Report.Original.MessageName != pain002OriginalMessageName ||
		doc.Report.Original.Status != pain002PartialStatus ||
		doc.Report.Payment.InfoID != smokeOriginalMessage || len(doc.Report.Payment.Statuses) != 2 {
		t.Fatalf("pain.002 document = %+v", doc)
	}
	assertPain002Lines(t, doc.Report.Payment.Statuses, lines, pack)
}

func assertPain002Lines(t *testing.T, got []pain002StatusEntry, want []paymentFileLine, pack *countrypack.Pack) {
	t.Helper()
	for i := range want {
		status := got[i]
		if status.EndToEndID != want[i].Reference || status.Status != pain002StatusCode(want[i].Status) ||
			status.Reason.Code != want[i].Reason || status.Original.Date.Day != want[i].ValueOn ||
			status.Original.Amount.Value.Value != bankFileAmount(pack, want[i].AmountMinor) ||
			status.Original.Amount.Value.Currency != pack.Payments.Payouts.FileCurrency {
			t.Fatalf("pain.002 status %d = %+v, want %+v", i, status, want[i])
		}
	}
}

type pain002Document struct {
	XMLName xml.Name        `xml:"Document"`
	Report  pain002ReportEx `xml:"CstmrPmtStsRpt"`
}

type pain002ReportEx struct {
	Header   pain002HeaderEx   `xml:"GrpHdr"`
	Original pain002OriginalEx `xml:"OrgnlGrpInfAndSts"`
	Payment  pain002PaymentEx  `xml:"OrgnlPmtInfAndSts"`
}

type pain002HeaderEx struct {
	MessageID string `xml:"MsgId"`
}

type pain002OriginalEx struct {
	MessageID   string `xml:"OrgnlMsgId"`
	MessageName string `xml:"OrgnlMsgNmId"`
	Status      string `xml:"GrpSts"`
}

type pain002PaymentEx struct {
	InfoID   string               `xml:"OrgnlPmtInfId"`
	Statuses []pain002StatusEntry `xml:"TxInfAndSts"`
}

type pain002StatusEntry struct {
	EndToEndID string         `xml:"OrgnlEndToEndId"`
	Status     string         `xml:"TxSts"`
	Reason     pain002Reason  `xml:"StsRsnInf"`
	Original   pain002OrigTxn `xml:"OrgnlTxRef"`
}

type pain002Reason struct {
	Code string `xml:"Rsn>Cd"`
}

type pain002OrigTxn struct {
	Amount pain002Amount `xml:"Amt"`
	Date   pain002Date   `xml:"ReqdExctnDt"`
}

type pain002Amount struct {
	Value pain002Instructed `xml:"InstdAmt"`
}

type pain002Instructed struct {
	Value    string `xml:",chardata"`
	Currency string `xml:"Ccy,attr"`
}

type pain002Date struct {
	Day string `xml:"Dt"`
}
