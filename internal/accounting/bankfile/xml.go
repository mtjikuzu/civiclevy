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
	camtNamespacePrefix = "urn:iso:std:iso:20022:tech:xsd:camt."
	entryPrefix         = "entry "
)

type camtDocument053 struct {
	XMLName       xml.Name
	StatementRoot camtStatementRoot `xml:"BkToCstmrStmt"`
}

type camtDocument054 struct {
	XMLName          xml.Name
	NotificationRoot camtNotificationRoot `xml:"BkToCstmrDbtCdtNtfctn"`
}

type camtDocument052 struct {
	XMLName    xml.Name
	ReportRoot camtReportRoot `xml:"BkToCstmrAcctRpt"`
}

type camtStatementRoot struct {
	Statements []camtStatement `xml:"Stmt"`
}

type camtNotificationRoot struct {
	Notifications []camtNotification `xml:"Ntfctn"`
}

type camtReportRoot struct {
	Reports []camtReport `xml:"Rpt"`
}

type camtStatement struct {
	ID                       string        `xml:"Id"`
	ElectronicSequenceNumber string        `xml:"ElctrncSeqNb"`
	CreationDateTime         string        `xml:"CreDtTm"`
	Balances                 []camtBalance `xml:"Bal"`
	Entries                  []camtEntry   `xml:"Ntry"`
}

type camtNotification struct {
	ID                       string      `xml:"Id"`
	ElectronicSequenceNumber string      `xml:"ElctrncSeqNb"`
	CreationDateTime         string      `xml:"CreDtTm"`
	Entries                  []camtEntry `xml:"Ntry"`
}

type camtReport struct {
	ID                       string      `xml:"Id"`
	ElectronicSequenceNumber string      `xml:"ElctrncSeqNb"`
	CreationDateTime         string      `xml:"CreDtTm"`
	Entries                  []camtEntry `xml:"Ntry"`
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
	Reference                string                `xml:"NtryRef"`
	OriginalEntryReference   string                `xml:"OrgnlNtryRef"`
	OriginalEndToEndID       string                `xml:"OrgnlEndToEndId"`
	Amount                   camtAmount            `xml:"Amt"`
	CreditDebitIndicator     string                `xml:"CdtDbtInd"`
	Status                   camtStatus            `xml:"Sts"`
	BookingDate              camtDateChoice        `xml:"BookgDt"`
	ValueDate                camtDateChoice        `xml:"ValDt"`
	AccountServicerReference string                `xml:"AcctSvcrRef"`
	AdditionalInfo           string                `xml:"AddtlNtryInf"`
	ReturnInformation        camtReturnInformation `xml:"RtrInf"`
	Details                  []camtEntryDetail     `xml:"NtryDtls"`
}

type camtStatus struct {
	Code string `xml:"Cd"`
}

type camtEntryDetail struct {
	Transactions []camtTransactionDetail `xml:"TxDtls"`
}

type camtTransactionDetail struct {
	Amount                 camtAmount            `xml:"Amt"`
	CreditDebitIndicator   string                `xml:"CdtDbtInd"`
	References             camtReferences        `xml:"Refs"`
	AdditionalInfo         string                `xml:"AddtlTxInf"`
	Remittance             camtRemittance        `xml:"RmtInf"`
	ReturnInformation      camtReturnInformation `xml:"RtrInf"`
	OriginalEntryReference string                `xml:"OrgnlNtryRef"`
	OriginalEndToEndID     string                `xml:"OrgnlEndToEndId"`
}

type camtReferences struct {
	AccountServicerReference string `xml:"AcctSvcrRef"`
	InstructionID            string `xml:"InstrId"`
	EndToEndID               string `xml:"EndToEndId"`
	TransactionID            string `xml:"TxId"`
	MessageID                string `xml:"MsgId"`
}

type camtRemittance struct {
	Unstructured []string                  `xml:"Ustrd"`
	Structured   []camtStructuredRemitInfo `xml:"Strd"`
}

type camtStructuredRemitInfo struct {
	CreditorReferenceInformation camtCreditorReferenceInformation `xml:"CdtrRefInf"`
}

