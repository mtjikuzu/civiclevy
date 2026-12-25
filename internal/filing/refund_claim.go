package filing

import "github.com/mtjikuzu/civiclevy/internal/domain"

// Refund claim flag contract names shared with api/asyncapi-filing.yaml.
const (
	// ActionRefundClaimFlagged is the Filing event published when an assessed
	// credit exceeds the pack's refund verification threshold.
	ActionRefundClaimFlagged = "refund_claim_flagged"
	// SchemaRefundClaimFlagged names the refund claim flag payload.
	SchemaRefundClaimFlagged = "RefundClaimFlagged"
)

// RefundClaimFlagged is the version 1 payload of a refund_claim_flagged event.
// Amount is the signed assessed amount at the pack scale; a credit is
// negative.
type RefundClaimFlagged struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
	Return        string `json:"return"`
	Version       int    `json:"version"`
	Amount        string `json:"amount"`
}

// Schema identifies RefundClaimFlagged as a version 1 Filing payload.
func (RefundClaimFlagged) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaRefundClaimFlagged)
}
