package filing

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// DraftImportPath fills a return draft from a JSON or CSV file.
const DraftImportPath = "/api/v1/returns/{return}/draft-imports"

// File import reasons fixed by F4g.
const (
	reasonFileFormat   = "file_format"
	reasonFileTooLarge = "file_too_large"
	reasonRowMalformed = "row_malformed"
)

const (
	draftImportFormatJSON = "json"
	draftImportFormatCSV  = "csv"

	pointerImportFile = "/file"

	// maxImportMultipartOverhead bounds multipart headers and the revision
	// part around the file body.
	maxImportMultipartOverhead = 64 << 10

	maxRevisionPartBytes = 128
	csvDataRow           = 2
)

type draftImportInput struct {
	revision      int
	revisionIssue *api.FieldError
	fileName      string
	contentType   string
	content       []byte
	revisionRaw   string
	tooLarge      bool
	missingFile   bool
}

// ImportDraft validates an imported JSON or CSV file through the same shape
// checks as SaveDraft and replaces the draft only when every issue is absent.
func (s *ReturnService) ImportDraft(ctx context.Context, actor auth.Principal,
	ref string, input draftImportInput,
) (ReturnView, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnView{}, err
	}
	var view ReturnView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = s.importDraftInTx(ctx, tx, actor, ref, input)
		return err
	})
	if err != nil {
		return ReturnView{}, err
	}
	return view, nil
}

func (s *ReturnService) importDraftInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, ref string, input draftImportInput,
) (ReturnView, error) {
	record, err := lockReturnForUpdate(ctx, tx, ref)
	if err != nil {
		return ReturnView{}, err
	}
	if err := s.access(tx).authorizeReturnCommand(ctx, returnCommandAuth{
		viewState: record.viewState, owner: record.owner,
		taxpayerReference: record.taxpayerReference, taxType: record.taxType,
		actor: actor,
	}); err != nil {
		return ReturnView{}, err
	}
	if input.tooLarge || fileExceedsLimit(s.uploadLimit(), input.content) {
		return ReturnView{}, &ReturnValidationError{Issues: []api.FieldError{{
			Pointer: pointerImportFile, Reason: reasonFileTooLarge,
			Detail: "file exceeds the pack upload limit",
		}}}
	}
	if input.revisionIssue != nil {
		return ReturnView{}, &ReturnValidationError{Issues: []api.FieldError{*input.revisionIssue}}
	}
	if input.revision != record.draft.Revision {
		return ReturnView{}, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision,
			staleDraftRevisionDetail)
	}
	if input.missingFile {
		return ReturnView{}, &ReturnValidationError{Issues: []api.FieldError{fileFormatIssue(
			"file part is required")}}
	}
	definition, err := pinnedReturnDefinition(s.pack, record)
	if err != nil {
		return ReturnView{}, err
	}
	normalized, issues := parseDraftImportFile(definition, s.pack, input)
	if len(issues) > 0 {
		return ReturnView{}, &ReturnValidationError{Issues: issues}
	}
	nextRevision := record.draft.Revision + 1
	if err := updateReturnDraft(ctx, tx, ref, actor, ReturnDraftContent{Fields: normalized},
		record.draft.Revision, nextRevision); err != nil {
		return ReturnView{}, err
	}
	view := viewForRecord(record, ReturnStateDraft, normalized, nil, nextRevision, actor.ID.String())
	view.Currency = s.pack.Currency
	return view, nil
}

func (s *ReturnService) uploadLimit() int64 {
	if s == nil || s.pack == nil {
		return 0
	}
	return s.pack.Filing.Uploads.MaxBytes
}

func fileExceedsLimit(limit int64, content []byte) bool {
	return limit <= 0 || int64(len(content)) > limit
}

func parseDraftImportFile(definition countrypack.ReturnDefinition, pack *countrypack.Pack,
	input draftImportInput,
) (map[string]json.RawMessage, []api.FieldError) {
	switch draftImportFormat(input) {
	case draftImportFormatJSON:
		return parseDraftImportJSON(definition, pack, input.content)
	case draftImportFormatCSV:
		return parseDraftImportCSV(definition, pack, input.content)
	default:
		return nil, []api.FieldError{fileFormatIssue("only JSON and CSV files are accepted")}
	}
}

func draftImportFormat(input draftImportInput) string {
	ext := strings.ToLower(path.Ext(input.fileName))
	switch ext {
	case ".json":
		return draftImportFormatJSON
	case ".csv":
		return draftImportFormatCSV
	case "":
	default:
		return ""
	}
	mediaType := strings.ToLower(strings.TrimSpace(input.contentType))
	if parsed, _, err := mime.ParseMediaType(mediaType); err == nil {
		mediaType = parsed
	}
	switch mediaType {
	case "application/json":
		return draftImportFormatJSON
	case "text/csv", "application/csv":
		return draftImportFormatCSV
	default:
		return ""
	}
}

