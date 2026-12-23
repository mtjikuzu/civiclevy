// Package migration previews and imports bulk migration batches. Preview writes no business
// records. CSV and JSON batches share one dry-run validation path: required
// fields, TIN format, identifier validity, repeated identifiers within the
// batch and conflicts against the register.
package migration

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

// Batch formats accepted by the preview endpoint.
const (
	FormatJSON = "json"
	FormatCSV  = "csv"
)

// Row statuses reported by the dry run.
const (
	StatusPassed = "passed"
	StatusFailed = "failed"
)

// Row statuses reported by migration screening.
const (
	StatusAdmitted    = "admitted"
	StatusQuarantined = "quarantined"
)

// Quarantine record states.
const (
	StateQuarantined = "quarantined"
	StateReleased    = "released"
)

// Machine reasons attached to row issues.
const (
	ReasonMissing           = "missing"
	ReasonMalformedTIN      = "malformed_tin"
	ReasonInvalidIdentifier = "invalid_identifier"
	ReasonDuplicateInBatch  = "duplicate_in_batch"
	ReasonAlreadyRegistered = "already_registered"
)

// Field names used in issue reports.
const (
	FieldState          = "state"
	FieldTIN            = "tin"
	FieldKind           = "kind"
	FieldIssuer         = "issuer"
	FieldDocumentKind   = "document_kind"
	FieldDocumentNumber = "document_number"
	FieldOfficialName   = "official_name"
)

// ErrMalformedBatch reports an unreadable batch body and maps to HTTP 400.
var ErrMalformedBatch = domain.NewError(domain.CodeBadRequest, "invalid batch")

// RowInput is one migration row supplied in a JSON batch.
type RowInput struct {
	Phone          *string `json:"phone,omitempty"`
	RowKey         string  `json:"row_key,omitempty"`
	BirthDate      *string `json:"birth_date,omitempty"`
	CompanyNumber  *string `json:"company_number,omitempty"`
	Address        *string `json:"address,omitempty"`
	TIN            *string `json:"tin,omitempty"`
	Kind           *string `json:"kind,omitempty"`
	Issuer         *string `json:"issuer,omitempty"`
	DocumentKind   *string `json:"document_kind,omitempty"`
	DocumentNumber *string `json:"document_number,omitempty"`
	OfficialName   *string `json:"official_name,omitempty"`
	Source         *string `json:"source,omitempty"`
	Worth          *string `json:"worth,omitempty"`
}

// PreviewRequest is the JSON batch body. Rows carry no implicit row number;
// the response numbers rows from 1 in the order supplied.
type PreviewRequest struct {
	Rows []RowInput `json:"rows"`
}

// PreviewResult is the dry-run report for a batch.
type PreviewResult struct {
	Manifest  *SourceManifest `json:"manifest,omitempty"`
	Clusters  []Cluster       `json:"clusters,omitempty"`
	Format    string          `json:"format"`
	CheckedAt time.Time       `json:"checked_at"`
	Total     int             `json:"total"`
	Passed    int             `json:"passed"`
	Failed    int             `json:"failed"`
	Rows      []PreviewRow    `json:"rows"`
	Issues    []PreviewIssue  `json:"issues"`
}

// PreviewRow is one row outcome in the report.
type PreviewRow struct {
	Row    int    `json:"row"`
	Status string `json:"status"`
}

