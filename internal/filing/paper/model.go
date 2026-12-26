package paper

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

// Paper channel paths served by paper.NewHandler.
const (
	PaperReceiptsPath                    = "/api/v1/paper-receipts"
	PaperDocumentsPath                   = "/api/v1/paper-documents/{document}"
	PaperDocumentDiscardPath             = "/api/v1/paper-documents/{document}/discard"
	BarcodeDecodingPath                  = "/api/v1/paper-barcodes/decoding"
	FilingReceiptPrintsPath              = "/api/v1/filing-receipts/{reference}/prints"
	PrepopulatedReturnsForObligationPath = "/api/v1/obligations/{obligation}/prepopulated-returns"
	PrepopulatedReturnPrintsPath         = "/api/v1/prepopulated-returns/{id}/prints"
)

// DocumentStateReceived is the state a counter document starts in when its
// capture mode waits for batch assembly or a decoded barcode payload.
const DocumentStateReceived = "received"

// DocumentStateInCapture is the state of a front-capture document whose
// capture attempt is open for the intake officer.
const DocumentStateInCapture = "in_capture"

// Pre-populated return states.
const (
	PrepopulatedStateCreated = "created"
	PrepopulatedStateIssued  = "issued"
	PrepopulatedStateFiled   = "filed"
)

const (
	jsonNull           = "null"
	pointerTin         = "/tin"
	pointerReturnType  = "/return_type"
	pointerPeriodStart = "/period_start"
	pointerStampDate   = "/stamp_date"
	pointerOffice      = "/office"
	pointerObligation  = "/obligation"
	pointerRoles       = "/roles"
	pointerChannel     = "/channel"
	pointerAttachments = "/attachments"

	reasonRequired          = "required"
	reasonInvalidTIN        = "invalid_tin"
	reasonUnknownCode       = "unknown_code"
	reasonInvalidFormat     = "invalid_format"
	reasonStampFuture       = "stamp_date_in_future"
	reasonStampTooOld       = "stamp_date_too_old"
	reasonDefinitionAbsent  = "definition_not_found"
	reasonAttachmentMissing = "attachment_missing"
	reasonNotAllowed        = "not_allowed"
	reasonMismatch          = "mismatch"

	documentReferencePrefix = "paper-"
)

// ReceiptInput is the body of POST /api/v1/paper-receipts. PeriodStart names
// the obligation's period and StampDate is the statutory local day stamped at
// the counter. Document names a missing paper document being presented again;
// empty records a new counter receipt.
type ReceiptInput struct {
	TIN         string         `json:"tin"`
	ReturnType  string         `json:"return_type"`
	PeriodStart string         `json:"period_start"`
	StampDate   string         `json:"stamp_date"`
	Office      string         `json:"office"`
	Document    string         `json:"document,omitempty"`
	Attachments AttachmentList `json:"attachments,omitempty"`
}

// AttachmentInput records one attachment presented at the counter for a
// checklist slot: the evidence mechanism's reference and its lowercase SHA-256
// digest. Code is normally sent as code; checklist_code is accepted as an
// alias.
type AttachmentInput struct {
	Code              string `json:"code"`
	EvidenceReference string `json:"evidence_reference"`
	Digest            string `json:"digest"`
}

// AttachmentList is a list of counter attachments. The wire form is an array
// of objects; an object keyed by checklist code with the evidence reference
// and digest is also accepted.
type AttachmentList []AttachmentInput

// UnmarshalJSON accepts either an array of attachment objects or an object
// keyed by checklist code.
func (l *AttachmentList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == jsonNull {
		*l = nil
		return nil
	}
	if trimmed[0] == '{' {
		return l.unmarshalMap(trimmed)
	}
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return fmt.Errorf("attachments must be a list")
	}
	out := make(AttachmentList, 0, len(raw))
	for _, item := range raw {
		entry, err := decodeAttachmentFields(item)
		if err != nil {
			return err
		}
		out = append(out, entry)
	}
	*l = out
	return nil
}

func (l *AttachmentList) unmarshalMap(data []byte) error {
	var raw map[string]map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("attachments must be keyed by checklist code")
	}
	out := make(AttachmentList, 0, len(raw))
	for code, item := range raw {
		entry, err := decodeAttachmentFields(item)
		if err != nil {
			return err
		}
		if entry.Code == "" {
			entry.Code = code
		}
		out = append(out, entry)
	}
	*l = out
	return nil
}

