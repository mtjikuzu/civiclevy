package bankfile

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	mt940MaxLineBytes  = 4096
	mt940MaxFieldBytes = 64 << 10
	mt940OpeningTag    = "60F"
	mt940ClosingTag    = "62F"
	mt940LineTag       = "61"
	mt940InfoTag       = "86"
	mt940SequenceTag   = "28C"
	mt940SequenceShort = "28"
	mt940ReturnType    = "NRTI"

	mt940TagReturn     = "RTRN"
	mt940TagCreditor   = "CRED"
	mt940TagEndToEnd   = "EREF"
	mt940TagRemittance = "SVWZ"

	mt940MissingClosing = "statement MT940 is missing the closing balance field :62F:"
	mt940MissingOpening = "statement MT940 is missing the opening balance field :60F:"
	mt940BalanceDetail  = "must carry a C or D mark, a YYMMDD date, a three-letter currency and a comma decimal amount"
)

// ParseMT940 reads one end-of-day MT940 statement at the pack money scale.
// Intraday MT942 reports are not supported.
func ParseMT940(data []byte, scale int) (Statement, error) {
	return collect(parseMT940Reader, bytes.NewReader(data), scale)
}

func parseMT940Reader(r io.Reader, scale int, sink StreamSink) (Statement, error) {
	seeker, ok := r.(io.ReadSeeker)
	if !ok {
		return parseMT940Spool(r, scale, sink)
	}
	return parseMT940Seekable(seeker, scale, sink)
}

type mt940Closing struct {
	minor int64
	day   string
}

func parseMT940Seekable(seeker io.ReadSeeker, scale int, sink StreamSink) (Statement, error) {
	start, err := seeker.Seek(0, io.SeekCurrent)
	if err != nil {
		return Statement{}, err
	}
	closing, err := probeMT940(seeker, start, scale)
	if err != nil {
		return Statement{}, err
	}
	if _, err := seeker.Seek(start, io.SeekStart); err != nil {
		return Statement{}, err
	}
	parser := mt940Parser{scale: scale, sink: sink, closing: closing, lines: lineStream{sink: sink}}
	return parser.run(stripBOM(seeker))
}

func parseMT940Spool(r io.Reader, scale int, sink StreamSink) (Statement, error) {
	file, err := os.CreateTemp("", "civiclevy-mt940-*")
	if err != nil {
		return Statement{}, err
	}
	path := file.Name()
	defer func() {
		_ = file.Close()
		_ = os.Remove(path)
	}()
	if _, err := io.Copy(file, stripBOM(r)); err != nil {
		return Statement{}, mt940FileIssue("could not be read")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return Statement{}, err
	}
	return parseMT940Seekable(file, scale, sink)
}

func probeMT940(seeker io.ReadSeeker, start int64, scale int) (mt940Closing, error) {
	if _, err := seeker.Seek(start, io.SeekStart); err != nil {
		return mt940Closing{}, err
	}
	scanner := newMT940Scanner(stripBOM(seeker))
	for {
		field, ok, err := scanner.next()
		if err != nil {
			return mt940Closing{}, err
		}
		if !ok {
			return mt940Closing{}, mt940FileIssue(mt940MissingClosing)
		}
		if field.tag != mt940ClosingTag {
			continue
		}
		balance, err := parseMT940Balance(field.value, scale, ":"+mt940ClosingTag+":")
		if err != nil {
			return mt940Closing{}, err
		}
		return mt940Closing(balance), nil
	}
}

type mt940Field struct {
	tag   string
	value string
}

type mt940Scanner struct {
	reader  *bufio.Reader
	pending *mt940Field
	started bool
	done    bool
}

func newMT940Scanner(r io.Reader) *mt940Scanner {
	return &mt940Scanner{reader: bufio.NewReader(r)}
}

func (s *mt940Scanner) next() (mt940Field, bool, error) {
	if s.done {
		return mt940Field{}, false, nil
	}
	current, ok, err := s.currentField()
	if err != nil || !ok {
		return current, ok, err
	}
	if err := s.collectContinuation(&current); err != nil {
		return mt940Field{}, false, err
	}
	return current, true, nil
}

