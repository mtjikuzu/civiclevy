package bankfile

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	camt053NamespacePrefix = "urn:iso:std:iso:20022:tech:xsd:camt.053.001."
	statementXMLPrefix     = "statement XML "
	entryPrefix            = "entry "
)

type camtDocument struct {
	XMLName       xml.Name
	StatementRoot camtStatementRoot `xml:"BkToCstmrStmt"`
}

type camtStatementRoot struct {
	Statements []camtStatement `xml:"Stmt"`
}

type camtStatement struct {
	ID                       string        `xml:"Id"`
	ElectronicSequenceNumber string        `xml:"ElctrncSeqNb"`
	CreationDateTime         string        `xml:"CreDtTm"`
	Balances                 []camtBalance `xml:"Bal"`
	Entries                  []camtEntry   `xml:"Ntry"`
}

type camtBalance struct {
	Type                 camtBalanceType `xml:"Tp"`
	Amount               camtAmount      `xml:"Amt"`
	CreditDebitIndicator string          `xml:"CdtDbtInd"`
	Date                 camtDateChoice  `xml:"Dt"`
}

type camtBalanceType struct {
	CodeOrProprietary camtCodeOrProprietary `xml:"CdOrPrtry"`
}

type camtCodeOrProprietary struct {
	Code string `xml:"Cd"`
}

type camtAmount struct {
	Value    string `xml:",chardata"`
	Currency string `xml:"Ccy,attr"`
}

type camtDateChoice struct {
	Date     string `xml:"Dt"`
	DateTime string `xml:"DtTm"`
}

type camtEntry struct {
	Reference                string            `xml:"NtryRef"`
	Amount                   camtAmount        `xml:"Amt"`
	CreditDebitIndicator     string            `xml:"CdtDbtInd"`
	Status                   camtStatus        `xml:"Sts"`
	BookingDate              camtDateChoice    `xml:"BookgDt"`
	ValueDate                camtDateChoice    `xml:"ValDt"`
	AccountServicerReference string            `xml:"AcctSvcrRef"`
	AdditionalInfo           string            `xml:"AddtlNtryInf"`
	Details                  []camtEntryDetail `xml:"NtryDtls"`
}

type camtStatus struct {
	Code string `xml:"Cd"`
}

type camtEntryDetail struct {
	Transactions []camtTransactionDetail `xml:"TxDtls"`
}

type camtTransactionDetail struct {
	References     camtReferences `xml:"Refs"`
	AdditionalInfo string         `xml:"AddtlTxInf"`
	Remittance     camtRemittance `xml:"RmtInf"`
}

type camtReferences struct {
	InstructionID string `xml:"InstrId"`
	EndToEndID    string `xml:"EndToEndId"`
	TransactionID string `xml:"TxId"`
	MessageID     string `xml:"MsgId"`
}

type camtRemittance struct {
	Unstructured []string `xml:"Ustrd"`
}

// ParseXML reads a booked end-of-day bank statement in the ISO 20022 camt.053
// format at the pack money scale. Opening and closing balances must be the
// booked balance types and the booked entries must move the opening balance to
// the closing balance.
func ParseXML(data []byte, scale int) (Statement, error) {
	trimmed := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	var doc camtDocument
	if err := xml.Unmarshal(trimmed, &doc); err != nil {
		return Statement{}, issue(pointerFile, ReasonFileMalformed, "statement XML is not well formed: "+err.Error())
	}
	if !statementNamespace(doc.XMLName.Space) {
		return Statement{}, issue(pointerFile, ReasonFileFormatUnknown,
			fmt.Sprintf("statement XML namespace %q is not a supported camt.053 namespace", doc.XMLName.Space))
	}
	if doc.XMLName.Local != "Document" {
		return Statement{}, issue(pointerFile, ReasonFileMalformed,
			"statement XML root element must be Document, not "+doc.XMLName.Local)
	}
	if len(doc.StatementRoot.Statements) != 1 {
		return Statement{}, issue(pointerFile, ReasonFileMalformed,
			"statement XML must contain exactly one BkToCstmrStmt/Stmt element")
	}
	result, err := parseCamtStatement(doc.StatementRoot.Statements[0], scale)
	if err != nil {
		return Statement{}, err
	}
	if err := uniqueReferences(result.Lines); err != nil {
		return Statement{}, err
	}
	if err := result.check(); err != nil {
		return Statement{}, err
	}
	return result, nil
}

