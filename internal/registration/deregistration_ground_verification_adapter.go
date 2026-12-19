package registration

import (
	"context"
	"strings"
	"sync"
)

// GroundVerificationStatus is the authoritative answer from a ground
// verification adapter. Non-confirmed statuses are distinct from an adapter
// error so callers can fall back to documentary proof rather than failing.
type GroundVerificationStatus string

// Ground verification adapter result statuses.
const (
	GroundConfirmationConfirmed    GroundVerificationStatus = "confirmed"
	GroundConfirmationNotConfirmed GroundVerificationStatus = "not_confirmed"
	GroundConfirmationNotFound     GroundVerificationStatus = "not_found"
	GroundConfirmationUnavailable  GroundVerificationStatus = "unavailable"
)

// GroundOfficial is one executor, liquidator or officer returned by an
// authoritative confirmation.
type GroundOfficial struct {
	Role       string `json:"role,omitempty"`
	Name       string `json:"name"`
	Contact    string `json:"contact,omitempty"`
	Address    string `json:"address,omitempty"`
	Identifier string `json:"identifier,omitempty"`
	Capacity   string `json:"capacity,omitempty"`
}

// GroundConfirmation is the trusted confirmation record returned by the
// verification adapter for a death or company-side terminal event.
type GroundConfirmation struct {
	Issuer            string           `json:"issuer"`
	ExternalReference string           `json:"external_reference"`
	ConfirmedOn       string           `json:"confirmed_on"`
	EventDate         string           `json:"event_date,omitempty"`
	Officials         []GroundOfficial `json:"officials,omitempty"`
}

// GroundVerificationQuery identifies the terminal ground to confirm.
type GroundVerificationQuery struct {
	Ground         string
	Taxpayer       string
	TIN            string
	PartyKind      string
	PartyReference string
	EventDate      string
}

// GroundVerificationResult is the adapter's authoritative confirmation or
// non-confirmation result.
type GroundVerificationResult struct {
	Status       GroundVerificationStatus
	Confirmation *GroundConfirmation
	Reason       string
}

// GroundVerificationAdapter confirms terminal grounds against an authoritative
// source. Implementations are local or injected stubs; no network access is
// performed by the registry.
type GroundVerificationAdapter interface {
	VerifyGround(ctx context.Context, query GroundVerificationQuery) (GroundVerificationResult, error)
}

// LocalGroundVerificationAdapter is the in-process deterministic adapter used
// by the production construction path. Without seeded registrations it reports
// not_found, requiring documentary proof for every ground.
type LocalGroundVerificationAdapter struct {
	mu      sync.RWMutex
	records map[string]GroundVerificationResult
}

// NewLocalGroundVerificationAdapter constructs an empty local verification
// adapter.
func NewLocalGroundVerificationAdapter() *LocalGroundVerificationAdapter {
	return &LocalGroundVerificationAdapter{records: make(map[string]GroundVerificationResult)}
}

func localGroundKey(tin, ground, partyRef string) string {
	identity := strings.TrimSpace(tin)
	if identity == "" {
		identity = strings.TrimSpace(partyRef)
	}
	return strings.TrimSpace(ground) + "|" + identity
}

// SeedConfirmation installs one deterministic confirmed fixture for a TIN and
// ground. It exists for deterministic local tests and fixtures only.
func (a *LocalGroundVerificationAdapter) SeedConfirmation(tin, ground string, confirmation GroundConfirmation) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.records == nil {
		a.records = make(map[string]GroundVerificationResult)
	}
	copied := confirmation
	copied.Officials = append([]GroundOfficial(nil), confirmation.Officials...)
	a.records[localGroundKey(tin, ground, "")] = GroundVerificationResult{
		Status:       GroundConfirmationConfirmed,
		Confirmation: &copied,
	}
}

// SeedResult installs one deterministic non-confirmed or unavailable result.
func (a *LocalGroundVerificationAdapter) SeedResult(tin, ground string, result GroundVerificationResult) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.records == nil {
		a.records = make(map[string]GroundVerificationResult)
	}
	copied := result
	if result.Confirmation != nil {
		confirmation := *result.Confirmation
		confirmation.Officials = append([]GroundOfficial(nil), result.Confirmation.Officials...)
		copied.Confirmation = &confirmation
	}
	a.records[localGroundKey(tin, ground, "")] = copied
}

// VerifyGround answers the query from the seeded local fixtures.
func (a *LocalGroundVerificationAdapter) VerifyGround(_ context.Context,
	query GroundVerificationQuery) (GroundVerificationResult, error) {
	a.mu.RLock()
	result, ok := a.records[localGroundKey(query.TIN, query.Ground, query.PartyReference)]
	a.mu.RUnlock()
	if !ok {
		return GroundVerificationResult{
			Status: GroundConfirmationNotFound,
			Reason: "no authoritative confirmation available",
		}, nil
	}
	if result.Confirmation != nil {
		confirmation := *result.Confirmation
		confirmation.Officials = append([]GroundOfficial(nil), result.Confirmation.Officials...)
		result.Confirmation = &confirmation
	}
	return result, nil
}
