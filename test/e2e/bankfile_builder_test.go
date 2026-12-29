package e2e

import (
	"encoding/xml"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	bankFileIBAN     = "EX00EXAMPLE0000000001"
	bankFileOpenTag  = `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<Document xmlns="`
	bankFileDay      = "2026-12-15"
	camtCredit       = "CRDT"
	camtDebit        = "DBIT"
	camtBookedStatus = "BOOK"
	xmlTagClose      = ">"
)

type paymentFileLine struct {
	Reference                 string
	ValueOn                   string
	AmountMinor               int64
	Text                      string
	CreditorReference         string
	ReturnReasonCode          string
	OriginalReference         string
	OriginalEndToEndReference string
	Status                    string
	Reason                    string
}

func threeCreditLines() []paymentFileLine {
	return []paymentFileLine{
		{
			Reference: "STMT-1", ValueOn: "2026-02-10", AmountMinor: 120000,
			Text: "Example receipt one", CreditorReference: "RF-SMOKE-1",
		},
		{Reference: "STMT-2", ValueOn: "2026-02-11", AmountMinor: 45000, Text: "Example receipt two"},
		{Reference: "STMT-3", ValueOn: "2026-02-12", AmountMinor: 5000, Text: "Example receipt three"},
	}
}

func bankFileAmount(pack *countrypack.Pack, minor int64) string {
	if minor < 0 {
		minor = -minor
	}
	digits := strconv.FormatInt(minor, 10)
	scale := pack.FractionalDigits
	if scale == 0 {
		return digits
	}
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale+1-len(digits)) + digits
	}
	cut := len(digits) - scale
	return digits[:cut] + "." + digits[cut:]
}

func camtIndicator(minor int64) string {
	if minor < 0 {
		return camtDebit
	}
	return camtCredit
}

func fileSequence(sequence int) int {
	if sequence == 0 {
		return 1
	}
	return sequence
}

func fileDay(lines []paymentFileLine, explicit string) string {
	if explicit != "" {
		return explicit
	}
	day := ""
	for _, line := range lines {
		if line.ValueOn > day {
			day = line.ValueOn
		}
	}
	if day == "" {
		return bankFileDay
	}
	return day
}

func fileInstant(day string) string {
	if strings.Contains(day, "T") {
		return day
	}
	return day + "T10:00:00Z"
}

func fileDocument(namespace, body string) []byte {
	return []byte(bankFileOpenTag + namespace + `">` + body + "</Document>\n")
}

func xmlText(value string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(value))
	return b.String()
}

func camtGroupHeader(messageID, createdOn string) string {
	return "<GrpHdr><MsgId>" + xmlText(messageID) + "</MsgId><CreDtTm>" + xmlText(fileInstant(createdOn)) + "</CreDtTm></GrpHdr>"
}

func camtAccountBody(id string, sequence int, createdOn string, pack *countrypack.Pack) string {
	return "<Id>" + xmlText(id) + "</Id><ElctrncSeqNb>" + strconv.Itoa(sequence) + "</ElctrncSeqNb><CreDtTm>" +
		xmlText(fileInstant(createdOn)) + "</CreDtTm>" + camtAccount(pack)
}

func camtAccount(pack *countrypack.Pack) string {
	return "<Acct><Id><IBAN>" + bankFileIBAN + "</IBAN></Id><Ccy>" + xmlText(pack.Currency) + "</Ccy></Acct>"
}

type camtFeedSpec struct {
	Namespace     string
	Container     string
	Element       string
	MessagePrefix string
	ElementPrefix string
	SequenceNo    int
	CreatedOn     string
	Lines         []paymentFileLine
}

func camtFeedDocument(pack *countrypack.Pack, feed camtFeedSpec) []byte {
	sequence := fileSequence(feed.SequenceNo)
	day := fileDay(feed.Lines, feed.CreatedOn)
	seq := strconv.Itoa(sequence)
	var b strings.Builder
	b.WriteString("<" + feed.Container + xmlTagClose)
	b.WriteString(camtGroupHeader(feed.MessagePrefix+seq, day))
	b.WriteString("<" + feed.Element + xmlTagClose)
	b.WriteString(camtAccountBody(feed.ElementPrefix+seq, sequence, day, pack))
	for _, line := range feed.Lines {
		b.WriteString(camtEntryXML(pack, line))
	}
	b.WriteString("</" + feed.Element + "></" + feed.Container + xmlTagClose)
	return fileDocument(feed.Namespace, b.String())
}

func camtEntryXML(pack *countrypack.Pack, line paymentFileLine) string {
	var b strings.Builder
	b.WriteString("<Ntry><NtryRef>" + xmlText(line.Reference) + "</NtryRef><Amt Ccy=\"" +
		xmlText(pack.Currency) + "\">" + bankFileAmount(pack, line.AmountMinor) + "</Amt><CdtDbtInd>" +
		camtIndicator(line.AmountMinor) + "</CdtDbtInd><Sts><Cd>" + camtBookedStatus + "</Cd></Sts><ValDt><Dt>" +
		xmlText(line.ValueOn) + "</Dt></ValDt><AcctSvcrRef>" + xmlText(line.Reference) + "</AcctSvcrRef>")
	if line.Text != "" {
		b.WriteString("<AddtlNtryInf>" + xmlText(line.Text) + "</AddtlNtryInf>")
	}
	writeCamtDetails(&b, line)
	b.WriteString("</Ntry>")
	return b.String()
}

func writeCamtDetails(b *strings.Builder, line paymentFileLine) {
	hasReturn := line.ReturnReasonCode != "" || line.OriginalReference != "" || line.OriginalEndToEndReference != ""
	if !hasReturn && line.CreditorReference == "" {
		return
	}
	b.WriteString("<NtryDtls><TxDtls>")
	if hasReturn {
		writeCamtReturn(b, line)
	}
	if line.CreditorReference != "" {
		b.WriteString("<RmtInf><Strd><CdtrRefInf><Ref>" + xmlText(line.CreditorReference) +
			"</Ref></CdtrRefInf></Strd></RmtInf>")
	}
	b.WriteString("</TxDtls></NtryDtls>")
}

func writeCamtReturn(b *strings.Builder, line paymentFileLine) {
	b.WriteString("<RtrInf>")
	if line.ReturnReasonCode != "" {
		b.WriteString("<Rsn><Cd>" + xmlText(line.ReturnReasonCode) + "</Cd></Rsn>")
	}
	if line.OriginalReference != "" {
		b.WriteString("<OrgnlNtryRef>" + xmlText(line.OriginalReference) + "</OrgnlNtryRef>")
	}
	if line.OriginalEndToEndReference != "" {
		b.WriteString("<OrgnlEndToEndId>" + xmlText(line.OriginalEndToEndReference) + "</OrgnlEndToEndId>")
	}
	b.WriteString("</RtrInf>")
}