// PreviewIssue is one row-level finding with a safe detail.
type PreviewIssue struct {
	Row    int    `json:"row"`
	Field  string `json:"field"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// ReleaseRequest names the quarantine record whose corrected evidence an
// officer asks to recheck and release into the active register.
type ReleaseRequest struct {
	Reference string `json:"reference"`
}

// OperatorScreenRequest is a synthetic vendor or importer batch screened for
// unregistered operators. Batch keys idempotent quarantine records; Threshold
// is the minimum materiality, in the pack currency, for a row to become a lead.
type OperatorScreenRequest struct {
	Batch     string     `json:"batch"`
	Threshold string     `json:"threshold"`
	Rows      []RowInput `json:"rows"`
}

// ScreenResult is the outcome of screening migrated records. Complete records
// are admitted to the active register; incomplete records are quarantined and
// contribute nothing to ActiveCount.
type ScreenResult struct {
	Format      string         `json:"format"`
	CheckedAt   time.Time      `json:"checked_at"`
	Total       int            `json:"total"`
	Admitted    int            `json:"admitted"`
	Quarantined int            `json:"quarantined"`
	ActiveCount int64          `json:"active_count"`
	Rows        []ScreenRow    `json:"rows"`
	Issues      []PreviewIssue `json:"issues"`
}

// ScreenRow is one screened row outcome with its quarantine and draft
// references when quarantined.
type ScreenRow struct {
	Row                 int    `json:"row"`
	Status              string `json:"status"`
	QuarantineReference string `json:"quarantine_reference,omitempty"`
	DraftReference      string `json:"draft_reference,omitempty"`
}

// QuarantineRecord is one dormant, unverified migrated record held outside
// the active register with a reference to its partial correction draft.
type QuarantineRecord struct {
	Reference         string     `json:"reference"`
	Source            string     `json:"source,omitempty"`
	SourceRow         int        `json:"source_row,omitempty"`
	TIN               string     `json:"tin,omitempty"`
	Kind              string     `json:"kind,omitempty"`
	Reason            string     `json:"reason"`
	DraftReference    string     `json:"draft_reference"`
	TaxpayerReference string     `json:"taxpayer_reference,omitempty"`
	Office            string     `json:"office"`
	State             string     `json:"state"`
	Verified          bool       `json:"verified"`
	Dormant           bool       `json:"dormant"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	ReleasedAt        *time.Time `json:"released_at,omitempty"`
}

// ReleaseResult reports whether a quarantined record was released or why it
// remains quarantined.
type ReleaseResult struct {
	Reference         string         `json:"reference"`
	State             string         `json:"state"`
	Released          bool           `json:"released"`
	Verified          bool           `json:"verified"`
	Dormant           bool           `json:"dormant"`
	TaxpayerReference string         `json:"taxpayer_reference,omitempty"`
	TIN               string         `json:"tin,omitempty"`
	ActiveCount       int64          `json:"active_count"`
	Issues            []PreviewIssue `json:"issues"`
}

// batchRow is the parsed form shared by both formats. Row is the reported row
// number; when zero the parser assigns the 1-based position.
type batchRow struct {
	Row int
	RowInput
}

func parseBatch(format string, data []byte) ([]batchRow, error) {
	switch format {
	case FormatJSON:
		return parseJSONBatch(data)
	case FormatCSV:
		return parseCSVBatch(data)
	default:
		return nil, ErrMalformedBatch
	}
}

func parseJSONBatch(data []byte) ([]batchRow, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var req PreviewRequest
	if err := dec.Decode(&req); err != nil {
		return nil, ErrMalformedBatch
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return nil, ErrMalformedBatch
	}
	out := make([]batchRow, 0, len(req.Rows))
	for i, input := range req.Rows {
		out = append(out, batchRow{Row: i + 1, RowInput: input})
	}
	return out, nil
}

var csvColumns = []string{
	"row", "tin", "kind", "issuer", "document_kind", "document_number", "official_name",
}

func parseCSVBatch(data []byte) ([]batchRow, error) {
	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return nil, ErrMalformedBatch
	}
	if len(header) == 0 {
		return nil, ErrMalformedBatch
	}
	colIndex, err := csvHeaderIndex(header)
	if err != nil {
		return nil, err
	}
	var out []batchRow
	position := 0
	for {
		record, readErr := reader.Read()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, ErrMalformedBatch
		}
		position++
		row, err := csvRecord(record, colIndex, position)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

