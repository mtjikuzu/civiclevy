package e2e

import (
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const camt053Namespace = "urn:iso:std:iso:20022:tech:xsd:camt.053.001.08"

type camt053Spec struct {
	SequenceNo   int
	StatementOn  string
	OpeningMinor int64
	Lines        []paymentFileLine
}

func camt053Statement(pack *countrypack.Pack, spec camt053Spec) []byte {
	sequence := fileSequence(spec.SequenceNo)
	day := fileDay(spec.Lines, spec.StatementOn)
	closing := spec.OpeningMinor
	for _, line := range spec.Lines {
		closing += line.AmountMinor
	}
	seq := strconv.Itoa(sequence)
	var b strings.Builder
	b.WriteString("<BkToCstmrStmt>")
	b.WriteString(camtGroupHeader("EXAMPLE-CAMT053-"+seq, day))
	b.WriteString("<Stmt>")
	b.WriteString(camtAccountBody("EXAMPLE-STMT-"+seq, sequence, day, pack))
	b.WriteString(camtBalanceXML(pack, "OPBD", spec.OpeningMinor, day))
	b.WriteString(camtBalanceXML(pack, "CLBD", closing, day))
	for _, line := range spec.Lines {
		b.WriteString(camtEntryXML(pack, line))
	}
	b.WriteString("</Stmt></BkToCstmrStmt>")
	return fileDocument(camt053Namespace, b.String())
}

func camtBalanceXML(pack *countrypack.Pack, code string, minor int64, day string) string {
	return "<Bal><Tp><CdOrPrtry><Cd>" + code + "</Cd></CdOrPrtry></Tp><Amt Ccy=\"" +
		xmlText(pack.Currency) + "\">" + bankFileAmount(pack, minor) + "</Amt><CdtDbtInd>" +
		camtIndicator(minor) + "</CdtDbtInd><Dt><Dt>" + xmlText(day) + "</Dt></Dt></Bal>"
}
