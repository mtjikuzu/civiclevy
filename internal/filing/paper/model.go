package paper

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

// Paper channel paths served by paper.NewHandler.
const (
	PaperReceiptsPath                    = "/api/v1/paper-receipts"
	PaperDocumentsPath                   = "/api/v1/paper-documents/{document}"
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
	pointerTin         = "/tin"
	pointerReturnType  = "/return_type"
	pointerPeriodStart = "/period_start"
	pointerStampDate   = "/stamp_date"
	pointerOffice      = "/office"
	pointerObligation  = "/obligation"
	pointerRoles       = "/roles"
	pointerChannel     = "/channel"

	reasonRequired         = "required"
	reasonInvalidTIN       = "invalid_tin"
	reasonUnknownCode      = "unknown_code"
	reasonInvalidFormat    = "invalid_format"
	reasonStampFuture      = "stamp_date_in_future"
	reasonStampTooOld      = "stamp_date_too_old"
	reasonDefinitionAbsent = "definition_not_found"

	documentReferencePrefix = "paper-"
)

// ReceiptInput is the body of POST /api/v1/paper-receipts. PeriodStart names
// the obligation's period and StampDate is the statutory local day stamped at
// the counter.
type ReceiptInput struct {
	TIN         string `json:"tin"`
	ReturnType  string `json:"return_type"`
	PeriodStart string `json:"period_start"`
	StampDate   string `json:"stamp_date"`
	Office      string `json:"office"`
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
}

// DocumentView is the served shape of one counter paper document.
type DocumentView struct {
	Reference             string      `json:"reference"`
	Receipt               ReceiptView `json:"receipt"`
	RegistrationReference string      `json:"registration_reference"`
	ReturnType            string      `json:"return_type"`
	Obligation            string      `json:"obligation"`
	StampDate             string      `json:"stamp_date"`
	Office                string      `json:"office"`
	CaptureMode           string      `json:"capture_mode"`
	State                 string      `json:"state"`
	Batch                 string      `json:"batch"`
	BarcodeToken          string      `json:"barcode_token"`
	ReceivedBy            string      `json:"received_by"`
	ResultingReturn       string      `json:"resulting_return"`
	ResultingVersion      int         `json:"resulting_version"`
	Revision              int         `json:"revision"`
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