type camtCreditorReferenceInformation struct {
	Reference string `xml:"Ref"`
}

type camtReturnInformation struct {
	Reason                 camtReturnReason `xml:"Rsn"`
	OriginalEntryReference string           `xml:"OrgnlNtryRef"`
	OriginalEndToEndID     string           `xml:"OrgnlEndToEndId"`
}

type camtReturnReason struct {
	Code string `xml:"Cd"`
}

// ParseXML reads an ISO 20022 camt.052 intraday report, camt.053 end-of-day
// statement or camt.054 debit and credit notification at the pack money scale.
// Only statements carry balances and must reconcile them with their entries.
func ParseXML(data []byte, scale int) (Statement, error) {
	trimmed := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	var root struct{ XMLName xml.Name }
	if err := xml.Unmarshal(trimmed, &root); err != nil {
		return Statement{}, issue(pointerFile, ReasonFileMalformed, "statement XML is not well formed: "+err.Error())
	}
	family, ok := camtNamespaceFamily(root.XMLName.Space)
	if !ok {
		return Statement{}, issue(pointerFile, ReasonFileFormatUnknown,
			fmt.Sprintf("statement XML namespace %q is not a supported camt.052, camt.053 or camt.054 namespace", root.XMLName.Space))
	}
	if root.XMLName.Local != "Document" {
		return Statement{}, issue(pointerFile, ReasonFileMalformed,
			"statement XML root element must be Document, not "+root.XMLName.Local)
	}
	switch family {
	case "052":
		return parseCamt052XML(trimmed, scale)
	case "054":
		return parseCamt054XML(trimmed, scale)
	default:
		return parseCamt053XML(trimmed, scale)
	}
}

func camtNamespaceFamily(space string) (string, bool) {
	rest, ok := strings.CutPrefix(space, camtNamespacePrefix)
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, ".")
	if len(parts) != 3 || parts[1] != "001" || len(parts[2]) != 2 || !camtDigits(parts[2]) {
		return "", false
	}
	switch parts[0] {
	case "052", "053", "054":
		return parts[0], true
	}
	return "", false
}