func csvHeaderIndex(header []string) (map[string]int, error) {
	if len(header) < len(csvColumns) {
		return nil, ErrMalformedBatch
	}
	index := make(map[string]int, len(header))
	for i, name := range header {
		clean := strings.ToLower(strings.TrimSpace(name))
		if _, exists := index[clean]; exists {
			return nil, ErrMalformedBatch
		}
		switch clean {
		case "phone", "row_key", "birth_date", "company_number", "address":
		default:
			if !slices.Contains(csvColumns, clean) {
				return nil, ErrMalformedBatch
			}
		}
		index[clean] = i
	}
	for _, name := range csvColumns {
		if _, ok := index[name]; !ok {
			return nil, ErrMalformedBatch
		}
	}
	return index, nil
}

func csvRecord(record []string, index map[string]int, position int) (batchRow, error) {
	if len(record) != len(index) {
		return batchRow{}, ErrMalformedBatch
	}
	rowNumber, err := strconv.Atoi(strings.TrimSpace(record[index["row"]]))
	if err != nil || rowNumber < 1 {
		rowNumber = position
	}
	value := func(column string) *string {
		i, ok := index[column]
		if !ok {
			return nil
		}
		cell := strings.TrimSpace(record[i])
		if cell == "" {
			return nil
		}
		return &cell
	}
	return batchRow{
		Row: rowNumber,
		RowInput: RowInput{
			Phone: value("phone"), RowKey: derefTrim(value("row_key")), BirthDate: value("birth_date"), CompanyNumber: value("company_number"), Address: value("address"),
			TIN:            value("tin"),
			Kind:           value("kind"),
			Issuer:         value("issuer"),
			DocumentKind:   value("document_kind"),
			DocumentNumber: value("document_number"),
			OfficialName:   value("official_name"),
		},
	}, nil
}

func validateRequired(field, reason string, value *string, issues *[]PreviewIssue) bool {
	if value == nil || strings.TrimSpace(*value) == "" {
		*issues = append(*issues, PreviewIssue{Field: field, Reason: reason, Detail: field + " is required"})
		return false
	}
	return true
}

func validateRowTIN(input RowInput, pack *countrypack.Pack, issues *[]PreviewIssue) (string, bool) {
	if !validateRequired(FieldTIN, ReasonMissing, input.TIN, issues) {
		return "", false
	}
	value := strings.TrimSpace(*input.TIN)
	rule := pack.TINRule()
	if !rule.ValidTIN(value) {
		*issues = append(*issues, PreviewIssue{Field: FieldTIN, Reason: ReasonMalformedTIN,
			Detail: "does not match the configured TIN format and checksum"})
		return "", false
	}
	return value, true
}

func validateRowKey(input RowInput, pack *countrypack.Pack, issues *[]PreviewIssue) (duplicate.Key, bool) {
	required := []struct {
		field string
		value *string
	}{
		{FieldKind, input.Kind},
		{FieldIssuer, input.Issuer},
		{FieldDocumentKind, input.DocumentKind},
		{FieldDocumentNumber, input.DocumentNumber},
		{FieldOfficialName, input.OfficialName},
	}
	complete := true
	for _, item := range required {
		if !validateRequired(item.field, ReasonMissing, item.value, issues) {
			complete = false
		}
	}
	if !complete {
		return duplicate.Key{}, false
	}
	key, full, err := duplicate.NormalizeKey(duplicate.Subject{
		Kind:         *input.Kind,
		Issuer:       *input.Issuer,
		DocumentKind: *input.DocumentKind,
		Number:       *input.DocumentNumber,
		OfficialName: *input.OfficialName,
	}, pack)
	if err != nil || !full {
		*issues = append(*issues, PreviewIssue{Field: FieldDocumentNumber, Reason: ReasonInvalidIdentifier,
			Detail: "identifier does not satisfy the configured format and issuers"})
		return duplicate.Key{}, false
	}
	return key, true
}

func keyFingerprint(key duplicate.Key) string {
	return fmt.Sprintf("%s|%s|%s|%s", key.Kind, key.Issuer, key.DocumentKind, key.Number)
}
