package payments

import (
	"context"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// RegistryFacts is Payments' read-only port over the registry's published
// facts. A query error is returned to the caller and is never replaced with an
// empty answer.
type RegistryFacts interface {
	// Registration returns one registration's service snapshot, including the
	// office and segment that scope its records.
	Registration(ctx context.Context, registrationReference string) (RegistrationFacts, error)
	// AccountScope returns the current owner and only this actor's verified
	// mandates for one taxpayer.
	AccountScope(ctx context.Context, taxpayer string, actor domain.PrincipalID) (AccountScope, error)
	// SellerVATStatus returns a seller's VAT status by VAT registration number.
	SellerVATStatus(ctx context.Context, registrationNumber string) (VATStatus, error)
	// PayerDisplayName returns a payer's display name masked with protected.Name.
	PayerDisplayName(ctx context.Context, taxpayer string) (string, error)
	// OpenClosureRefundRequests lists the closure refund requests the registry
	// has raised and not yet confirmed.
	OpenClosureRefundRequests(ctx context.Context) ([]ClosureRefundRequest, error)
}

// TaxpayerNumberFacts is the optional registry port Payments uses to suggest
// taxpayers whose number appears in a bank remittance text.
type TaxpayerNumberFacts interface {
	TaxpayersByNumber(ctx context.Context, text string) ([]TaxpayerNumberMatch, error)
}

// TaxpayerNumberMatch is one taxpayer whose number appears in remittance text.
type TaxpayerNumberMatch struct {
	TaxpayerReference string
	TIN               string
	Office            string
}

// AccountHolderNamesFacts is the optional registry port Payments uses to
// compare a payout account holder with the taxpayer's official names.
type AccountHolderNamesFacts interface {
	AccountHolderNames(ctx context.Context, taxpayer string) ([]string, error)
}

// RegistrationDayFacts is the optional registry port Payments uses to read a
// taxpayer's registration day for risk scoring.
type RegistrationDayFacts interface {
	RegistrationDay(ctx context.Context, taxpayer string) (string, error)
}

// TrustedTraderFacts is the optional registry port Payments uses to read a
// taxpayer's trusted-trader tier for risk scoring.
type TrustedTraderFacts interface {
	TrustedTraderTier(ctx context.Context, taxpayer string) (string, error)
}

// TaxpayerKindFacts is the optional registry port Payments uses to read a
// taxpayer's party kind for shared payout account limits.
type TaxpayerKindFacts interface {
	TaxpayerKind(ctx context.Context, taxpayer string) (string, error)
}

// RegistrationFacts is one registration's service snapshot as Payments needs
// it: its taxpayer and tax type, the office and segment that scope its records,
// and its dated state.
type RegistrationFacts struct {
	RegistrationReference string    `json:"registration_reference"`
	TaxpayerReference     string    `json:"taxpayer_reference,omitempty"`
	TIN                   string    `json:"tin,omitempty"`
	TaxType               string    `json:"tax_type,omitempty"`
	FIN                   string    `json:"fin,omitempty"`
	Office                string    `json:"office,omitempty"`
	Segment               string    `json:"segment,omitempty"`
	OwnerPrincipal        string    `json:"owner_principal,omitempty"`
	Eligibility           string    `json:"eligibility,omitempty"`
	ParentState           string    `json:"parent_state,omitempty"`
	State                 string    `json:"state,omitempty"`
	Frequency             string    `json:"frequency,omitempty"`
	EffectiveStart        string    `json:"effective_start,omitempty"`
	EffectiveEnd          string    `json:"effective_end,omitempty"`
	Dormant               bool      `json:"dormant,omitempty"`
	Exempt                bool      `json:"exempt,omitempty"`
	Revision              int       `json:"revision,omitempty"`
	Date                  string    `json:"date,omitempty"`
	Cutoff                time.Time `json:"cutoff,omitempty"`
	TrustedTraderTier     string    `json:"trusted_trader_tier,omitempty"`
}

// AccountScope is the registry's current ownership and one actor's mandates
// for a taxpayer account.
type AccountScope struct {
	Owner    domain.PrincipalID `json:"owner,omitempty"`
	Mandates []AccountMandate   `json:"mandates"`
}

// AccountMandate carries one representative's mandate scope from the registry.
// Dates are calendar days in the pack zone.
type AccountMandate struct {
	Reference               string             `json:"reference"`
	Client                  string             `json:"client_reference"`
	Representative          string             `json:"representative_reference"`
	RepresentativePrincipal domain.PrincipalID `json:"representative_principal"`
	Actions                 []string           `json:"actions"`
	TaxTypes                []string           `json:"tax_types"`
	ValidFrom               string             `json:"valid_from"`
	ValidUntil              string             `json:"valid_until"`
	State                   string             `json:"state"`
	EndedAt                 *time.Time         `json:"ended_at,omitempty"`
	Revision                int                `json:"revision"`
}

// VATStatus is a seller's VAT registration status.
type VATStatus string

// Seller VAT statuses returned by the registry.
const (
	VATStatusActive       VATStatus = "active"
	VATStatusSuspended    VATStatus = "suspended"
	VATStatusDeregistered VATStatus = "deregistered"
	VATStatusInactive     VATStatus = "inactive"
)

// ClosureRefundRequest is one closure refund request the registry has raised
// and not yet confirmed.
type ClosureRefundRequest struct {
	CaseReference   string `json:"case_reference"`
	Registration    string `json:"registration_reference"`
	RefundReference string `json:"refund_reference"`
	TaxType         string `json:"tax_type"`
	Amount          string `json:"amount"`
}

// OfficeAssignments checks the current office of a group of source records.
type OfficeAssignments interface {
	AssignedSubjectsForService(context.Context, string, []domain.OfficeSubject) ([]string, error)
}