func statementNamespace(space string) bool {
	version, ok := strings.CutPrefix(space, camt053NamespacePrefix)
	if !ok || len(version) != 2 {
		return false
	}
	return version[0] >= '0' && version[0] <= '9' && version[1] >= '0' && version[1] <= '9'
}

func parseCamtStatement(statement camtStatement, scale int) (Statement, error) {
	sequence, err := strconv.ParseInt(strings.TrimSpace(statement.ElectronicSequenceNumber), 10, 32)
	if err != nil || sequence < 1 {
		return Statement{}, issue(pointerFile, ReasonFileMalformed,
			"statement XML ElctrncSeqNb must be a positive integer")
	}
	opening, closing, closingDate, err := parseCamtBalances(statement.Balances, scale)
	if err != nil {
		return Statement{}, err
	}
	statementOn, err := camtStatementDate(closingDate, statement.CreationDateTime)
	if err != nil {
		return Statement{}, err
	}
	lines, err := parseCamtEntries(statement.Entries, scale)
	if err != nil {
		return Statement{}, err
	}
	return Statement{
		SequenceNo: int(sequence), StatementOn: statementOn,
		OpeningBalance: opening, ClosingBalance: closing, Lines: lines,
	}, nil
}

type camtBalanceValue struct {
	minor int64
	date  camtDateChoice
	found bool
}

func parseCamtBalances(balances []camtBalance, scale int) (int64, int64, camtDateChoice, error) {
	var opening, closing camtBalanceValue
	for _, balance := range balances {
		code := strings.TrimSpace(balance.Type.CodeOrProprietary.Code)
		label := camtBalanceLabel(code)
		if label == "" {
			continue
		}
		value, err := readCamtBalance(balance, code, label, scale)
		if err != nil {
			return 0, 0, camtDateChoice{}, err
		}
		isOpening := code == "OPBD"
		existing := closing
		if isOpening {
			existing = opening
		}
		if existing.found {
			return 0, 0, camtDateChoice{}, issue(pointerFile, ReasonFileMalformed,
				"statement XML has more than one "+label+" Bal with Tp/CdOrPrtry/Cd "+code)
		}
		if isOpening {
			opening = value
		} else {
			closing = value
		}
	}
	if !opening.found {
		return 0, 0, camtDateChoice{}, issue(pointerFile, ReasonFileMalformed,
			"statement XML is missing the opening balance element Bal with Tp/CdOrPrtry/Cd OPBD")
	}
	if !closing.found {
		return 0, 0, camtDateChoice{}, issue(pointerFile, ReasonFileMalformed,
			"statement XML is missing the closing balance element Bal with Tp/CdOrPrtry/Cd CLBD")
	}
	return opening.minor, closing.minor, closing.date, nil
}

func camtBalanceLabel(code string) string {
	switch code {
	case "OPBD":
		return "opening balance"
	case "CLBD":
		return "closing balance"
	}
	return ""
}

func readCamtBalance(balance camtBalance, code, label string, scale int) (camtBalanceValue, error) {
	minor, detail := camtSignedAmount(balance.Amount, balance.CreditDebitIndicator, label+" "+code, scale)
	if detail != "" {
		return camtBalanceValue{}, issue(pointerFile, ReasonFileMalformed, statementXMLPrefix+detail)
	}
	return camtBalanceValue{minor: minor, date: balance.Date, found: true}, nil
}

func camtSignedAmount(amount camtAmount, indicator, element string, scale int) (int64, string) {
	minor, err := parseMoney(amount.Value, scale)
	if err != nil {
		return 0, element + " element Amt must be a decimal at the pack scale"
	}
	switch strings.TrimSpace(indicator) {
	case "CRDT":
		return minor, ""
	case "DBIT":
		return -minor, ""
	default:
		return 0, element + " element CdtDbtInd must be CRDT or DBIT"
	}
}