func parseDraftImportJSON(definition countrypack.ReturnDefinition, pack *countrypack.Pack,
	data []byte,
) (map[string]json.RawMessage, []api.FieldError) {
	var fields map[string]json.RawMessage
	trimmed := bytes.TrimPrefix(bytes.TrimSpace(data), []byte("\xef\xbb\xbf"))
	if err := json.Unmarshal(trimmed, &fields); err != nil || fields == nil {
		return nil, []api.FieldError{fileFormatIssue(
			"JSON file must be an object keyed by field id")}
	}
	normalized, issues := validateReturnFields(definition, pack, fields)
	return normalized, issues
}

func parseDraftImportCSV(definition countrypack.ReturnDefinition, pack *countrypack.Pack,
	data []byte,
) (map[string]json.RawMessage, []api.FieldError) {
	records, issue := readImportCSV(data)
	if issue != nil {
		return nil, []api.FieldError{*issue}
	}
	header, headerIssue := parseImportCSVHeader(records[0])
	if headerIssue != nil {
		return nil, []api.FieldError{*headerIssue}
	}
	if rowIssue := checkImportCSVRowCount(records, header); rowIssue != nil {
		return nil, []api.FieldError{*rowIssue}
	}
	fields := buildImportCSVFields(definition, header, records[1])
	normalized, issues := validateReturnFields(definition, pack, fields)
	remapImportCSVIssues(issues)
	return normalized, issues
}

func readImportCSV(data []byte) ([][]string, *api.FieldError) {
	trimmed := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	reader := csv.NewReader(bytes.NewReader(trimmed))
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err == nil {
		if len(records) == 0 {
			return nil, fileFormatIssuePtr("CSV file is empty")
		}
		return records, nil
	}
	var parseErr *csv.ParseError
	if errors.As(err, &parseErr) {
		return nil, importRowCSVParseIssue(parseErr)
	}
	return nil, fileFormatIssuePtr("file is not valid CSV")
}

func importRowCSVParseIssue(parseErr *csv.ParseError) *api.FieldError {
	row := parseErr.Line
	if row < 1 {
		row = parseErr.StartLine
	}
	if row < 1 {
		row = 1
	}
	column := parseErr.Column
	if column < 1 {
		column = 1
	}
	issue := importRowIssue(row, strconv.Itoa(column), reasonRowMalformed,
		"row is not valid CSV")
	return &issue
}

func parseImportCSVHeader(raw []string) ([]string, *api.FieldError) {
	header := make([]string, len(raw))
	seen := make(map[string]bool, len(raw))
	for i, cell := range raw {
		name := strings.TrimSpace(cell)
		if name == "" {
			return nil, fileFormatIssuePtr("CSV header row must name every column")
		}
		if seen[name] {
			return nil, fileFormatIssuePtr("CSV header row repeats a column")
		}
		seen[name] = true
		header[i] = name
	}
	return header, nil
}

func checkImportCSVRowCount(records [][]string, header []string) *api.FieldError {
	if len(records) < csvDataRow {
		return fileFormatIssuePtr("CSV file must contain a header row and one data row")
	}
	if len(records) > csvDataRow {
		issue := importRowIssue(csvDataRow+1, "1", reasonRowMalformed,
			"CSV import expects one data row")
		return &issue
	}
	row := records[1]
	if len(row) == len(header) {
		return nil
	}
	column := strconv.Itoa(len(header) + 1)
	if len(row) < len(header) {
		column = header[len(row)]
	}
	issue := importRowIssue(csvDataRow, column, reasonRowMalformed,
		"row has a different number of columns than the header")
	return &issue
}

func buildImportCSVFields(definition countrypack.ReturnDefinition, header, row []string,
) map[string]json.RawMessage {
	types := make(map[string]string, len(definition.Fields))
	for _, field := range definition.Fields {
		types[field.ID] = field.Type
	}
	fields := make(map[string]json.RawMessage, len(header))
	for i, column := range header {
		fields[column] = importCSVCellRaw(types[column], row[i])
	}
	return fields
}

func importCSVCellRaw(fieldType, cell string) json.RawMessage {
	switch fieldType {
	case countrypack.FieldTypeWholeNumber:
		trimmed := strings.TrimSpace(cell)
		if validIntegerToken(trimmed) {
			return json.RawMessage(trimmed)
		}
	case countrypack.FieldTypeBoolean:
		switch cell {
		case "true", "false":
			return json.RawMessage(cell)
		}
	}
	encoded, err := json.Marshal(cell)
	if err != nil {
		return json.RawMessage(`null`)
	}
	return encoded
}

