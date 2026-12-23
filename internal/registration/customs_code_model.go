package registration

import "time"

// Separate customs trader code states and history vocabulary.
const (
	CustomsCodeStateActive   = "active"
	ActionCustomsCodeLinked  = "customs_code_linked"
	customsCodePointer       = pointerCustomsCode
	reasonCustomsCodesOff    = "customs_codes_not_enabled"
	reasonCustomsCodeTaken   = "customs_code_already_linked"
	reasonTaxpayerCodeLinked = "taxpayer_already_has_customs_code"
)

// CustomsCodeLink is one active one-to-one link from a taxpayer TIN to a
// separate customs trader code when the country pack enables them.
type CustomsCodeLink struct {
	Reference   string    `json:"reference"`
	Taxpayer    string    `json:"taxpayer"`
	TIN         string    `json:"tin"`
	CustomsCode string    `json:"customs_code"`
	State       string    `json:"state"`
	PackVersion string    `json:"pack_version"`
	Revision    int       `json:"revision"`
	CreatedAt   time.Time `json:"created_at"`
}

// CustomsCodeLinkRequest asks to link one separate customs trader code to a
// taxpayer.
type CustomsCodeLinkRequest struct {
	CustomsCode *string `json:"customs_code"`
}