func decodeAttachmentFields(item map[string]json.RawMessage) (AttachmentInput, error) {
	var entry AttachmentInput
	if err := decodeOptionalString(item, "code", &entry.Code); err != nil {
		return AttachmentInput{}, err
	}
	if entry.Code == "" {
		if err := decodeOptionalString(item, "checklist_code", &entry.Code); err != nil {
			return AttachmentInput{}, err
		}
	}
	if err := decodeOptionalString(item, "evidence_reference", &entry.EvidenceReference); err != nil {
		return AttachmentInput{}, err
	}
	if err := decodeOptionalString(item, "digest", &entry.Digest); err != nil {
		return AttachmentInput{}, err
	}
	return entry, nil
}

func decodeOptionalString(item map[string]json.RawMessage, key string, dst *string) error {
	raw, present := item[key]
	if !present || string(bytes.TrimSpace(raw)) == jsonNull {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s must be a string", key)
	}
	return nil
}

// AttachmentView is one attachment recorded for a counter document.
type AttachmentView struct {
	Code              string `json:"code"`
	EvidenceReference string `json:"evidence_reference"`
	Digest            string `json:"digest"`
	RecordedBy        string `json:"recorded_by"`
}

// ReceiptView is the signed fact-of-filing receipt served with its document.
type ReceiptView struct {
	Reference           string     `json:"reference"`
	Kind                string     `json:"kind"`
	Serial              string     `json:"serial"`
	Digest              string     `json:"digest"`
	FiledAt             time.Time  `json:"filed_at"`
	FiledOn             string     `json:"filed_on"`
	IssuedAt            time.Time  `json:"issued_at"`
	CredentialReference string     `json:"credential_reference"`
	Credential          string     `json:"credential"`
	PrintCount          int        `json:"print_count"`
	RevokedAt           *time.Time `json:"revoked_at,omitempty"`
	Incomplete          bool       `json:"incomplete"`
	MissingAttachments  []string   `json:"missing_attachments"`
}

// DocumentView is the served shape of one counter paper document.
type DocumentView struct {
	Reference             string            `json:"reference"`
	Receipt               ReceiptView       `json:"receipt"`
	RegistrationReference string            `json:"registration_reference"`
	ReturnType            string            `json:"return_type"`
	Obligation            string            `json:"obligation"`
	StampDate             string            `json:"stamp_date"`
	Office                string            `json:"office"`
	CaptureMode           string            `json:"capture_mode"`
	State                 string            `json:"state"`
	Batch                 string            `json:"batch"`
	BarcodeToken          string            `json:"barcode_token"`
	ReceivedBy            string            `json:"received_by"`
	ResultingReturn       string            `json:"resulting_return"`
	ResultingVersion      int               `json:"resulting_version"`
	Revision              int               `json:"revision"`
	Incomplete            bool              `json:"incomplete"`
	MissingAttachments    []string          `json:"missing_attachments"`
	Attachments           []AttachmentView  `json:"attachments"`
	Capture               *CaptureWorkspace `json:"capture,omitempty"`
}

// PrintView is the paper document returned by a print or reprint. The first
// print is the original (copy false, copy_number 0); every later print is a
// copy marked with its print number. PrintNumber is the count of recorded
// prints for the receipt.
type PrintView struct {
	DocumentView
	PrintNumber int       `json:"print_number"`
	Copy        bool      `json:"copy"`
	CopyNumber  int       `json:"copy_number"`
	PrintedBy   string    `json:"printed_by"`
	PrintedAt   time.Time `json:"printed_at"`
}

// PrepopulatedReturnView is the served shape of a pre-populated paper form for
// one obligation, with the taxpayer details and period needed to print it.
type PrepopulatedReturnView struct {
	Reference             string `json:"reference"`
	Obligation            string `json:"obligation"`
	RegistrationReference string `json:"registration_reference"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	TIN                   string `json:"tin"`
	ReturnType            string `json:"return_type"`
	PeriodStart           string `json:"period_start"`
	PeriodEnd             string `json:"period_end"`
	State                 string `json:"state"`
	BarcodeToken          string `json:"barcode_token"`
	PrintCount            int    `json:"print_count"`
}

// PrepopulatedPrintView is a pre-populated return returned by a print or
// reprint, with the recorded print number and officer.
type PrepopulatedPrintView struct {
	PrepopulatedReturnView
	PrintNumber int       `json:"print_number"`
	Copy        bool      `json:"copy"`
	CopyNumber  int       `json:"copy_number"`
	PrintedBy   string    `json:"printed_by"`
	PrintedAt   time.Time `json:"printed_at"`
}

// ValidationError carries every field issue of one refused counter receipt.
type ValidationError struct {
	Issues []api.FieldError
}

// Error implements error.
func (e *ValidationError) Error() string {
	return "paper receipt validation failed"
}