func (s *mt940Scanner) currentField() (mt940Field, bool, error) {
	if s.pending != nil {
		current := *s.pending
		s.pending = nil
		return current, true, nil
	}
	return s.startField()
}

func (s *mt940Scanner) collectContinuation(current *mt940Field) error {
	for {
		line, ok, err := readMT940Line(s.reader)
		if err != nil {
			return err
		}
		if !ok || isMT940Terminator(line) {
			s.done = true
			return nil
		}
		if line == "" {
			continue
		}
		if next, isField := splitMT940Tag(line); isField {
			s.pending = &next
			return nil
		}
		if err := appendMT940FieldValue(current, line); err != nil {
			return err
		}
	}
}

func appendMT940FieldValue(current *mt940Field, line string) error {
	if len(current.value)+len(line)+1 > mt940MaxFieldBytes {
		return mt940FileIssue("field exceeds the supported length")
	}
	if current.value == "" {
		current.value = line
	} else {
		current.value += "\n" + line
	}
	return nil
}

func (s *mt940Scanner) startField() (mt940Field, bool, error) {
	for {
		line, ok, err := s.nextLineBeforeStart()
		if err != nil || !ok {
			return mt940Field{}, false, err
		}
		if isMT940Terminator(line) {
			s.done = true
			return mt940Field{}, false, nil
		}
		if !s.started && (strings.TrimSpace(line) == "" || strings.HasPrefix(line, "{")) {
			continue
		}
		field, isField := splitMT940Tag(line)
		if !isField {
			return mt940Field{}, false, mt940FileIssue("line must be a tagged field")
		}
		s.started = true
		return field, true, nil
	}
}

func (s *mt940Scanner) nextLineBeforeStart() (string, bool, error) {
	for {
		line, ok, err := readMT940Line(s.reader)
		if err != nil || !ok {
			if !ok {
				s.done = true
			}
			return "", false, err
		}
		if line != "" {
			return line, true, nil
		}
	}
}

func readMT940Line(reader *bufio.Reader) (string, bool, error) {
	var line []byte
	for {
		fragment, prefix, err := reader.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return "", false, nil
			}
			return "", false, mt940FileIssue("could not be read")
		}
		line = append(line, fragment...)
		if len(line) > mt940MaxLineBytes {
			return "", false, mt940FileIssue("line exceeds the supported length")
		}
		if !prefix {
			return string(line), true, nil
		}
	}
}

func splitMT940Tag(line string) (mt940Field, bool) {
	if len(line) < 4 || line[0] != ':' {
		return mt940Field{}, false
	}
	offset := strings.IndexByte(line[1:], ':')
	if offset < 0 {
		return mt940Field{}, false
	}
	tag := line[1 : 1+offset]
	if !validMT940Tag(tag) {
		return mt940Field{}, false
	}
	return mt940Field{tag: tag, value: line[offset+2:]}, true
}

func validMT940Tag(tag string) bool {
	if len(tag) < 2 || len(tag) > 3 || !mt940Digit(tag[0]) || !mt940Digit(tag[1]) {
		return false
	}
	return len(tag) == 2 || (tag[2] >= 'A' && tag[2] <= 'Z')
}

func isMT940Terminator(line string) bool {
	trimmed := strings.TrimSpace(line)
	return trimmed == "-" || trimmed == "-}"
}

type mt940Parser struct {
	scale       int
	sink        StreamSink
	closing     mt940Closing
	lines       lineStream
	header      Statement
	pending     *mt940PendingLine
	actual      mt940Balance
	sequenceNo  int
	hasHeader   bool
	hasSequence bool
	hasOpening  bool
	hasClosing  bool
}

type mt940PendingLine struct {
	line        Line
	returnEntry bool
}

func (p *mt940Parser) run(r io.Reader) (Statement, error) {
	scanner := newMT940Scanner(r)
	for {
		field, ok, err := scanner.next()
		if err != nil {
			return Statement{}, err
		}
		if !ok {
			break
		}
		if err := p.handle(field); err != nil {
			return Statement{}, err
		}
	}
	return p.finish()
}