func remapImportCSVIssues(issues []api.FieldError) {
	const fieldsPrefix = "/fields/"
	for i := range issues {
		if rest, ok := strings.CutPrefix(issues[i].Pointer, fieldsPrefix); ok {
			issues[i].Pointer = "/rows/" + strconv.Itoa(csvDataRow) + "/columns/" + rest
		}
	}
}

func fileFormatIssue(detail string) api.FieldError {
	return api.FieldError{Pointer: pointerImportFile, Reason: reasonFileFormat, Detail: detail}
}

func fileFormatIssuePtr(detail string) *api.FieldError {
	issue := fileFormatIssue(detail)
	return &issue
}

func importRowIssue(row int, column, reason, detail string) api.FieldError {
	return api.FieldError{
		Pointer: "/rows/" + strconv.Itoa(row) + "/columns/" + escapePointerToken(column),
		Reason:  reason,
		Detail:  detail,
	}
}

// handleDraftImport serves POST /api/v1/returns/{return}/draft-imports.
func (h returnHandler) handleDraftImport(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	input, err := readDraftImportRequest(w, r, h.service.uploadLimit())
	if err != nil {
		writeReturnResult(w, r, http.StatusOK, nil, err)
		return
	}
	input.revision, input.revisionIssue = parseImportRevision(input.revisionRaw)
	view, err := h.service.ImportDraft(r.Context(), actor, r.PathValue("return"), input)
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func parseImportRevision(text string) (int, *api.FieldError) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0, newFieldIssue(pointerRevision, reasonFieldRequired, "revision is required")
	}
	if !validIntegerToken(trimmed) {
		return 0, newFieldIssue(pointerRevision, reasonFieldWrongType, "revision must be an integer")
	}
	value, err := strconv.ParseInt(trimmed, 10, 32)
	if err != nil || value < 1 {
		return 0, newFieldIssue(pointerRevision, reasonFieldOutOfRange,
			"revision must be a positive integer")
	}
	return int(value), nil
}

func readDraftImportRequest(w http.ResponseWriter, r *http.Request,
	limit int64,
) (draftImportInput, error) {
	input := draftImportInput{}
	envelope := int64(api.MaxRequestBytes)
	if limit > 0 {
		envelope = limit
	}
	r.Body = http.MaxBytesReader(w, r.Body, envelope+maxImportMultipartOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		return input, &ReturnValidationError{Issues: []api.FieldError{fileFormatIssue(
			"request must be multipart/form-data with revision and file parts")}}
	}
	seenRevision, seenFile := false, false
	for {
		part, nextErr := reader.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return importPartError(input, nextErr)
		}
		readImportPart(part, &input, &seenRevision, &seenFile, limit)
		_ = part.Close()
	}
	input.missingFile = !seenFile && !input.tooLarge
	return input, nil
}

func importPartError(input draftImportInput, err error) (draftImportInput, error) {
	if isMaxBytesError(err) {
		input.tooLarge = true
		return input, nil
	}
	return input, &ReturnValidationError{Issues: []api.FieldError{fileFormatIssue(
		"multipart request could not be read")}}
}

func readImportPart(part *multipart.Part, input *draftImportInput,
	seenRevision, seenFile *bool, limit int64,
) {
	switch part.FormName() {
	case "revision":
		readImportRevisionPart(part, input, seenRevision)
	case "file":
		readImportFilePart(part, input, seenFile, limit)
	default:
		_, _ = io.Copy(io.Discard, part)
	}
}

func readImportRevisionPart(part io.Reader, input *draftImportInput, seen *bool) {
	data, err := io.ReadAll(io.LimitReader(part, maxRevisionPartBytes))
	if err != nil {
		return
	}
	if !*seen {
		input.revisionRaw = string(data)
		*seen = true
	}
}

func readImportFilePart(part *multipart.Part, input *draftImportInput,
	seen *bool, limit int64,
) {
	readLimit := int64(api.MaxRequestBytes) + 1
	if limit > 0 {
		readLimit = limit + 1
	}
	data, err := io.ReadAll(io.LimitReader(part, readLimit))
	if err != nil {
		if isMaxBytesError(err) {
			input.tooLarge = true
		}
		return
	}
	if limit > 0 && int64(len(data)) > limit {
		input.tooLarge = true
		return
	}
	if !*seen {
		input.fileName = part.FileName()
		input.contentType = part.Header.Get("Content-Type")
		input.content = data
		*seen = true
	}
}

func isMaxBytesError(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}
