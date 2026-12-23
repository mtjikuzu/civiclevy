package registration

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	sourceAssisted = "assisted"

	walkInIdentityPointer = "/walk_in/identity_evidence_references"
	walkInPOAPointer      = "/walk_in/power_of_attorney_references"
	walkInDigitalPointer  = "/walk_in/digital_bank_authority_reference"
	bankConfirmationPtr   = "/bank_confirmation_reference"

	digitalAuthorityFailure = "walk-in representative has no digital bank authority for bank changes"
	bankConfirmationFailure = "bank confirmation letter is required for a shared bank reference"

	riskSignalSharedBankType = "shared_bank_reference"
	riskSignalElevated       = "elevated"
	riskSignalQueued         = "queued"
	riskSignalCleared        = "cleared"

	reasonInsufficientProofs       = "insufficient_proofs"
	reasonDigitalBankAuthority     = "digital_bank_authority_required"
	reasonBankConfirmationRequired = "bank_confirmation_required"
	evidenceReferenceFormatDetail  = "evidence references must be 8 to 32 letters or digits"

	sharedBankReferencePrefix = "sharedbank-"
	riskSignalReferencePrefix = "risksig-"
	walkInAuthorityPrefix     = "walkin-"
)

// WalkInRepresentative carries the representative authority evidence supplied
// with a walk-in profile-amendment submission. The legacy boolean is ignored. Only
// the captured and revalidated mandate can authorize a bank change.
type WalkInRepresentative struct {
	agent                         string
	IdentityEvidenceReferences    []string `json:"identity_evidence_references,omitempty"`
	PowerOfAttorneyReferences     []string `json:"power_of_attorney_references,omitempty"`
	DigitalBankAuthority          bool     `json:"digital_bank_authority,omitempty"`
	DigitalBankAuthorityReference string   `json:"digital_bank_authority_reference,omitempty"`
}

// WalkInAuthorityRecord is the persisted authority snapshot for one walk-in
// proposal revision.
type WalkInAuthorityRecord struct {
	Reference                     string    `json:"reference"`
	Application                   string    `json:"application"`
	ApplicationRevision           int       `json:"application_revision"`
	Representative                string    `json:"representative"`
	IdentityEvidenceReferences    []string  `json:"identity_evidence_references"`
	PowerOfAttorneyReferences     []string  `json:"power_of_attorney_references"`
	DigitalBankAuthority          bool      `json:"digital_bank_authority"`
	DigitalBankAuthorityReference string    `json:"digital_bank_authority_reference,omitempty"`
	CreatedAt                     time.Time `json:"created_at"`
}

// SharedBankStatus is the safe owner-facing status of a shared bank reference.
// It deliberately carries no other TIN, party or account holder.
type SharedBankStatus struct {
	Shared                   bool `json:"shared"`
	Cleared                  bool `json:"cleared"`
	RequiresBankConfirmation bool `json:"requires_bank_confirmation"`
}

// sharedBankRequest is one internal shared-bank evaluation for a proposal.
type sharedBankRequest struct {
	Reference             string
	Application           string
	ApplicationRevision   int
	Party                 string
	Taxpayer              string
	BankReference         string
	Shared                bool
	Cleared               bool
	ConfirmationReference string
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// riskSignal is one queued risk signal for internal risk tracking.
type riskSignal struct {
	Reference           string
	Application         string
	ApplicationRevision int
	Party               string
	Taxpayer            string
	SignalType          string
	Severity            string
	BankReference       string
	State               string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// WalkInBankAuthorityError refuses a walk-in bank-field change without an
// explicit digital bank authority. It maps to HTTP 403.
type WalkInBankAuthorityError struct{}

// Error implements the error interface.
func (*WalkInBankAuthorityError) Error() string {
	return digitalAuthorityFailure
}

// Unwrap exposes the stable forbidden domain code.
func (*WalkInBankAuthorityError) Unwrap() error {
	return domain.ErrForbidden
}

// Is matches only walk-in bank authority refusals.
func (*WalkInBankAuthorityError) Is(target error) bool {
	_, ok := target.(*WalkInBankAuthorityError)
	return ok
}

// ErrWalkInBankAuthority is the clear domain error for a missing digital bank
// authority on a walk-in bank edit.
var ErrWalkInBankAuthority error = &WalkInBankAuthorityError{}

// BankConfirmationRequiredError refuses clearing a shared bank request without
// a valid bank confirmation letter. It maps to HTTP 409.
type BankConfirmationRequiredError struct{}

// Error implements the error interface.
func (*BankConfirmationRequiredError) Error() string {
	return bankConfirmationFailure
}

// Unwrap exposes the stable conflict domain code.
func (*BankConfirmationRequiredError) Unwrap() error {
	return domain.ErrConflict
}

// Conflict names the shared-bank confirmation rule.
func (*BankConfirmationRequiredError) Conflict() domain.ConflictInfo {
	return domain.ConflictInfo{Pointer: bankConfirmationPtr, Reason: reasonBankConfirmationRequired, Detail: bankConfirmationFailure}
}

// Is matches only bank confirmation refusals.
func (*BankConfirmationRequiredError) Is(target error) bool {
	_, ok := target.(*BankConfirmationRequiredError)
	return ok
}

// ErrBankConfirmationRequired is the clear domain error for clearing a shared
// bank request without bank confirmation evidence.
var ErrBankConfirmationRequired error = &BankConfirmationRequiredError{}
