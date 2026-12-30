package payments

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

// Tourist claim batch routes and stable states.
const (
	TouristClaimBatchesPath = "/api/v1/tourist-claim-batches"
	TouristClaimBatchPath   = TouristClaimBatchesPath + "/{batch}"

	TouristClaimBatchStateQueued   = "queued"
	TouristClaimBatchStateRunning  = "running"
	TouristClaimBatchStateComplete = "complete"

	TouristClaimBatchRowPending  = "pending"
	TouristClaimBatchRowAccepted = "accepted"
	TouristClaimBatchRowRefused  = "refused"

	touristClaimBatchKind         = "tourist_claim_batch"
	touristClaimBatchReferenceTag = "touristbatch-"
	touristClaimBatchFilePointer  = "/file"
	touristClaimBatchFileReason   = "file_malformed"
	touristClaimBatchRowReason    = "malformed_row"
	touristClaimBatchFormatJSON   = "json"
	touristClaimBatchFormatCSV    = "csv"
)

const (
	touristClaimBatchFileDetail = "Upload a JSON array of claim objects or a CSV file with one claim per row."
	touristClaimBatchRowDetail  = "The row is not a valid claim request."
)

var errTouristClaimBatchFile = errors.New("tourist claim batch file is malformed")

// TouristClaimBatch is one uploaded operator claim file with its row results.
type TouristClaimBatch struct {
	Reference     string                 `json:"reference"`
	State         string                 `json:"state"`
	TotalRows     int                    `json:"total_rows"`
	ProcessedRows int                    `json:"processed_rows"`
	AcceptedRows  int                    `json:"accepted_rows"`
	RefusedRows   int                    `json:"refused_rows"`
	Revision      int                    `json:"revision"`
	CreatedAt     time.Time              `json:"created_at"`
	StatusLink    string                 `json:"status_link"`
	Rows          []TouristClaimBatchRow `json:"rows"`
}

// TouristClaimBatchRow is the result of one row in an uploaded claim file.
type TouristClaimBatchRow struct {
	Row            int              `json:"row"`
	Outcome        string           `json:"outcome"`
	ClaimReference string           `json:"claim_reference,omitempty"`
	Issues         []api.FieldError `json:"issues,omitempty"`
}

// TouristClaimBatchUpload is one uploaded file and its metadata.
type TouristClaimBatchUpload struct {
	FileName    string
	ContentType string
	Content     []byte
}

func touristClaimBatchStatusLink(reference string) string {
	return TouristClaimBatchesPath + "/" + reference
}

func newBatchToken() string {
	return strings.ToLower(rand.Text())
}

func touristClaimBatchDigest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func touristClaimBatchFileIssue() error {
	return newFieldValidationError(api.FieldError{
		Pointer: touristClaimBatchFilePointer,
		Reason:  touristClaimBatchFileReason,
		Detail:  touristClaimBatchFileDetail,
	})
}

func touristClaimBatchRowIssue() api.FieldError {
	return api.FieldError{Pointer: "/", Reason: touristClaimBatchRowReason, Detail: touristClaimBatchRowDetail}
}

func detectTouristClaimBatchFormat(fileName, contentType string) string {
	name := strings.ToLower(strings.TrimSpace(fileName))
	switch {
	case strings.HasSuffix(name, ".json"):
		return touristClaimBatchFormatJSON
	case strings.HasSuffix(name, ".csv"):
		return touristClaimBatchFormatCSV
	}
	media, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(contentType)), ";")
	switch strings.TrimSpace(media) {
	case "application/json", "text/json":
		return touristClaimBatchFormatJSON
	case "text/csv", "application/csv":
		return touristClaimBatchFormatCSV
	default:
		return ""
	}
}

func trimmedBatchContent(content []byte) []byte {
	trimmed := bytes.TrimSpace(content)
	return bytes.TrimPrefix(trimmed, []byte("\xef\xbb\xbf"))
}