func (p *mt940Parser) handle(field mt940Field) error {
	switch field.tag {
	case mt940SequenceTag, mt940SequenceShort:
		return p.setSequence(field.value)
	case mt940OpeningTag:
		return p.setOpening(field.value)
	case mt940LineTag:
		return p.addStatementLine(field.value)
	case mt940InfoTag:
		p.setInfo(field.value)
		return nil
	case mt940ClosingTag:
		return p.setClosing(field.value)
	default:
		if isMT940OptionalTag(field.tag) {
			return nil
		}
		return mt940FileIssue("field :" + field.tag + ": is not supported")
	}
}

func isMT940OptionalTag(tag string) bool {
	switch tag {
	case "13", "13D", "20", "21", "25", "25P", "64", "65":
		return true
	}
	return false
}

func (p *mt940Parser) setSequence(value string) error {
	if p.hasSequence {
		return mt940FileIssue("has more than one field :28C:")
	}
	sequence, err := parseMT940Sequence(value)
	if err != nil {
		return err
	}
	p.sequenceNo = sequence
	p.hasSequence = true
	return nil
}

func (p *mt940Parser) setOpening(value string) error {
	if p.hasOpening {
		return mt940FileIssue("has more than one opening balance field :60F:")
	}
	if !p.hasSequence {
		return mt940FileIssue("is missing the statement sequence field :28C:")
	}
	balance, err := parseMT940Balance(value, p.scale, ":"+mt940OpeningTag+":")
	if err != nil {
		return err
	}
	p.hasOpening = true
	p.header = Statement{
		Kind: KindStatement, Format: FormatMT940, SequenceNo: p.sequenceNo,
		StatementOn: p.closing.day, OpeningBalance: balance.minor,
		ClosingBalance: p.closing.minor,
	}
	p.hasHeader = true
	p.lines.total = balance.minor
	p.lines.checkTotal = true
	return p.sink.header(p.header)
}

func (p *mt940Parser) addStatementLine(value string) error {
	if !p.hasHeader {
		return mt940LineIssue("must follow the opening balance :60F:")
	}
	if p.hasClosing {
		return mt940LineIssue("must precede the closing balance :62F:")
	}
	if err := p.flushPending(); err != nil {
		return err
	}
	first, rest, hasRest := strings.Cut(value, "\n")
	line, transactionType, err := parseMT940StatementLine(first, p.scale)
	if err != nil {
		return err
	}
	if hasRest {
		line.ReferenceText = joinMT940Lines(rest)
	}
	p.pending = &mt940PendingLine{line: line, returnEntry: transactionType == mt940ReturnType}
	return nil
}

func (p *mt940Parser) setInfo(value string) {
	if p.pending == nil {
		return
	}
	info := parseMT940Info(value)
	line := p.pending.line
	if info.Text != "" {
		line.ReferenceText = info.Text
	}
	line.CreditorReference = info.CreditorReference
	line.ReturnReasonCode = info.ReturnReasonCode
	line.OriginalEntryReference = info.OriginalEntryReference
	line.OriginalEndToEndReference = info.OriginalEndToEndReference
	if p.pending.returnEntry || info.ReturnReasonCode != "" || info.OriginalEntryReference != "" {
		if line.OriginalEndToEndReference == "" {
			line.OriginalEndToEndReference = info.endToEnd
		}
		if line.OriginalEntryReference == "" {
			line.OriginalEntryReference = info.clientReference
		}
	}
	p.pending.line = line
}

func (p *mt940Parser) setClosing(value string) error {
	if !p.hasHeader {
		return mt940FileIssue("field :62F: must follow the opening balance :60F:")
	}
	if p.hasClosing {
		return mt940FileIssue("has more than one closing balance field :62F:")
	}
	if err := p.flushPending(); err != nil {
		return err
	}
	balance, err := parseMT940Balance(value, p.scale, ":"+mt940ClosingTag+":")
	if err != nil {
		return err
	}
	p.actual = balance
	p.hasClosing = true
	return nil
}

func (p *mt940Parser) flushPending() error {
	if p.pending == nil {
		return nil
	}
	pending := p.pending
	p.pending = nil
	return p.lines.add(pending.line)
}

