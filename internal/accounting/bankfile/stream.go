package bankfile

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"io"
)

// StreamSink receives a parsed bank file as it is read. Header is called once
// with the statement metadata before any line, and Line is called once for
// each entry line in file order. Returning an error from either callback stops
// parsing and returns that error unchanged.
type StreamSink struct {
	Header func(Statement) error
	Line   func(Line) error
}

func (s StreamSink) header(statement Statement) error {
	if s.Header == nil {
		return nil
	}
	return s.Header(statement)
}

func (s StreamSink) line(line Line) error {
	if s.Line == nil {
		return nil
	}
	return s.Line(line)
}

// Parse reads a CSV, MT940 or ISO 20022 camt.052, camt.053 or camt.054 XML
// bank file at the pack money scale. The file format is chosen from the content.
func Parse(data []byte, scale int) (Statement, error) {
	return collect(ParseStream, bytes.NewReader(data), scale)
}

// ParseCSV reads a CSV statement at the pack money scale. The file has a
// statement header and row, then a line header and one row per entry. A line
// header may end with a reference column carrying the structured creditor
// reference; files without that column remain readable.
func ParseCSV(data []byte, scale int) (Statement, error) {
	return collect(parseCSVStream, bytes.NewReader(data), scale)
}

// ParseStream reads a bank file as a stream from r without holding the whole
// file in memory. The format is chosen from the content. Header and each line
// are delivered to sink as parsing reaches them, before the closing control
// totals are checked.
func ParseStream(r io.Reader, scale int, sink StreamSink) (Statement, error) {
	seeker, seekable := r.(io.Seeker)
	var start int64
	if seekable {
		var err error
		if start, err = seeker.Seek(0, io.SeekCurrent); err != nil {
			seekable = false
		}
	}
	buffered := bufio.NewReader(stripBOM(r))
	prefix, first, ok := readPrefix(buffered)
	if ok && (first == ':' || first == '{') {
		return parseMT940Input(r, seekable, start, prefix, buffered, scale, sink)
	}
	combined := io.MultiReader(bytes.NewReader(prefix), buffered)
	if ok && first == '<' {
		return parseXMLStream(combined, scale, sink)
	}
	return parseCSVStream(combined, scale, sink)
}

func readPrefix(buffered *bufio.Reader) ([]byte, byte, bool) {
	var prefix []byte
	for {
		b, err := buffered.ReadByte()
		if err != nil {
			return prefix, 0, false
		}
		prefix = append(prefix, b)
		if !isSpaceByte(b) {
			return prefix, b, true
		}
	}
}

func parseMT940Input(r io.Reader, seekable bool, start int64, prefix []byte,
	buffered *bufio.Reader, scale int, sink StreamSink,
) (Statement, error) {
	if seekable {
		seeker, ok := r.(io.ReadSeeker)
		if ok {
			if _, err := seeker.Seek(start, io.SeekStart); err == nil {
				return parseMT940Seekable(seeker, scale, sink)
			}
		}
	}
	combined := io.MultiReader(bytes.NewReader(prefix), buffered)
	return parseMT940Spool(combined, scale, sink)
}

func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func stripBOM(r io.Reader) io.Reader {
	buffered, ok := r.(*bufio.Reader)
	if !ok {
		buffered = bufio.NewReader(r)
	}
	if prefix, err := buffered.Peek(3); err == nil && bytes.Equal(prefix, []byte("\xef\xbb\xbf")) {
		_, _ = buffered.Discard(3)
	}
	return buffered
}

type parseFunc func(io.Reader, int, StreamSink) (Statement, error)

func collect(parse parseFunc, r io.Reader, scale int) (Statement, error) {
	result := Statement{Lines: []Line{}}
	sink := StreamSink{
		Header: func(header Statement) error {
			result = header
			result.Lines = []Line{}
			return nil
		},
		Line: func(line Line) error {
			result.Lines = append(result.Lines, line)
			return nil
		},
	}
	final, err := parse(r, scale, sink)
	if err != nil {
		return Statement{}, err
	}
	final.Lines = result.Lines
	return final, nil
}

type lineStream struct {
	sink       StreamSink
	seen       map[string]struct{}
	total      int64
	overflow   bool
	checkTotal bool
}

func (s *lineStream) add(line Line) error {
	if s.seen == nil {
		s.seen = make(map[string]struct{})
	}
	if _, ok := s.seen[line.EntryReference]; ok {
		return issue(pointerLines, ReasonDuplicateEntryReference, "each statement line must have a unique entry_reference")
	}
	s.seen[line.EntryReference] = struct{}{}
	if s.checkTotal && line.BatchEntryReference == "" && !s.overflow {
		next, ok := addChecked(s.total, line.Amount)
		if !ok {
			s.overflow = true
		} else {
			s.total = next
		}
	}
	return s.sink.line(line)
}

func (s *lineStream) addAll(lines []Line) error {
	for _, line := range lines {
		if err := s.add(line); err != nil {
			return err
		}
	}
	return nil
}

func (s *lineStream) checkClosing(closing int64) error {
	if s.overflow {
		return issue(pointerClosingBalance, ReasonFileMalformed, "statement amounts exceed the supported range")
	}
	if s.total != closing {
		return issue(pointerClosingBalance, ReasonStatementTotalMismatch, "statement lines must sum from the opening to the closing balance")
	}
	return nil
}

func parseCSVStream(r io.Reader, scale int, sink StreamSink) (Statement, error) {
	reader := csv.NewReader(stripBOM(r))
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return Statement{}, csvReadError()
	}
	row, err := reader.Read()
	if err != nil {
		return Statement{}, csvReadError()
	}
	lineHeader, err := reader.Read()
	if err != nil {
		return Statement{}, csvReadError()
	}
	hasReference, ok := lineLayout(lineHeader)
	if !sameFields(header, statementHeader) || len(row) != len(statementHeader) || !ok {
		return Statement{}, issue(pointerFile, ReasonFileMalformed, headerLayoutDetail)
	}
	result, err := parseStatementRow(row, scale)
	if err != nil {
		return Statement{}, err
	}
	if err := sink.header(result); err != nil {
		return Statement{}, err
	}
	lines := lineStream{sink: sink, total: result.OpeningBalance, checkTotal: true}
	if err := readCSVLines(reader, scale, hasReference, len(lineHeader), &lines); err != nil {
		return Statement{}, err
	}
	if err := lines.checkClosing(result.ClosingBalance); err != nil {
		return Statement{}, err
	}
	return result, nil
}

func readCSVLines(reader *csv.Reader, scale int, hasReference bool, width int, lines *lineStream) error {
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return csvReadError()
		}
		if len(record) != width {
			return issue(pointerFile, ReasonFileMalformed, headerLayoutDetail)
		}
		line, err := parseLine(record, scale, hasReference)
		if err != nil {
			return err
		}
		if err := lines.add(line); err != nil {
			return err
		}
	}
}

func csvReadError() error {
	return issue(pointerFile, ReasonFileMalformed, "statement file must be a readable CSV with a statement row and a line header")
}
