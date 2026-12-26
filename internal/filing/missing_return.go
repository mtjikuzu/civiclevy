package filing

import (
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ActionFilingMissingReturnNotice is the notice-family event published when a
// paper document is named missing from a received batch.
const ActionFilingMissingReturnNotice = "filing_missing_return_notice"

// MissingReturnNoticePayload is the typed payload of the
// filing_missing_return_notice notice event. It carries identifiers and
// filing facts only; the shared notice receiver resolves the taxpayer's
// masked contact details from the registry profile.
type MissingReturnNoticePayload struct {
	NoticeNumber          string `json:"notice_number"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	RegistrationReference string `json:"registration_reference"`
	Obligation            string `json:"obligation"`
	ReturnType            string `json:"return_type"`
	PeriodStart           string `json:"period_start"`
	PeriodEnd             string `json:"period_end"`
	Document              string `json:"document"`
	ReceiptReference      string `json:"receipt_reference"`
	StampDate             string `json:"stamp_date"`
	Office                string `json:"office"`
}

// Schema names the version 1 missing return notice payload.
func (MissingReturnNoticePayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("FilingMissingReturnNotice")
}