func (p *mt940Parser) finish() (Statement, error) {
	if err := p.flushPending(); err != nil {
		return Statement{}, err
	}
	if !p.hasHeader {
		return Statement{}, mt940FileIssue(mt940MissingOpening)
	}
	if !p.hasClosing {
		return Statement{}, mt940FileIssue(mt940MissingClosing)
	}
	if err := p.lines.checkClosing(p.actual.minor); err != nil {
		return Statement{}, err
	}
	return p.header, nil
}

type mt940Balance struct {
	minor int64
	day   string
}

func parseMT940Balance(raw string, scale int, label string) (mt940Balance, error) {
	text := strings.TrimSpace(raw)
	if len(text) < 11 {
		return mt940Balance{}, mt940FileIssue("field " + label + " " + mt940BalanceDetail)
	}
	mark := text[0]
	if mark != 'C' && mark != 'D' {
		return mt940Balance{}, mt940FileIssue("field " + label + " " + mt940BalanceDetail)
	}
	day, ok := parseMT940Date(text[1:7])
	if !ok || !mt940UpperLetters(text[7:10]) {
		return mt940Balance{}, mt940FileIssue("field " + label + " " + mt940BalanceDetail)
	}
	amount, ok := parseMT940Money(text[10:], scale)
	if !ok {
		return mt940Balance{}, mt940FileIssue("field " + label + " " + mt940BalanceDetail)
	}
	if mark == 'D' {
		amount = -amount
	}
	return mt940Balance{minor: amount, day: day}, nil
}

func parseMT940StatementLine(raw string, scale int) (Line, string, error) {
	text := strings.TrimSpace(raw)
	if len(text) < 10 {
		return Line{}, "", mt940LineIssue("needs a value date, mark, amount, type and reference")
	}
	valueDay, ok := parseMT940Date(text[:6])
	if !ok {
		return Line{}, "", mt940LineIssue("value date must be YYMMDD")
	}
	rest := text[6:]
	if len(rest) >= 4 && mt940Digits(rest[:4]) {
		if !validMT940EntryDate(rest[:4]) {
			return Line{}, "", mt940LineIssue("entry date must be MMDD")
		}
		rest = rest[4:]
	}
	sign, rest, ok := parseMT940Mark(rest)
	if !ok {
		return Line{}, "", mt940LineIssue("debit or credit mark must be C, D, RC or RD")
	}
	if rest != "" && mt940UpperLetter(rest[0]) {
		rest = rest[1:]
	}
	amountText, rest, ok := splitMT940LineAmount(rest)
	if !ok {
		return Line{}, "", mt940LineIssue("amount must be a comma decimal")
	}
	amount, ok := parseMT940Money(amountText, scale)
	if !ok {
		return Line{}, "", mt940LineIssue("amount must be a comma decimal at the pack scale")
	}
	if sign < 0 {
		amount = -amount
	}
	transactionType, rest, ok := parseMT940TransactionType(rest)
	if !ok {
		return Line{}, "", mt940LineIssue("transaction type must be four characters")
	}
	reference, ok := parseMT940LineReference(rest)
	if !ok {
		return Line{}, "", mt940LineIssue("reference must not be blank")
	}
	return Line{EntryReference: reference, ValueOn: valueDay, Amount: amount}, transactionType, nil
}

func parseMT940Sequence(raw string) (int, error) {
	parts := strings.Split(strings.TrimSpace(raw), "/")
	if len(parts) < 1 || len(parts) > 2 {
		return 0, mt940FileIssue("field :28C: must carry a statement number and optional sequence number")
	}
	sequence, ok := mt940SequencePart(parts[0])
	if !ok {
		return 0, mt940FileIssue("field :28C: statement number must be a positive integer")
	}
	if len(parts) == 2 {
		if _, ok := mt940SequencePart(parts[1]); !ok {
			return 0, mt940FileIssue("field :28C: sequence number must be a positive integer")
		}
	}
	return sequence, nil
}

func mt940SequencePart(text string) (int, bool) {
	if len(text) < 1 || len(text) > 5 || !mt940Digits(text) {
		return 0, false
	}
	value, err := strconv.Atoi(text)
	if err != nil || value < 1 {
		return 0, false
	}
	return value, true
}

