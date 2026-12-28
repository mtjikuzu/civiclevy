package bankfile

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

type xmlStream struct {
	decoder *xml.Decoder
	scale   int
	format  string
	sink    StreamSink
}

type statementFields struct {
	sequence string
	creation string
	balances []camtBalance
}

// ParseXML reads an ISO 20022 camt.052 intraday report, camt.053 end-of-day
// statement or camt.054 debit and credit notification at the pack money scale.
// Only statements carry balances and must reconcile them with their entries.
func ParseXML(data []byte, scale int) (Statement, error) {
	return collect(parseXMLStream, bytes.NewReader(data), scale)
}

func parseXMLStream(r io.Reader, scale int, sink StreamSink) (Statement, error) {
	decoder := xml.NewDecoder(stripBOM(r))
	root, err := nextStartElement(decoder)
	if err != nil {
		return Statement{}, xmlMalformed(err)
	}
	family, ok := camtNamespaceFamily(root.Name.Space)
	if !ok {
		return Statement{}, issue(pointerFile, ReasonFileFormatUnknown,
			fmt.Sprintf("statement XML namespace %q is not a supported camt.052, camt.053 or camt.054 namespace", root.Name.Space))
	}
	if root.Name.Local != "Document" {
		return Statement{}, issue(pointerFile, ReasonFileMalformed,
			"statement XML root element must be Document, not "+root.Name.Local)
	}
	parser := xmlStream{decoder: decoder, scale: scale, format: camtFormat(family), sink: sink}
	var result Statement
	switch family {
	case "052":
		result, err = parser.parseFeed("BkToCstmrAcctRpt", "Rpt", KindIntraday, xmlLabel(KindIntraday))
	case "054":
		result, err = parser.parseFeed("BkToCstmrDbtCdtNtfctn", "Ntfctn", KindNotification, xmlLabel(KindNotification))
	default:
		result, err = parser.parseStatement()
	}
	if err != nil {
		return Statement{}, err
	}
	if err := drainXML(decoder); err != nil {
		return Statement{}, xmlMalformed(err)
	}
	return result, nil
}

func nextStartElement(decoder *xml.Decoder) (xml.StartElement, error) {
	for {
		token, err := decoder.Token()
		if err != nil {
			return xml.StartElement{}, err
		}
		if start, ok := token.(xml.StartElement); ok {
			return start, nil
		}
	}
}

