package registration

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	accreditationRenewal    = "renewal"
	accreditationExtension  = "extension"
	accreditationNotStarted = "not_started"
	accreditationRevoked    = "revoked"
	accreditationExpired    = "expired"
	accreditationWithdrawn  = "withdrawn"
)

type accreditationProposal struct {
	Revision      *int   `json:"revision"`
	State         string `json:"state,omitempty"`
	Action        string `json:"action,omitempty"`
	NewEnd        string `json:"new_end_date,omitempty"`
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
	party, taxpayer, office, segment, lastDate, lastState string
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
		return domain.NewConflict(domain.ReasonAccreditationConflict, "/accreditation", "accreditation state does not allow this action")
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
		issues.add(pointerEffectiveDate, reasonInvalidValue, "expected a date from the validity start through today")
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	if revision != a.Revision {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "accreditation revision does not match")
	}
	if p.EffectiveDate < a.lastDate {
		return domain.NewConflict(domain.ReasonAccreditationConflict, pointerEffectiveDate, "effective date precedes the last accreditation change")
	}
	if p.Action != "" || p.NewEnd != "" {
		return a.validateValidity(p, today)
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

func (a accreditationSnapshot) validateValidity(p accreditationProposal, today string) error {
	issues := issueList{}
	if p.Action != accreditationRenewal && p.Action != accreditationExtension {
		issues.add("/action", reasonInvalidValue, "expected renewal or extension")
	}
	if p.State != "" {
		issues.add(pointerState, reasonInvalidValue, "a dated change cannot specify a state")
	}
	if !validDay(p.NewEnd) || p.NewEnd <= today {
		issues.add("/new_end_date", reasonInvalidValue, "expected a date after today")
	} else if p.Action == accreditationExtension && p.NewEnd <= a.ValidEnd {
		issues.add("/new_end_date", reasonInvalidValue, "extension must follow the current end date")
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	return a.canChangeValidity(p.Action, today)
}

func (a accreditationSnapshot) canChangeValidity(action, today string) error {
	if a.State == accreditationStateActive && today < a.ValidEnd {
		return nil
	}
	// Only automatic expiry may be undone by renewal. An officer suspension
	// remains binding even after the original end date passes.
	if action != accreditationRenewal || today < a.ValidEnd || a.lastState == accreditationStateSuspend {
		return domain.NewConflict(domain.ReasonAccreditationConflict, pointerEffectiveDate, "accreditation validity cannot be changed from the current state")
	}
	if a.State == accreditationStateActive || a.State == accreditationStateSuspend {
		a.State = accreditationExpired
	}
	return a.transition(accreditationStateActive, true)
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