func parseMT940Date(text string) (string, bool) {
	if len(text) != 6 || !mt940Digits(text) {
		return "", false
	}
	day, err := time.Parse("060102", text)
	if err != nil {
		return "", false
	}
	return day.Format(time.DateOnly), true
}

func validMT940EntryDate(text string) bool {
	if len(text) != 4 || !mt940Digits(text) {
		return false
	}
	month, _ := strconv.Atoi(text[:2])
	day, _ := strconv.Atoi(text[2:])
	return month >= 1 && month <= 12 && day >= 1 && day <= 31
}

func parseMT940Money(text string, scale int) (int64, bool) {
	normalized, ok := normalizeMT940Amount(text, scale)
	if !ok {
		return 0, false
	}
	minor, err := parseMoney(normalized, scale)
	return minor, err == nil
}

func normalizeMT940Amount(text string, scale int) (string, bool) {
	if text == "" {
		return "", false
	}
	comma := strings.IndexByte(text, ',')
	if comma < 0 {
		return text, mt940Digits(text)
	}
	if comma == 0 || strings.IndexByte(text[comma+1:], ',') >= 0 {
		return "", false
	}
	whole, fraction := text[:comma], text[comma+1:]
	if !mt940Digits(whole) {
		return "", false
	}
	if fraction == "" {
		if scale != 0 {
			return "", false
		}
		return whole, true
	}
	if !mt940Digits(fraction) {
		return "", false
	}
	return whole + "." + fraction, true
}

func parseMT940Mark(text string) (int64, string, bool) {
	if len(text) >= 2 {
		switch text[:2] {
		case "RC":
			return -1, text[2:], true
		case "RD":
			return 1, text[2:], true
		}
	}
	if text == "" {
		return 0, "", false
	}
	switch text[0] {
	case 'C':
		return 1, text[1:], true
	case 'D':
		return -1, text[1:], true
	}
	return 0, "", false
}

func splitMT940LineAmount(text string) (string, string, bool) {
	index := 0
	for index < len(text) && mt940Digit(text[index]) {
		index++
	}
	if index == 0 {
		return "", "", false
	}
	if index < len(text) && text[index] == ',' {
		index++
		for index < len(text) && mt940Digit(text[index]) {
			index++
		}
	}
	return text[:index], text[index:], true
}

func parseMT940TransactionType(text string) (string, string, bool) {
	if len(text) < 4 {
		return "", "", false
	}
	code := text[:4]
	if !mt940UpperLetter(code[0]) || !mt940UpperOrDigit(code[1]) ||
		!mt940UpperOrDigit(code[2]) || !mt940UpperOrDigit(code[3]) {
		return "", "", false
	}
	return code, text[4:], true
}

func parseMT940LineReference(text string) (string, bool) {
	owner, bank, _ := strings.Cut(text, "//")
	reference := strings.TrimSpace(bank)
	if reference == "" {
		reference = strings.TrimSpace(owner)
	}
	return reference, reference != ""
}

func mt940Digit(b byte) bool {
	return b >= '0' && b <= '9'
}

func mt940Digits(text string) bool {
	if text == "" {
		return false
	}
	for i := range len(text) {
		if !mt940Digit(text[i]) {
			return false
		}
	}
	return true
}

func mt940UpperLetter(b byte) bool {
	return b >= 'A' && b <= 'Z'
}

func mt940UpperOrDigit(b byte) bool {
	return mt940UpperLetter(b) || mt940Digit(b)
}

func mt940UpperLetters(text string) bool {
	if text == "" {
		return false
	}
	for i := range len(text) {
		if !mt940UpperLetter(text[i]) {
			return false
		}
	}
	return true
}

func mt940FileIssue(detail string) error {
	return issue(pointerFile, ReasonFileMalformed, "statement MT940 "+detail)
}

func mt940LineIssue(detail string) error {
	return issue(pointerFile, ReasonFileMalformed, "statement MT940 field :61: "+detail)
}

type mt940Subfield struct {
	code  string
	value string
}

type mt940Info struct {
	Text                      string
	CreditorReference         string
	ReturnReasonCode          string
	OriginalEntryReference    string
	OriginalEndToEndReference string
	endToEnd                  string
	clientReference           string
}

