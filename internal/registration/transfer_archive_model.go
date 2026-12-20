package registration

import "time"

// Physical archive receipt vocabulary. The paper archive barcode is optional
// and never blocks the digital dossier handover or acceptance.
const (
	ActionArchiveReceiptRecorded = "archive_receipt_recorded"
	physicalArchivePointer       = "/barcode"
	reasonPhysicalArchiveOff     = "physical_archive_not_enabled"
	reasonArchiveState           = "transfer_not_accepted"
)

// PhysicalArchiveReceipt is one recorded paper archive barcode receipt on an
// accepted transfer. Recording the same barcode twice returns the original
// receipt without adding history or changing the destination office.
type PhysicalArchiveReceipt struct {
	Reference   string    `json:"reference"`
	Transfer    string    `json:"transfer"`
	Taxpayer    string    `json:"taxpayer"`
	Barcode     string    `json:"barcode"`
	Office      string    `json:"office"`
	ReceivedBy  string    `json:"received_by"`
	PackVersion string    `json:"pack_version"`
	ReceivedAt  time.Time `json:"received_at"`
}

// RecordArchiveReceiptRequest asks to record one physical archive barcode and
// its receipt on the transfer history.
type RecordArchiveReceiptRequest struct {
	Barcode *string `json:"barcode"`
}
