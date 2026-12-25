package filing

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ActionFilingFactOfFilingReceipt is the notice-family event published when a
// counter receipt is recorded for a paper document.
const ActionFilingFactOfFilingReceipt = "filing_fact_of_filing_receipt"

// FactOfFilingReceiptPayload is the typed payload of the fact-of-filing
// receipt notice event.
type FactOfFilingReceiptPayload struct {
	Document              string    `json:"document"`
	Receipt               string    `json:"receipt"`
	Obligation            string    `json:"obligation"`
	RegistrationReference string    `json:"registration_reference"`
	TaxpayerReference     string    `json:"taxpayer_reference"`
	ReturnType            string    `json:"return_type"`
	PeriodStart           string    `json:"period_start"`
	PeriodEnd             string    `json:"period_end"`
	StampDate             string    `json:"stamp_date"`
	Office                string    `json:"office"`
	Serial                string    `json:"serial"`
	Digest                string    `json:"digest"`
	IssuedAt              time.Time `json:"issued_at"`
	Incomplete            bool      `json:"incomplete"`
	MissingAttachments    []string  `json:"missing_attachments"`
}

// Schema names the version 1 fact-of-filing receipt payload.
func (FactOfFilingReceiptPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("FilingFactOfFilingReceipt")
}
