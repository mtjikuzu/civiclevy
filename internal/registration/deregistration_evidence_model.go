package registration

import "time"

// Additional terminal grounds and their distinct terminal outcomes.
const (
	GroundDissolution         = "dissolution"
	GroundPermanentEmigration = "permanent_emigration"
	GroundAliasEmigration     = "emigration"
	GroundAliasCessation      = "cessation"
)

// Terminal outcomes recorded on the terminal status case.
const (
	TerminalOutcomeClosure    = "closure"
	TerminalOutcomeDeath      = "death"
	TerminalOutcomeLiquidated = "liquidated"
)

// Evidence attachment states.
const (
	EvidenceStateAttached = "attached"
	EvidenceStateVerified = "verified"
)

// Linked party roles and confirmation sources.
const (
	LinkedPartyRoleExecutor   = "executor"
	LinkedPartyRoleLiquidator = "liquidator"
	LinkedPartyRoleOfficer    = "officer"

	LinkedPartySourceConfirmation = "adapter_confirmation"
)

// GroundEvidenceInput attaches documentary evidence to a case and terminal
// ground. Issuer and IssueDate make the evidence complete enough to verify.
type GroundEvidenceInput struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
	Issuer    string `json:"issuer,omitempty"`
	IssueDate string `json:"issue_date,omitempty"`
}

// GroundEvidence is one persisted documentary evidence attachment linked to a
// case and the terminal ground it supports.
type GroundEvidence struct {
	CaseReference string     `json:"case_reference"`
	Ground        string     `json:"ground"`
	Kind          string     `json:"kind"`
	Reference     string     `json:"reference"`
	Issuer        string     `json:"issuer,omitempty"`
	IssueDate     string     `json:"issue_date,omitempty"`
	State         string     `json:"state"`
	Verified      bool       `json:"verified"`
	VerifiedBy    string     `json:"verified_by,omitempty"`
	VerifiedAt    *time.Time `json:"verified_at,omitempty"`
	AttachedAt    time.Time  `json:"attached_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// CasePartyLink is one official automatically linked to the terminal case from
// an authoritative confirmation.
type CasePartyLink struct {
	CaseReference         string    `json:"case_reference"`
	Role                  string    `json:"role"`
	Name                  string    `json:"name"`
	Contact               string    `json:"contact,omitempty"`
	Address               string    `json:"address,omitempty"`
	Identifier            string    `json:"identifier,omitempty"`
	Capacity              string    `json:"capacity,omitempty"`
	Source                string    `json:"source"`
	ConfirmationReference string    `json:"confirmation_reference,omitempty"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}
