package registration

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	accreditationNotStarted = "not_started"
	accreditationRevoked    = "revoked"
	accreditationExpired    = "expired"
	accreditationWithdrawn  = "withdrawn"
)

type accreditationProposal struct {
	Revision      *int   `json:"revision"`
	State         string `json:"state"`
	EffectiveDate string `json:"effective_date"`
	Reason        string `json:"reason"`
}

type accreditationDecision struct {
	Revision *int `json:"revision"`
}

type accreditationChange struct {
	accreditationProposal
	Reference string `json:"reference"`
	Approved  bool   `json:"approved"`
	maker     domain.PrincipalID
}

type accreditationStatus struct {
	State    string `json:"state"`
	Revision int    `json:"revision"`
}

type accreditationSnapshot struct {
	AccreditationView
	party, office, lastDate string
}

// Expiry is a validity boundary even when due work has not yet run.
// Only the renewal workflow may supply a new validity window.
func (a accreditationSnapshot) transition(next string, renewal bool) error {
	moves := map[string]map[string]bool{
		accreditationStateActive:  {accreditationStateSuspend: true, accreditationRevoked: true},
		accreditationStateSuspend: {accreditationStateActive: true, accreditationRevoked: true},
		accreditationExpired:      {accreditationStateActive: renewal},
		accreditationRevoked:      nil, accreditationWithdrawn: nil,
	}
	if !moves[a.State][next] {
		return ErrStateConflict
	}
	return nil
}

func (a accreditationSnapshot) validateChange(p accreditationProposal, today string) error {
	issues := issueList{}
	revision := parseRevisionValue(p.Revision, &issues)
	if strings.TrimSpace(p.Reason) == "" {
		issues.add("/reason", reasonMissing, "a reason is required")
	}
	if !validDay(p.EffectiveDate) || p.EffectiveDate > today || p.EffectiveDate < a.ValidStart {
		issues.add("/effective_date", reasonInvalidValue, "expected a date from the validity start through today")
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	if revision != a.Revision || p.EffectiveDate < a.lastDate {
		return ErrStateConflict
	}
	if today >= a.ValidEnd {
		a.State = accreditationExpired
	}
	return a.transition(p.State, false)
}

func (a accreditationSnapshot) effectiveState(day, approved string) string {
	if day < a.ValidStart {
		return accreditationNotStarted
	}
	if approved == accreditationRevoked || a.State == accreditationWithdrawn {
		return a.State
	}
	if day >= a.ValidEnd {
		return accreditationExpired
	}
	if approved != "" {
		return approved
	}
	return accreditationStateActive
}

type expiringAccreditation struct {
	Reference      string `json:"reference"`
	Party          string `json:"party"`
	PartyName      string `json:"party_name"`
	Subtype        string `json:"subtype"`
	ExemptionScope string `json:"exemption_scope"`
	ValidEnd       string `json:"valid_end"`
	State          string `json:"state"`
}