func parseMT940Info(raw string) mt940Info {
	compact := strings.ReplaceAll(raw, "\n", "")
	if subfields, ok := parseMT940Subfields(compact); ok {
		return parseMT940SubfieldInfo(subfields)
	}
	if info, ok := parseMT940SlashInfo(compact); ok {
		return info
	}
	if info, ok := parseMT940GVCInfo(compact); ok {
		return info
	}
	return mt940Info{Text: joinMT940Lines(raw)}
}

func joinMT940Lines(raw string) string {
	lines := strings.Split(raw, "\n")
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		if text := strings.TrimSpace(line); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, " ")
}

func parseMT940Subfields(text string) ([]mt940Subfield, bool) {
	var fields []mt940Subfield
	found := false
	position := 0
	for {
		index := findMT940Subfield(text, position)
		if index < 0 {
			break
		}
		found = true
		code := text[index+1 : index+3]
		valueStart := index + 3
		next := findMT940Subfield(text, valueStart)
		end := len(text)
		if next >= 0 {
			end = next
		}
		fields = append(fields, mt940Subfield{code: code, value: strings.TrimSpace(text[valueStart:end])})
		if next < 0 {
			break
		}
		position = next
	}
	return fields, found
}

func findMT940Subfield(text string, from int) int {
	for i := from; i+2 < len(text); i++ {
		if text[i] == '?' && mt940Digit(text[i+1]) && mt940Digit(text[i+2]) {
			return i
		}
	}
	return -1
}

func parseMT940SubfieldInfo(fields []mt940Subfield) mt940Info {
	var purpose, booking strings.Builder
	reason := ""
	for _, field := range fields {
		switch {
		case mt940PurposeCode(field.code):
			purpose.WriteString(field.value)
		case field.code == "00":
			booking.WriteString(field.value)
		case field.code == "34" && reason == "" && isMT940ReturnReason(field.value):
			reason = field.value
		}
	}
	source := purpose.String()
	if strings.TrimSpace(source) == "" {
		source = booking.String()
	}
	info := parseMT940TextInfo(source)
	if info.ReturnReasonCode == "" {
		info.ReturnReasonCode = reason
	}
	return info
}

func mt940PurposeCode(code string) bool {
	if len(code) != 2 || !mt940Digit(code[0]) || !mt940Digit(code[1]) {
		return false
	}
	value := int(code[0]-'0')*10 + int(code[1]-'0')
	return (value >= 20 && value <= 29) || (value >= 60 && value <= 63)
}

func isMT940ReturnReason(text string) bool {
	if len(text) < 2 || len(text) > 4 {
		return false
	}
	for i := range len(text) {
		if !mt940UpperOrDigit(text[i]) {
			return false
		}
	}
	return true
}

func parseMT940TextInfo(text string) mt940Info {
	if info, ok := parseMT940SlashInfo(text); ok {
		return info
	}
	if info, ok := parseMT940GVCInfo(text); ok {
		return info
	}
	return mt940Info{Text: strings.TrimSpace(text)}
}

type mt940SlashToken struct {
	code  string
	value string
}

func parseMT940SlashInfo(text string) (mt940Info, bool) {
	tokens := parseMT940SlashTokens(text)
	if len(tokens) == 0 {
		return mt940Info{}, false
	}
	info := mt940Info{}
	remi := ""
	svwz := ""
	for _, token := range tokens {
		switch token.code {
		case mt940TagReturn:
			info.ReturnReasonCode = token.value
		case "CDTRREF":
			info.CreditorReference = token.value
		case mt940TagCreditor:
			if isMT940CreditorReference(token.value) {
				info.CreditorReference = token.value
			}
		case mt940TagEndToEnd:
			info.endToEnd = token.value
		case "OREF", "ORIG", "ROC":
			info.OriginalEntryReference = token.value
		case "CREF":
			info.clientReference = token.value
		case "REMI":
			remi = token.value
		case mt940TagRemittance:
			svwz = token.value
		}
	}
	if svwz != "" {
		info.Text = svwz
	} else {
		info.Text = remi
	}
	return info, true
}

