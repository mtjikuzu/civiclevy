// Package disputecontract defines the Audit and Appeals messages consumed by Accounting.
package disputecontract

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Audit owns these two actions. Each change has its own effective instant.
const (
	Source     = "urn:civiclevy:audit"
	TypePrefix = "io.civiclevy.audit."
	Placed     = "dispute_hold_placed"
	Lifted     = "dispute_hold_lifted"
)

// Schema returns the v1 schema identifier for a supported action.
func Schema(action string) string {
	switch action {
	case Placed:
		return "DisputeHoldPlaced"
	case Lifted:
		return "DisputeHoldLifted"
	}
	return ""
}

// Change identifies the same liability and amount on placement and lift.
type Change struct {
	HoldReference      string    `json:"hold_reference"`
	LiabilityReference string    `json:"liability_reference"`
	Amount             string    `json:"amount"`
	EffectiveAt        time.Time `json:"effective_at"`
}

// Payload carries the versioned change in the CloudEvent data.
type Payload struct {
	domain.PayloadSchema
	Change
}