func camtStatementDate(closing camtDateChoice, creation string) (string, error) {
	var candidates []string
	for _, value := range []string{closing.Date, closing.DateTime, creation} {
		if text := strings.TrimSpace(value); text != "" {
			candidates = append(candidates, text)
		}
	}
	for _, candidate := range candidates {
		if day, err := parseCamtDate(candidate); err == nil {
			return day, nil
		}
	}
	if len(candidates) == 0 {
		return "", issue(pointerFile, ReasonFileMalformed,
			"statement XML is missing the statement date element Stmt/CreDtTm or closing balance Bal/Dt")
	}
	return "", issue(pointerFile, ReasonFileMalformed,
		"statement XML element Stmt/CreDtTm must be a date in YYYY-MM-DD or ISO 8601 date-time format")
}

func parseCamtEntries(entries []camtEntry, scale int) ([]Line, error) {
	lines := make([]Line, 0, len(entries))
	for _, entry := range entries {
		if status := strings.TrimSpace(entry.Status.Code); status != "" && status != "BOOK" {
			continue
		}
		reference := camtEntryReference(entry)
		if reference == "" {
			return nil, issue(pointerFile, ReasonFileMalformed,
				"statement XML booked entry is missing element NtryRef or AcctSvcrRef")
		}
		valueOn, detail := camtEntryDate(entry.ValueDate, entry.BookingDate, reference)
		if detail != "" {
			return nil, issue(pointerFile, ReasonFileMalformed, statementXMLPrefix+detail)
		}
		amount, detail := camtSignedAmount(entry.Amount, entry.CreditDebitIndicator, entryPrefix+reference, scale)
		if detail != "" {
			return nil, issue(pointerFile, ReasonFileMalformed, statementXMLPrefix+detail)
		}
		lines = append(lines, Line{
			EntryReference: reference, ValueOn: valueOn,
			Amount: amount, ReferenceText: camtEntryText(entry),
		})
	}
	return lines, nil
}

func camtEntryReference(entry camtEntry) string {
	candidates := []string{entry.Reference, entry.AccountServicerReference}
	for _, detail := range entry.Details {
		for _, transaction := range detail.Transactions {
			candidates = append(candidates,
				transaction.References.EndToEndID, transaction.References.TransactionID,
				transaction.References.InstructionID, transaction.References.MessageID)
		}
	}
	for _, candidate := range candidates {
		if reference := strings.TrimSpace(candidate); reference != "" {
			return reference
		}
	}
	return ""
}

func camtEntryText(entry camtEntry) string {
	if text := strings.TrimSpace(entry.AdditionalInfo); text != "" {
		return text
	}
	for _, detail := range entry.Details {
		for _, transaction := range detail.Transactions {
			if text := camtTransactionText(transaction); text != "" {
				return text
			}
		}
	}
	return ""
}

func camtTransactionText(transaction camtTransactionDetail) string {
	if text := strings.TrimSpace(transaction.AdditionalInfo); text != "" {
		return text
	}
	var parts []string
	for _, part := range transaction.Remittance.Unstructured {
		if text := strings.TrimSpace(part); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, " ")
}

func camtEntryDate(valueDate, bookingDate camtDateChoice, reference string) (string, string) {
	for _, choice := range []camtDateChoice{valueDate, bookingDate} {
		for _, value := range []string{choice.Date, choice.DateTime} {
			text := strings.TrimSpace(value)
			if text == "" {
				continue
			}
			day, err := parseCamtDate(text)
			if err != nil {
				return "", entryPrefix + reference + " element ValDt must be a date in YYYY-MM-DD or ISO 8601 date-time format"
			}
			return day, ""
		}
	}
	return "", entryPrefix + reference + " is missing element ValDt or BookgDt"
}

func parseCamtDate(text string) (string, error) {
	for _, layout := range []string{time.DateOnly, time.RFC3339, "2006-01-02T15:04:05"} {
		if day, err := time.Parse(layout, text); err == nil {
			return day.Format(time.DateOnly), nil
		}
	}
	return "", fmt.Errorf("invalid date %q", text)
}
