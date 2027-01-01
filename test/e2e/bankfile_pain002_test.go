package e2e

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	pain002Namespace           = "urn:iso:std:iso:20022:tech:xsd:pain.002.001.10"
	pain002DefaultMessageID    = "EXAMPLE-PAIN002-001"
	pain002DefaultOriginalID   = "EXAMPLE-PAIN001-001"
	pain002OriginalMessageName = "pain.001.001.09"
	pain002AcceptedStatus      = "ACCP"
	pain002PartialStatus       = "PART"
)

type pain002Spec struct {
	MessageID         string
	CreatedOn         string
	OriginalMessageID string
	GroupStatus       string
	Lines             []paymentFileLine
}

func pain002Status(pack *countrypack.Pack, spec pain002Spec) []byte {
	messageID := spec.MessageID
	if messageID == "" {
		messageID = pain002DefaultMessageID
	}
	originalID := spec.OriginalMessageID
	if originalID == "" {
		originalID = pain002DefaultOriginalID
	}
	group := spec.GroupStatus
	if group == "" {
		group = pain002GroupStatus(spec.Lines)
	}
	day := fileDay(spec.Lines, spec.CreatedOn)
	var b strings.Builder
	b.WriteString("<CstmrPmtStsRpt><GrpHdr><MsgId>" + xmlText(messageID) + "</MsgId><CreDtTm>" +
		xmlText(fileInstant(day)) + "</CreDtTm></GrpHdr><OrgnlGrpInfAndSts><OrgnlMsgId>" + xmlText(originalID) +
		"</OrgnlMsgId><OrgnlMsgNmId>" + pain002OriginalMessageName + "</OrgnlMsgNmId><GrpSts>" +
		xmlText(group) + "</GrpSts></OrgnlGrpInfAndSts><OrgnlPmtInfAndSts><OrgnlPmtInfId>" +
		xmlText(originalID) + "</OrgnlPmtInfId>")
	for _, line := range spec.Lines {
		writePain002Line(&b, pack, line)
	}
	b.WriteString("</OrgnlPmtInfAndSts></CstmrPmtStsRpt>")
	return fileDocument(pain002Namespace, b.String())
}

func pain002GroupStatus(lines []paymentFileLine) string {
	if len(lines) == 0 {
		return pain002AcceptedStatus
	}
	first := pain002StatusCode(lines[0].Status)
	for _, line := range lines[1:] {
		if pain002StatusCode(line.Status) != first {
			return pain002PartialStatus
		}
	}
	return first
}

func pain002StatusCode(status string) string {
	if status == "" {
		return pain002AcceptedStatus
	}
	return status
}

func writePain002Line(b *strings.Builder, pack *countrypack.Pack, line paymentFileLine) {
	b.WriteString("<TxInfAndSts><OrgnlEndToEndId>" + xmlText(line.Reference) + "</OrgnlEndToEndId><TxSts>" +
		xmlText(pain002StatusCode(line.Status)) + "</TxSts>")
	if line.Reason != "" {
		b.WriteString("<StsRsnInf><Rsn><Cd>" + xmlText(line.Reason) + "</Cd></Rsn></StsRsnInf>")
	}
	b.WriteString("<OrgnlTxRef>")
	if line.AmountMinor != 0 {
		b.WriteString("<Amt><InstdAmt Ccy=\"" + xmlText(pack.Payments.Payouts.FileCurrency) + "\">" +
			bankFileAmount(pack, line.AmountMinor) + "</InstdAmt></Amt>")
	}
	if line.ValueOn != "" {
		b.WriteString("<ReqdExctnDt><Dt>" + xmlText(line.ValueOn) + "</Dt></ReqdExctnDt>")
	}
	b.WriteString("</OrgnlTxRef></TxInfAndSts>")
}