func parseTouristClaimBatchFile(fileName, contentType string, content []byte) (string, []json.RawMessage, error) {
	trimmed := trimmedBatchContent(content)
	if len(trimmed) == 0 {
		return "", nil, errTouristClaimBatchFile
	}
	format := detectTouristClaimBatchFormat(fileName, contentType)
	if format == "" {
		format = touristClaimBatchFormatCSV
		if trimmed[0] == '[' {
			format = touristClaimBatchFormatJSON
		}
	}
	var rows []json.RawMessage
	var err error
	switch format {
	case touristClaimBatchFormatJSON:
		rows, err = parseTouristClaimBatchJSON(trimmed)
	case touristClaimBatchFormatCSV:
		rows, err = parseTouristClaimBatchCSV(trimmed)
	}
	if err != nil {
		return "", nil, errTouristClaimBatchFile
	}
	return format, rows, nil
}

func parseTouristClaimBatchJSON(content []byte) ([]json.RawMessage, error) {
	var rows []json.RawMessage
	if err := json.Unmarshal(content, &rows); err != nil || len(rows) == 0 {
		return nil, errTouristClaimBatchFile
	}
	for _, row := range rows {
		trimmed := bytes.TrimSpace(row)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return nil, errTouristClaimBatchFile
		}
	}
	return rows, nil
}

var touristClaimBatchCSVColumns = map[string]bool{
	fieldTravellerDocument: true,
	fieldPlannedDeparture:  true,
	fieldPayoutMode:        true,
	fieldInvoices:          true,
	"seller_registration":  true,
	"invoice_number":       true,
	"invoice_day":          true,
	"spend":                true,
	"vat":                  true,
}

func parseTouristClaimBatchCSV(content []byte) ([]json.RawMessage, error) {
	reader := csv.NewReader(bytes.NewReader(content))
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil || len(records) < 2 {
		return nil, errTouristClaimBatchFile
	}
	header, err := batchCSVHeader(records[0])
	if err != nil {
		return nil, err
	}
	rows := make([]json.RawMessage, 0, len(records)-1)
	for _, record := range records[1:] {
		if len(record) != len(header) {
			return nil, errTouristClaimBatchFile
		}
		row, err := batchCSVClaim(header, record)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func batchCSVHeader(record []string) ([]string, error) {
	if len(record) == 0 {
		return nil, errTouristClaimBatchFile
	}
	header := make([]string, len(record))
	seen := make(map[string]bool, len(record))
	for i, raw := range record {
		name := strings.TrimSpace(raw)
		if !touristClaimBatchCSVColumns[name] || seen[name] {
			return nil, errTouristClaimBatchFile
		}
		seen[name] = true
		header[i] = name
	}
	return header, nil
}

func batchCSVClaim(header, record []string) (json.RawMessage, error) {
	claim := make(map[string]any)
	invoice := make(map[string]string)
	hasInvoiceColumn := false
	invoicesRaw := ""
	hasInvoicesColumn := false
	for i, name := range header {
		value := record[i]
		switch name {
		case fieldTravellerDocument, fieldPlannedDeparture, fieldPayoutMode:
			claim[name] = value
		case fieldInvoices:
			invoicesRaw, hasInvoicesColumn = strings.TrimSpace(value), true
		default:
			hasInvoiceColumn = true
			invoice[name] = value
		}
	}
	if hasInvoicesColumn && invoicesRaw != "" {
		if !json.Valid([]byte(invoicesRaw)) {
			return nil, errTouristClaimBatchFile
		}
		claim[fieldInvoices] = json.RawMessage(invoicesRaw)
	} else if hasInvoiceColumn {
		claim[fieldInvoices] = []map[string]string{invoice}
	}
	encoded, err := json.Marshal(claim)
	if err != nil {
		return nil, errTouristClaimBatchFile
	}
	return encoded, nil
}

func decodeTouristClaimBatchRow(raw []byte) (TouristClaimRequest, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var request TouristClaimRequest
	if err := decoder.Decode(&request); err != nil {
		return TouristClaimRequest{}, false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return TouristClaimRequest{}, false
	}
	return request, true
}
