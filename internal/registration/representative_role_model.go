package registration

import (
	"crypto/rand"
	"strings"
	"time"
)

// Representative role states beyond the verified state declared with the role.
// A role is suspended and reinstated only through a maker-checker request, and
// a withdrawn role never returns.
const (
	RepresentativeStateSuspended = "suspended"
	RepresentativeStateWithdrawn = "withdrawn"

	RoleRequestPending  = "pending"
	RoleRequestApproved = "approved"
	RoleRequestRejected = "rejected"

	ActionRoleChangeProposed = "representative_role_change_proposed"
	ActionRoleChangeRejected = "representative_role_change_rejected"
	ActionRoleSuspended      = "representative_role_suspended"
	ActionRoleReinstated     = "representative_role_reinstated"
	ActionRoleWithdrawn      = "representative_role_withdrawn"
	// ActionRoleClosed records the withdrawal of a role by the terminal status of
	// the taxpayer that holds it.
	ActionRoleClosed = "representative_role_closed"

	// MandateEffectiveStateIneffective is the effective state of an accepted
	// mandate whose representative role is suspended. The stored state stays
	// accepted, so reinstatement restores it without a new acceptance.
	MandateEffectiveStateIneffective = "ineffective"

	mandateIneffectiveRoleSuspended = "representative_role_suspended"
	mandateRoleWithdrawnReason      = "representative_role_withdrawn"

	refusalTargetRoleRequest = "representative-role-request"
	roleRequestPurpose       = "representative-role-request"
	pointerProposedState     = "/proposed_state"
	reasonRoleStateInvalid   = "invalid_state"
	reasonRoleNoChange       = "no_change"
	roleRequestRefPrefix     = "role-request-"
	roleClosedReasonTerminal = "terminal_party_status"
)

// RepresentativeRoleChangeRequest proposes suspending, reinstating or
// withdrawing one representative role.
type RepresentativeRoleChangeRequest struct {
	ProposedState string  `json:"proposed_state"`
	Reason        *string `json:"reason"`
}

// RepresentativeRoleDecisionRequest carries the checker's optional note on an
// approval and the required reason on a rejection.
type RepresentativeRoleDecisionRequest struct {
	Reason *string `json:"reason,omitempty"`
}

// RepresentativeRoleChange is one maker-checker request to change a role state.
// AgentState is the role state after the request: unchanged while pending or
// rejected. EndedMandates counts the mandates a withdrawal ended.
type RepresentativeRoleChange struct {
	Reference      string     `json:"reference"`
	Agent          string     `json:"agent"`
	Taxpayer       string     `json:"taxpayer"`
	TIN            string     `json:"tin"`
	Kind           string     `json:"kind"`
	PreviousState  string     `json:"previous_state"`
	ProposedState  string     `json:"proposed_state"`
	AgentState     string     `json:"agent_state"`
	Reason         string     `json:"reason"`
	ProposedBy     string     `json:"proposed_by"`
	ProposedAt     time.Time  `json:"proposed_at"`
	DecisionState  string     `json:"decision_state"`
	DecidedBy      string     `json:"decided_by,omitempty"`
	DecidedAt      *time.Time `json:"decided_at,omitempty"`
	DecisionReason string     `json:"decision_reason,omitempty"`
	EndedMandates  int        `json:"ended_mandates"`
	Revision       int        `json:"revision"`
	CreatedAt      time.Time  `json:"created_at"`
}

func roleRequestReference() string {
	return roleRequestRefPrefix + strings.ToLower(rand.Text())
}

// roleTransitions is the allowed role state machine.
var roleTransitions = map[string]map[string]string{
	RepresentativeStateVerified: {
		RepresentativeStateSuspended: ActionRoleSuspended,
		RepresentativeStateWithdrawn: ActionRoleWithdrawn,
	},
	RepresentativeStateSuspended: {
		RepresentativeStateVerified:  ActionRoleReinstated,
		RepresentativeStateWithdrawn: ActionRoleWithdrawn,
	},
}

// RoleTransition returns the history action for a legal role state change.
func RoleTransition(from, to string) (string, bool) {
	action, ok := roleTransitions[from][to]
	return action, ok
}

// MandateEffectiveStateForRole derives the effective state of a mandate on day
// from its stored state and the state of the representative role. An accepted
// mandate is ineffective while the role is suspended, without being rewritten.
func MandateEffectiveStateForRole(state, validUntil, day, roleState string) string {
	effective := MandateEffectiveState(state, validUntil, day)
	if effective == MandateStateAccepted && roleState == RepresentativeStateSuspended {
		return MandateEffectiveStateIneffective
	}
	return effective
}
