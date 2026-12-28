// Package bankfile parses bank statement files into statement tables.
package bankfile

import (
	"bytes"
	"encoding/csv"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// File kinds for the parsed bank feed.
const (
	KindStatement    = "statement"
	KindNotification = "notification"
	KindIntraday     = "intraday"
)

// Statement is a parsed bank file ready to store, with money in minor units.
// A statement carries opening and closing balances; a notification or intraday
// report carries lines only and leaves the balances at zero.
type Statement struct {
	Kind           string
	SequenceNo     int
	StatementOn    string
	OpeningBalance int64
	ClosingBalance int64
	Lines          []Line
}

// Line is one signed entry in minor units. BatchEntryReference names the batch
// entry that an itemised line belongs to; it is empty for a top-level entry.
// CreditorReference is the structured creditor reference carried apart from
// the free-text reference. ReturnReasonCode and the original entry and end to
// end references describe a returned entry.
type Line struct {
	EntryReference            string
	ValueOn                   string
	Amount                    int64
	ReferenceText             string
	CreditorReference         string
	ReturnReasonCode          string
	OriginalEntryReference    string
	OriginalEndToEndReference string
	BatchEntryReference       string
}

// Validation reasons carried by a parse error.
const (
	ReasonFileMalformed           = "file_malformed"
	ReasonFileFormatUnknown       = "file_format_unknown"
	ReasonDuplicateEntryReference = "duplicate_entry_reference"
	ReasonStatementTotalMismatch  = "statement_total_mismatch"
)

// JSON pointers carried by a parse error.
const (
	pointerFile           = "/file"
	pointerLines          = "/lines"
	pointerSequenceNo     = "/sequence_no"
	pointerStatementOn    = "/statement_on"
	pointerOpeningBalance = "/opening_balance"
	pointerClosingBalance = "/closing_balance"
)

const headerLayoutDetail = "statement file header does not match the statement column layout"

// Error reports a statement file that cannot be loaded, with its field pointer
// and stable reason.
type Error struct {
	Pointer string
	Reason  string
	Detail  string
}

func (e *Error) Error() string { return e.Reason }

var (
	statementHeader   = []string{"sequence_no", "statement_on", "opening_balance", "closing_balance"}
	lineHeader        = []string{"entry_reference", "value_on", "amount", "reference_text"}
	lineHeaderWithRef = []string{"entry_reference", "value_on", "amount", "reference_text", "reference"}
)

// Parse reads a CSV or ISO 20022 camt.052, camt.053 or camt.054 XML bank file
// at the pack money scale. The file format is chosen from the content.
func Parse(data []byte, scale int) (Statement, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	if bytes.HasPrefix(trimmed, []byte("<")) {
		return ParseXML(data, scale)
	}
	return ParseCSV(data, scale)
}

// ParseCSV reads a CSV statement at the pack money scale. The file has a
// statement header and row, then a line header and one row per entry. A line
// header may end with a reference column carrying the structured creditor
// reference; files without that column remain readable.
func ParseCSV(data []byte, scale int) (Statement, error) {
	trimmed := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	reader := csv.NewReader(bytes.NewReader(trimmed))
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil || len(records) < 3 {
		return Statement{}, issue(pointerFile, ReasonFileMalformed, "statement file must be a readable CSV with a statement row and a line header")
	}
	hasReference, ok := lineLayout(records[2])
	if !sameFields(records[0], statementHeader) || len(records[1]) != len(statementHeader) || !ok {
		return Statement{}, issue(pointerFile, ReasonFileMalformed, headerLayoutDetail)
	}
	width := len(records[2])
	for _, row := range records[3:] {
		if len(row) != width {
			return Statement{}, issue(pointerFile, ReasonFileMalformed, headerLayoutDetail)
		}
	}
	result, err := parseStatementRow(records[1], scale)
	if err != nil {
		return Statement{}, err
	}
	if result.Lines, err = parseLines(records[3:], scale, hasReference); err != nil {
		return Statement{}, err
	}
	if err := result.check(); err != nil {
		return Statement{}, err
	}
	return result, nil
}

func lineLayout(header []string) (bool, bool) {
	switch {
	case sameFields(header, lineHeader):
		return false, true
	case sameFields(header, lineHeaderWithRef):
		return true, true
	default:
		return false, false
	}
}

func parseStatementRow(row []string, scale int) (Statement, error) {
	sequence, err := strconv.ParseInt(strings.TrimSpace(row[0]), 10, 32)
	if err != nil || sequence < 1 {
		return Statement{}, issue(pointerSequenceNo, ReasonFileMalformed, "statement sequence_no must be a positive integer")
	}
	statementOn, err := parseDate(row[1])
	if err != nil {
		return Statement{}, issue(pointerStatementOn, ReasonFileMalformed, "statement_on must be a date in YYYY-MM-DD format")
	}
	opening, err := parseMoney(row[2], scale)
	if err != nil {
		return Statement{}, issue(pointerOpeningBalance, ReasonFileMalformed, "opening_balance must be a decimal at the pack scale")
	}
	closing, err := parseMoney(row[3], scale)
	if err != nil {
		return Statement{}, issue(pointerClosingBalance, ReasonFileMalformed, "closing_balance must be a decimal at the pack scale")
	}
	return Statement{
		Kind: KindStatement, SequenceNo: int(sequence), StatementOn: statementOn,
		OpeningBalance: opening, ClosingBalance: closing,
	}, nil
}

func parseLines(rows [][]string, scale int, hasReference bool) ([]Line, error) {
	lines := make([]Line, 0, len(rows))
	for _, row := range rows {
		line, err := parseLine(row, scale, hasReference)
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	if err := uniqueReferences(lines); err != nil {
		return nil, err
	}
	return lines, nil
}

func uniqueReferences(lines []Line) error {
	references := make(map[string]bool, len(lines))
	for _, line := range lines {
		if references[line.EntryReference] {
			return issue(pointerLines, ReasonDuplicateEntryReference, "each statement line must have a unique entry_reference")
		}
		references[line.EntryReference] = true
	}
	return nil
}

func parseLine(row []string, scale int, hasReference bool) (Line, error) {
	reference := strings.TrimSpace(row[0])
	if reference == "" {
		return Line{}, issue(pointerLines, ReasonFileMalformed, "entry_reference must not be blank")
	}
	valueOn, err := parseDate(row[1])
	if err != nil {
		return Line{}, issue(pointerLines, ReasonFileMalformed, "value_on must be a date in YYYY-MM-DD format")
	}
	amount, err := parseSignedMoney(row[2], scale)
	if err != nil {
		return Line{}, issue(pointerLines, ReasonFileMalformed, "amount must be a signed decimal at the pack scale")
	}
	line := Line{
		EntryReference: reference, ValueOn: valueOn,
		Amount: amount, ReferenceText: strings.TrimSpace(row[3]),
	}
	if hasReference {
		line.CreditorReference = strings.TrimSpace(row[4])
	}
	return line, nil
}

// The top-level lines must move the opening balance to the closing balance
// exactly. Item lines record the batch entry's detail and are not summed again.
func (s Statement) check() error {
	total, ok := s.topLevelTotal()
	if !ok {
		return issue(pointerClosingBalance, ReasonFileMalformed, "statement amounts exceed the supported range")
	}
	if total != s.ClosingBalance {
		return issue(pointerClosingBalance, ReasonStatementTotalMismatch, "statement lines must sum from the opening to the closing balance")
	}
	return nil
}

func (s Statement) topLevelTotal() (int64, bool) {
	total := s.OpeningBalance
	for _, line := range s.Lines {
		if line.BatchEntryReference != "" {
			continue
		}
		var ok bool
		if total, ok = addChecked(total, line.Amount); !ok {
			return 0, false
		}
	}
	return total, true
}

func addChecked(total, amount int64) (int64, bool) {
	if (amount > 0 && total > math.MaxInt64-amount) || (amount < 0 && total < math.MinInt64-amount) {
		return 0, false
	}
	return total + amount, true
}

func parseDate(text string) (string, error) {
	day, err := time.Parse(time.DateOnly, strings.TrimSpace(text))
	if err != nil {
		return "", err
	}
	return day.Format(time.DateOnly), nil
}

func parseMoney(text string, scale int) (int64, error) {
	_, minor, err := domain.ParseMoneyInput(strings.TrimSpace(text), scale)
	return minor, err
}

func parseSignedMoney(text string, scale int) (int64, error) {
	value := strings.TrimSpace(text)
	sign := int64(1)
	switch {
	case strings.HasPrefix(value, "-"):
		sign, value = -1, value[1:]
	case strings.HasPrefix(value, "+"):
		value = value[1:]
	}
	minor, err := parseMoney(value, scale)
	if err != nil {
		return 0, err
	}
	return sign * minor, nil
}

func sameFields(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if strings.TrimSpace(got[i]) != want[i] {
			return false
		}
	}
	return true
}

func issue(pointer, reason, detail string) error {
	return &Error{Pointer: pointer, Reason: reason, Detail: detail}
}
