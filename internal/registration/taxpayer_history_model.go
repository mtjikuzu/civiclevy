package registration

import (
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

// TaxpayerHistory joins the approved profile and independently versioned facts
// visible on Date with the knowledge available through Cutoff.
type TaxpayerHistory struct {
	EffectiveProfile
	Date          string                   `json:"date"`
	Cutoff        time.Time                `json:"cutoff"`
	BankRevision  int                      `json:"bank_revision,omitempty"`
	Ownership     *HistoricalOwnership     `json:"ownership,omitempty"`
	Registrations []HistoricalRegistration `json:"registrations"`
}

// HistoricalOwnership contains only interests in force on the requested day.
type HistoricalOwnership struct {
	Version    int              `json:"version"`
	RecordedAt time.Time        `json:"recorded_at"`
	Parties    []OwnershipParty `json:"parties"`
}

// HistoricalRegistration excludes current permissions and later decisions.
type HistoricalRegistration struct {
	Reference   string `json:"reference"`
	Eligibility string `json:"eligibility"`
	DatedFacts
}

// DatedFacts are shared by protected history and the scoped v1 query.
type DatedFacts struct {
	ParentState     string                           `json:"parent_state"`
	ParentRevision  int                              `json:"parent_revision"`
	EffectiveEnd    string                           `json:"effective_end,omitempty"`
	DetailsVersion  int                              `json:"details_version,omitempty"`
	DetailsStart    string                           `json:"details_start,omitempty"`
	DetailsEnd      string                           `json:"details_end,omitempty"`
	Provisional     bool                             `json:"provisional"`
	Type            string                           `json:"type"`
	Revision        int                              `json:"revision"`
	State           string                           `json:"state"`
	RecordedAt      time.Time                        `json:"recorded_at"`
	EffectiveStart  string                           `json:"effective_start"`
	FIN             string                           `json:"fin,omitempty"`
	BranchReference string                           `json:"branch_reference,omitempty"`
	Frequency       string                           `json:"frequency,omitempty"`
	Details         *countrypack.RegistrationDetails `json:"details,omitempty"`
	Dormant         bool                             `json:"dormant"`
	Exempt          bool                             `json:"exempt"`
}

func (h *TaxpayerHistory) projectForStaff() {
	p := &h.Profile
	p.Relationships = activeRelationships(p.Relationships, h.Date)
	p.Branches = slices.DeleteFunc(p.Branches, func(b party.Branch) bool {
		return b.OpeningDate > h.Date || (b.ClosingDate != "" && b.ClosingDate <= h.Date)
	})
	p.TaxResidencies = slices.DeleteFunc(p.TaxResidencies, func(r party.TaxResidency) bool {
		return r.EffectiveStart > h.Date || (r.EffectiveEnd != "" && r.EffectiveEnd <= h.Date)
	})
	p.OwnershipCipher = nil
	p.MaskForStaff()
	if h.Ownership == nil {
		return
	}
	h.Ownership.Parties = slices.DeleteFunc(h.Ownership.Parties, func(p OwnershipParty) bool { return !stakeActive(p, h.Date) })
	for i := range h.Ownership.Parties {
		person := &h.Ownership.Parties[i]
		person.FullName = protected.Name(person.FullName)
		person.Identifier = protected.LastFour(person.Identifier)
		person.IdentifierAbsenceReason = ""
	}
}