func parseMT940SlashTokens(text string) []mt940SlashToken {
	type marker struct {
		code       string
		start      int
		valueStart int
	}
	var markers []marker
	for index := 0; index < len(text); {
		offset := strings.IndexByte(text[index:], '/')
		if offset < 0 {
			break
		}
		position := index + offset
		code, end, ok := mt940SlashCode(text, position)
		if !ok {
			index = position + 1
			continue
		}
		markers = append(markers, marker{code: code, start: position, valueStart: end})
		index = end
	}
	tokens := make([]mt940SlashToken, 0, len(markers))
	for i, marker := range markers {
		end := len(text)
		if i+1 < len(markers) {
			end = markers[i+1].start
		}
		value := strings.TrimSpace(text[marker.valueStart:end])
		value = strings.TrimRight(value, "/")
		tokens = append(tokens, mt940SlashToken{code: marker.code, value: strings.TrimSpace(value)})
	}
	return tokens
}

func mt940SlashCode(text string, position int) (string, int, bool) {
	if position >= len(text) || text[position] != '/' {
		return "", 0, false
	}
	end := position + 1
	hasLetter := false
	for end < len(text) && mt940UpperOrDigit(text[end]) {
		if mt940UpperLetter(text[end]) {
			hasLetter = true
		}
		end++
	}
	length := end - position - 1
	if !hasLetter || length < 2 || length > 12 || end >= len(text) || text[end] != '/' {
		return "", 0, false
	}
	return text[position+1 : end], end + 1, true
}

func parseMT940GVCInfo(text string) (mt940Info, bool) {
	segments, found := splitMT940GVCSegments(text)
	if !found {
		return mt940Info{}, false
	}
	info := mt940Info{}
	var texts []string
	for _, segment := range segments {
		switch segment.code {
		case "":
			if segment.value != "" {
				texts = append(texts, segment.value)
			}
		case mt940TagRemittance:
			if segment.value != "" {
				texts = append(texts, segment.value)
			}
		case mt940TagReturn:
			info.ReturnReasonCode = segment.value
		case mt940TagEndToEnd:
			info.endToEnd = segment.value
		case mt940TagCreditor:
			if isMT940CreditorReference(segment.value) {
				info.CreditorReference = segment.value
			}
		case "KREF":
			info.clientReference = segment.value
		}
	}
	info.Text = strings.Join(texts, " ")
	return info, true
}

type mt940GVCSegment struct {
	code  string
	value string
}

var mt940GVCKeys = [...]string{
	"ABWA", "ABWE", "COAM", mt940TagCreditor, "DDAT", "DEBT", mt940TagEndToEnd, "IBAN",
	"KREF", "MREF", "OAMT", "ORCR", "ORMR", "PURP", mt940TagReturn, "SQTP", mt940TagRemittance,
}

func splitMT940GVCSegments(text string) ([]mt940GVCSegment, bool) {
	var segments []mt940GVCSegment
	found := false
	position := 0
	for position < len(text) {
		index, code := nextMT940GVC(text, position)
		if index < 0 {
			segments = append(segments, mt940GVCSegment{value: strings.TrimSpace(text[position:])})
			break
		}
		if index > position {
			segments = append(segments, mt940GVCSegment{value: strings.TrimSpace(text[position:index])})
		}
		found = true
		valueStart := index + len(code) + 1
		next, _ := nextMT940GVC(text, valueStart)
		end := len(text)
		if next >= 0 {
			end = next
		}
		segments = append(segments, mt940GVCSegment{code: code, value: strings.TrimSpace(text[valueStart:end])})
		if next < 0 {
			break
		}
		position = next
	}
	return segments, found
}

func nextMT940GVC(text string, from int) (int, string) {
	for i := from; i < len(text); i++ {
		for _, code := range mt940GVCKeys {
			if strings.HasPrefix(text[i:], code+"+") {
				return i, code
			}
		}
	}
	return -1, ""
}

func isMT940CreditorReference(text string) bool {
	if len(text) < 5 || !strings.HasPrefix(text, "RF") {
		return false
	}
	for i := 2; i < len(text); i++ {
		if !mt940UpperOrDigit(text[i]) {
			return false
		}
	}
	return true
}