func drainXML(decoder *xml.Decoder) error {
	for {
		_, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func xmlMalformed(err error) error {
	return issue(pointerFile, ReasonFileMalformed, "statement XML is not well formed: "+err.Error())
}

func xmlSkipElement(decoder *xml.Decoder) error {
	if err := decoder.Skip(); err != nil {
		return xmlMalformed(err)
	}
	return nil
}

// scanChild visits the direct children of the currently open element. It
// decodes each named child through parseChild and skips other children.
func (p xmlStream) scanChild(name string, parseChild func() error) (int, error) {
	count := 0
	for {
		token, err := p.decoder.Token()
		if err != nil {
			return count, xmlMalformed(err)
		}
		done, err := p.scanToken(token, name, &count, parseChild)
		if err != nil || done {
			return count, err
		}
	}
}

func (p xmlStream) scanToken(token xml.Token, name string, count *int,
	parseChild func() error,
) (bool, error) {
	switch element := token.(type) {
	case xml.StartElement:
		if element.Name.Local != name {
			return false, xmlSkipElement(p.decoder)
		}
		(*count)++
		if *count != 1 {
			return true, nil
		}
		return false, parseChild()
	case xml.EndElement:
		return true, nil
	}
	return false, nil
}

func (p xmlStream) parseStatement() (Statement, error) {
	const detail = "statement XML must contain exactly one BkToCstmrStmt/Stmt element"
	var result Statement
	count, err := p.scanChild("BkToCstmrStmt", func() error {
		inner, innerErr := p.scanChild("Stmt", func() error {
			statement, parseErr := p.parseStatementElement()
			if parseErr != nil {
				return parseErr
			}
			result = statement
			return nil
		})
		return containerCountIssue(inner, innerErr, detail)
	})
	return checkedContainerResult(result, count, err, detail)
}

func (p xmlStream) parseFeed(containerName, elementName, kind, label string) (Statement, error) {
	detail := label + "must contain exactly one " + containerName + "/" + elementName + " element"
	var result Statement
	count, err := p.scanChild(containerName, func() error {
		inner, innerErr := p.scanChild(elementName, func() error {
			statement, parseErr := p.parseFeedElement(kind, label)
			if parseErr != nil {
				return parseErr
			}
			result = statement
			return nil
		})
		return containerCountIssue(inner, innerErr, detail)
	})
	return checkedContainerResult(result, count, err, detail)
}

func containerCountIssue(count int, err error, detail string) error {
	if err != nil {
		return err
	}
	if count != 1 {
		return issue(pointerFile, ReasonFileMalformed, detail)
	}
	return nil
}

func checkedContainerResult(result Statement, count int, err error, detail string) (Statement, error) {
	if err != nil {
		return Statement{}, err
	}
	if count != 1 {
		return Statement{}, issue(pointerFile, ReasonFileMalformed, detail)
	}
	return result, nil
}

type statementState struct {
	label   string
	fields  statementFields
	lines   lineStream
	emitted bool
	result  Statement
}

func (s *statementState) ensureHeader(parser xmlStream) error {
	if s.emitted {
		return nil
	}
	header, err := parser.statementHeader(s.fields)
	if err != nil {
		return err
	}
	s.emitted = true
	s.result = header
	s.lines.total = header.OpeningBalance
	return parser.sink.header(header)
}

func (p xmlStream) parseStatementElement() (Statement, error) {
	state := statementState{
		label: xmlLabel(KindStatement),
		lines: lineStream{sink: p.sink, checkTotal: true},
	}
	for {
		token, err := p.decoder.Token()
		if err != nil {
			return Statement{}, xmlMalformed(err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			if err := p.statementChild(element, &state); err != nil {
				return Statement{}, err
			}
		case xml.EndElement:
			return p.finishStatement(&state)
		}
	}
}

func (p xmlStream) finishStatement(state *statementState) (Statement, error) {
	if err := state.ensureHeader(p); err != nil {
		return Statement{}, err
	}
	if err := state.lines.checkClosing(state.result.ClosingBalance); err != nil {
		return Statement{}, err
	}
	return state.result, nil
}

func (p xmlStream) statementChild(element xml.StartElement, state *statementState) error {
	switch element.Name.Local {
	case "ElctrncSeqNb":
		return p.decodeText(&state.fields.sequence, element)
	case "CreDtTm":
		return p.decodeText(&state.fields.creation, element)
	case "Bal":
		var balance camtBalance
		if err := p.decoder.DecodeElement(&balance, &element); err != nil {
			return xmlMalformed(err)
		}
		state.fields.balances = append(state.fields.balances, balance)
		return nil
	case "Ntry":
		return p.statementEntry(element, state)
	default:
		return xmlSkipElement(p.decoder)
	}
}

func (p xmlStream) statementEntry(element xml.StartElement, state *statementState) error {
	if err := state.ensureHeader(p); err != nil {
		return err
	}
	var entry camtEntry
	if err := p.decoder.DecodeElement(&entry, &element); err != nil {
		return xmlMalformed(err)
	}
	if nonBooked(entry) {
		return nil
	}
	entryLines, err := parseCamtEntry(entry, p.scale, state.label)
	if err != nil {
		return err
	}
	return state.lines.addAll(entryLines)
}

func (p xmlStream) statementHeader(fields statementFields) (Statement, error) {
	label := xmlLabel(KindStatement)
	sequence, err := camtSequence(fields.sequence, label)
	if err != nil {
		return Statement{}, err
	}
	opening, closing, closingDate, err := parseCamtBalances(fields.balances, p.scale)
	if err != nil {
		return Statement{}, err
	}
	statementOn, err := camtStatementDate(closingDate, fields.creation)
	if err != nil {
		return Statement{}, err
	}
	return Statement{
		Kind: KindStatement, Format: p.format, SequenceNo: int(sequence), StatementOn: statementOn,
		OpeningBalance: opening, ClosingBalance: closing,
	}, nil
}

type feedState struct {
	kind    string
	label   string
	fields  statementFields
	lines   lineStream
	emitted bool
	result  Statement
}

func (s *feedState) ensureHeader(parser xmlStream, firstLine *Line) error {
	if s.emitted {
		return nil
	}
	sequence, err := camtSequence(s.fields.sequence, s.label)
	if err != nil {
		return err
	}
	var seen []Line
	if firstLine != nil {
		seen = []Line{*firstLine}
	}
	statementOn, err := camtFeedDate(s.fields.creation, seen, s.label)
	if err != nil {
		return err
	}
	header := Statement{Kind: s.kind, Format: parser.format, SequenceNo: int(sequence), StatementOn: statementOn}
	s.emitted = true
	s.result = header
	return parser.sink.header(header)
}

func (p xmlStream) parseFeedElement(kind, label string) (Statement, error) {
	state := feedState{kind: kind, label: label, lines: lineStream{sink: p.sink}}
	for {
		token, err := p.decoder.Token()
		if err != nil {
			return Statement{}, xmlMalformed(err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			if err := p.feedChild(element, &state); err != nil {
				return Statement{}, err
			}
		case xml.EndElement:
			if err := state.ensureHeader(p, nil); err != nil {
				return Statement{}, err
			}
			return state.result, nil
		}
	}
}

func (p xmlStream) feedChild(element xml.StartElement, state *feedState) error {
	switch element.Name.Local {
	case "ElctrncSeqNb":
		return p.decodeText(&state.fields.sequence, element)
	case "CreDtTm":
		return p.decodeText(&state.fields.creation, element)
	case "Ntry":
		return p.feedEntry(element, state)
	default:
		return xmlSkipElement(p.decoder)
	}
}

func (p xmlStream) feedEntry(element xml.StartElement, state *feedState) error {
	var entry camtEntry
	if err := p.decoder.DecodeElement(&entry, &element); err != nil {
		return xmlMalformed(err)
	}
	if nonBooked(entry) {
		return nil
	}
	entryLines, err := parseCamtEntry(entry, p.scale, state.label)
	if err != nil {
		return err
	}
	if len(entryLines) > 0 {
		if err := state.ensureHeader(p, &entryLines[0]); err != nil {
			return err
		}
	}
	return state.lines.addAll(entryLines)
}

func nonBooked(entry camtEntry) bool {
	status := strings.TrimSpace(entry.Status.Code)
	return status != "" && status != "BOOK"
}

func (p xmlStream) decodeText(target *string, element xml.StartElement) error {
	if err := p.decoder.DecodeElement(target, &element); err != nil {
		return xmlMalformed(err)
	}
	return nil
}
