package accounting

import "github.com/mtjikuzu/civiclevy/internal/accountingcontract"

// Filing handoff identifiers and shared reply markers used by the double.
const (
	// FilingSource is the CloudEvents source of handoff requests accounting consumes.
	FilingSource = "urn:civiclevy:filing"
	// FilingHandoffRequestedType is the CloudEvents type of a handoff request.
	FilingHandoffRequestedType = "io.civiclevy.filing.liability_handoff_requested"
	// Destination is the dispatcher destination for handoff requests.
	Destination = "accounting"

	ActionLiabilityHandoffAcknowledged = accountingcontract.ActionLiabilityHandoffAcknowledged
	ActionLiabilityHandoffRefused      = accountingcontract.ActionLiabilityHandoffRefused
	SchemaLiabilityHandoffAcknowledged = accountingcontract.SchemaLiabilityHandoffAcknowledged
	SchemaLiabilityHandoffRefused      = accountingcontract.SchemaLiabilityHandoffRefused
	SchemaLiabilityHandoffRequested    = accountingcontract.SchemaLiabilityHandoffRequested
	SchemaVersion                      = accountingcontract.SchemaVersion
)