func camtDigits(text string) bool {
	for i := range len(text) {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}

func parseCamt053XML(data []byte, scale int) (Statement, error) {
	var doc camtDocument053
	if err := xml.Unmarshal(data, &doc); err != nil {
		return Statement{}, issue(pointerFile, ReasonFileMalformed, "statement XML is not well formed: "+err.Error())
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

func parseCamt054XML(data []byte, scale int) (Statement, error) {
	var doc camtDocument054
	if err := xml.Unmarshal(data, &doc); err != nil {
		return Statement{}, issue(pointerFile, ReasonFileMalformed, "notification XML is not well formed: "+err.Error())
	}
	if len(doc.NotificationRoot.Notifications) != 1 {
		return Statement{}, issue(pointerFile, ReasonFileMalformed,
			"notification XML must contain exactly one BkToCstmrDbtCdtNtfctn/Ntfctn element")
	}
	notification := doc.NotificationRoot.Notifications[0]
	return parseCamtFeed(notification.ElectronicSequenceNumber, notification.CreationDateTime,
		notification.Entries, KindNotification, scale)
}

func parseCamt052XML(data []byte, scale int) (Statement, error) {
	var doc camtDocument052
	if err := xml.Unmarshal(data, &doc); err != nil {
		return Statement{}, issue(pointerFile, ReasonFileMalformed, "report XML is not well formed: "+err.Error())
	}
	if len(doc.ReportRoot.Reports) != 1 {
		return Statement{}, issue(pointerFile, ReasonFileMalformed,
			"report XML must contain exactly one BkToCstmrAcctRpt/Rpt element")
	}
	report := doc.ReportRoot.Reports[0]
	return parseCamtFeed(report.ElectronicSequenceNumber, report.CreationDateTime,
		report.Entries, KindIntraday, scale)
}

func parseCamtFeed(sequenceText, creation string, entries []camtEntry, kind string, scale int) (Statement, error) {
	label := xmlLabel(kind)
	sequence, err := camtSequence(sequenceText, label)
	if err != nil {
		return Statement{}, err
	}
	lines, err := parseCamtEntries(entries, scale, label)
	if err != nil {
		return Statement{}, err
	}
	statementOn, err := camtFeedDate(creation, lines, label)
	if err != nil {
		return Statement{}, err
	}
	if err := uniqueReferences(lines); err != nil {
		return Statement{}, err
	}
	return Statement{Kind: kind, SequenceNo: int(sequence), StatementOn: statementOn, Lines: lines}, nil
}

func xmlLabel(kind string) string {
	switch kind {
	case KindNotification:
		return "notification XML "
	case KindIntraday:
		return "report XML "
	default:
		return "statement XML "
	}
}

func camtSequence(text, label string) (int64, error) {
	sequence, err := strconv.ParseInt(strings.TrimSpace(text), 10, 32)
	if err != nil || sequence < 1 {
		return 0, issue(pointerFile, ReasonFileMalformed, label+"ElctrncSeqNb must be a positive integer")
	}
	return sequence, nil
}

func camtFeedDate(creation string, lines []Line, label string) (string, error) {
	if text := strings.TrimSpace(creation); text != "" {
		day, err := parseCamtDate(text)
		if err != nil {
			return "", issue(pointerFile, ReasonFileMalformed,
				label+"element CreDtTm must be a date in YYYY-MM-DD or ISO 8601 date-time format")
		}
		return day, nil
	}
	if len(lines) > 0 {
		return lines[0].ValueOn, nil
	}
	return "", issue(pointerFile, ReasonFileMalformed, label+"is missing the date element CreDtTm")
}

func parseCamtStatement(statement camtStatement, scale int) (Statement, error) {
	label := xmlLabel(KindStatement)
	sequence, err := camtSequence(statement.ElectronicSequenceNumber, label)
	if err != nil {
		return Statement{}, err
	}
	opening, closing, closingDate, err := parseCamtBalances(statement.Balances, scale)
	if err != nil {
		return Statement{}, err
	}
	statementOn, err := camtStatementDate(closingDate, statement.CreationDateTime)
	if err != nil {
		return Statement{}, err
	}
	lines, err := parseCamtEntries(statement.Entries, scale, label)
	if err != nil {
		return Statement{}, err
	}
	return Statement{
		Kind: KindStatement, SequenceNo: int(sequence), StatementOn: statementOn,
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
		return camtBalanceValue{}, issue(pointerFile, ReasonFileMalformed, xmlLabel(KindStatement)+detail)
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

func parseCamtEntries(entries []camtEntry, scale int, label string) ([]Line, error) {
	lines := make([]Line, 0, len(entries))
	for _, entry := range entries {
		if status := strings.TrimSpace(entry.Status.Code); status != "" && status != "BOOK" {
			continue
		}
		entryLines, err := parseCamtEntry(entry, scale, label)
		if err != nil {
			return nil, err
		}
		lines = append(lines, entryLines...)
	}
	return lines, nil
}

func parseCamtEntry(entry camtEntry, scale int, label string) ([]Line, error) {
	transactions, isBatch := camtItemTransactions(entry)
	reference := camtEntryReference(entry)
	if isBatch {
		reference = camtEntryLevelReference(entry)
		if reference == "" {
			return nil, issue(pointerFile, ReasonFileMalformed,
				label+"batch entry is missing element NtryRef or AcctSvcrRef")
		}
	}
	if reference == "" {
		return nil, issue(pointerFile, ReasonFileMalformed,
			label+"booked entry is missing element NtryRef or AcctSvcrRef")
	}
	valueOn, detail := camtEntryDate(entry.ValueDate, entry.BookingDate, reference)
	if detail != "" {
		return nil, issue(pointerFile, ReasonFileMalformed, label+detail)
	}
	amount, detail := camtSignedAmount(entry.Amount, entry.CreditDebitIndicator, entryPrefix+reference, scale)
	if detail != "" {
		return nil, issue(pointerFile, ReasonFileMalformed, label+detail)
	}
	text := camtEntryText(entry)
	creditorReference := camtEntryCreditorReference(entry)
	returned := camtEntryReturn(entry)
	if isBatch {
		creditorReference = ""
		returned = camtEntryLevelReturn(entry)
	}
	lines := []Line{{
		EntryReference: reference, ValueOn: valueOn, Amount: amount, ReferenceText: text,
		CreditorReference: creditorReference,
		ReturnReasonCode:  returned.reasonCode, OriginalEntryReference: returned.originalEntry,
		OriginalEndToEndReference: returned.originalEndToEnd,
	}}
	if !isBatch {
		return lines, nil
	}
	batch := camtBatch{reference: reference, valueOn: valueOn, text: text,
		indicator: strings.TrimSpace(entry.CreditDebitIndicator), scale: scale, label: label}
	items, err := parseCamtItems(transactions, batch)
	if err != nil {
		return nil, err
	}
	if err := checkCamtItemTotal(items, amount, reference, label); err != nil {
		return nil, err
	}
	return append(lines, items...), nil
}

// An entry is a batch only when the file lists at least two itemised
// transactions with their own amounts. A single transaction detail describes
// one entry and does not split it.
func camtItemTransactions(entry camtEntry) ([]camtTransactionDetail, bool) {
	var all []camtTransactionDetail
	itemised := 0
	for _, detail := range entry.Details {
		for _, transaction := range detail.Transactions {
			all = append(all, transaction)
			if strings.TrimSpace(transaction.Amount.Value) != "" {
				itemised++
			}
		}
	}
	if itemised < 2 {
		return nil, false
	}
	return all, true
}

type camtBatch struct {
	reference string
	valueOn   string
	text      string
	indicator string
	scale     int
	label     string
}

func parseCamtItems(transactions []camtTransactionDetail, batch camtBatch) ([]Line, error) {
	items := make([]Line, 0, len(transactions))
	for index, transaction := range transactions {
		item, err := parseCamtItem(transaction, index+1, batch)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func parseCamtItem(transaction camtTransactionDetail, index int, batch camtBatch) (Line, error) {
	if strings.TrimSpace(transaction.Amount.Value) == "" {
		return Line{}, issue(pointerFile, ReasonFileMalformed,
			batch.label+entryPrefix+batch.reference+" transaction detail is missing element Amt")
	}
	indicator := strings.TrimSpace(transaction.CreditDebitIndicator)
	if indicator == "" {
		indicator = batch.indicator
	}
	amount, detail := camtSignedAmount(transaction.Amount, indicator,
		entryPrefix+batch.reference+" TxDtls", batch.scale)
	if detail != "" {
		return Line{}, issue(pointerFile, ReasonFileMalformed, batch.label+detail)
	}
	text := camtTransactionText(transaction)
	if text == "" {
		text = batch.text
	}
	returned := camtTransactionReturn(transaction)
	return Line{
		EntryReference: camtTransactionReference(transaction, batch.reference, index),
		ValueOn:        batch.valueOn, Amount: amount, ReferenceText: text,
		CreditorReference: camtTransactionCreditorReference(transaction),
		ReturnReasonCode:  returned.reasonCode, OriginalEntryReference: returned.originalEntry,
		OriginalEndToEndReference: returned.originalEndToEnd,
		BatchEntryReference:       batch.reference,
	}, nil
}

func camtTransactionReference(transaction camtTransactionDetail, batchReference string, index int) string {
	for _, candidate := range []string{
		transaction.References.EndToEndID, transaction.References.TransactionID,
		transaction.References.InstructionID, transaction.References.MessageID,
	} {
		if reference := strings.TrimSpace(candidate); reference != "" {
			return reference
		}
	}
	return fmt.Sprintf("%s-%d", batchReference, index)
}

func checkCamtItemTotal(items []Line, batchAmount int64, reference, label string) error {
	var total int64
	for _, item := range items {
		var ok bool
		if total, ok = addChecked(total, item.Amount); !ok {
			return issue(pointerFile, ReasonFileMalformed,
				label+entryPrefix+reference+" item amounts exceed the supported range")
		}
	}
	if total != batchAmount {
		return issue(pointerFile, ReasonFileMalformed,
			label+entryPrefix+reference+" item amounts must sum to the entry amount")
	}
	return nil
}

func camtEntryLevelReference(entry camtEntry) string {
	for _, candidate := range []string{entry.Reference, entry.AccountServicerReference} {
		if reference := strings.TrimSpace(candidate); reference != "" {
			return reference
		}
	}
	return ""
}

func camtEntryReference(entry camtEntry) string {
	if reference := camtEntryLevelReference(entry); reference != "" {
		return reference
	}
	for _, detail := range entry.Details {
		for _, transaction := range detail.Transactions {
			candidates := []string{
				transaction.References.EndToEndID, transaction.References.TransactionID,
				transaction.References.InstructionID, transaction.References.MessageID,
			}
			for _, candidate := range candidates {
				if reference := strings.TrimSpace(candidate); reference != "" {
					return reference
				}
			}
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

type camtReturnFields struct {
	reasonCode       string
	originalEntry    string
	originalEndToEnd string
}

func camtTransactionCreditorReference(transaction camtTransactionDetail) string {
	for _, structured := range transaction.Remittance.Structured {
		if reference := strings.TrimSpace(structured.CreditorReferenceInformation.Reference); reference != "" {
			return reference
		}
	}
	return ""
}

func camtEntryCreditorReference(entry camtEntry) string {
	for _, detail := range entry.Details {
		for _, transaction := range detail.Transactions {
			if reference := camtTransactionCreditorReference(transaction); reference != "" {
				return reference
			}
		}
	}
	return ""
}

func camtTransactionReturn(transaction camtTransactionDetail) camtReturnFields {
	return camtReturnFields{
		reasonCode:       strings.TrimSpace(transaction.ReturnInformation.Reason.Code),
		originalEntry:    firstText(transaction.OriginalEntryReference, transaction.ReturnInformation.OriginalEntryReference),
		originalEndToEnd: firstText(transaction.OriginalEndToEndID, transaction.ReturnInformation.OriginalEndToEndID),
	}.withTransactionReferences(transaction)
}

func camtEntryLevelReturn(entry camtEntry) camtReturnFields {
	return camtReturnFields{
		reasonCode:       strings.TrimSpace(entry.ReturnInformation.Reason.Code),
		originalEntry:    firstText(entry.OriginalEntryReference, entry.ReturnInformation.OriginalEntryReference),
		originalEndToEnd: firstText(entry.OriginalEndToEndID, entry.ReturnInformation.OriginalEndToEndID),
	}
}

func camtEntryReturn(entry camtEntry) camtReturnFields {
	result := camtEntryLevelReturn(entry)
	var fallback camtTransactionDetail
	foundFallback := false
	for _, detail := range entry.Details {
		for _, transaction := range detail.Transactions {
			if !foundFallback {
				fallback, foundFallback = transaction, true
			}
			item := camtTransactionReturn(transaction)
			if result.reasonCode == "" {
				result.reasonCode = item.reasonCode
			}
			if result.originalEntry == "" {
				result.originalEntry = item.originalEntry
			}
			if result.originalEndToEnd == "" {
				result.originalEndToEnd = item.originalEndToEnd
			}
		}
	}
	if foundFallback && (result.reasonCode != "" || result.originalEntry != "" || result.originalEndToEnd != "") {
		if result.originalEntry == "" {
			result.originalEntry = strings.TrimSpace(fallback.References.AccountServicerReference)
		}
		if result.originalEndToEnd == "" {
			result.originalEndToEnd = strings.TrimSpace(fallback.References.EndToEndID)
		}
	}
	return result
}

func (fields camtReturnFields) withTransactionReferences(transaction camtTransactionDetail) camtReturnFields {
	if fields.reasonCode == "" && fields.originalEntry == "" && fields.originalEndToEnd == "" {
		return fields
	}
	if fields.originalEntry == "" {
		fields.originalEntry = strings.TrimSpace(transaction.References.AccountServicerReference)
	}
	if fields.originalEndToEnd == "" {
		fields.originalEndToEnd = strings.TrimSpace(transaction.References.EndToEndID)
	}
	return fields
}

func firstText(values ...string) string {
	for _, value := range values {
		if text := strings.TrimSpace(value); text != "" {
			return text
		}
	}
	return ""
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
