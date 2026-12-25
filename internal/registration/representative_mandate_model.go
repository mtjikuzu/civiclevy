package registration

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Mandate states and history actions.
const (
	MandateStateOffered   = "offered"
	MandateStateAccepted  = "accepted"
	MandateStateDeclined  = "declined"
	MandateStateWithdrawn = "withdrawn"
	MandateStateRevoked   = "revoked"
	MandateStateRenounced = "renounced"
	MandateStateExpired   = "expired"
	MandateStateEnded     = "ended"

	ActionMandateOffered   = "mandate_offered"
	ActionMandateAccepted  = "mandate_accepted"
	ActionMandateDeclined  = "mandate_declined"
	ActionMandateWithdrawn = "mandate_withdrawn"
	ActionMandateRevoked   = "mandate_revoked"
	ActionMandateRenounced = "mandate_renounced"
	ActionMandateExpired   = "mandate_expired"
	ActionMandateEnded     = "mandate_ended"

	mandateActionAccept   = "accept"
	mandateActionDecline  = "decline"
	mandateActionWithdraw = "withdraw"
	mandateActionRevoke   = "revoke"
	mandateActionRenounce = "renounce"

	fieldAcceptedAt = "accepted_at"
	fieldEndedAt    = "ended_at"
	fieldEndReason  = "end_reason"

	refusalTargetMandate   = "representative-mandate"
	mandatePurpose         = "representative-mandate"
	mandateReadReason      = "mandate_read"
	mandateExpiredReason   = "valid_until_reached"
	mandateEndedReason     = "terminal_party_status"
	pointerMandateAgent    = "/representative"
	pointerActions         = "/actions"
	pointerTaxTypes        = "/tax_types"
	pointerValidFrom       = "/valid_from"
	pointerValidUntil      = "/valid_until"
	reasonUnknownAgent     = "unknown_agent"
	reasonAgentUnverified  = "agent_unverified"
	reasonSameTaxpayer     = "same_taxpayer"
	reasonNotActive        = "not_active"
	reasonActionNotAllowed = "action_not_allowed"
	reasonMandateConflict  = "mandate_conflict"
)

// OfferMandateRequest is the client owner's offer of a scoped mandate to a
// verified representative agent.
type OfferMandateRequest struct {
	StepUpProof    string   `json:"step_up_proof,omitempty"`
	Representative string   `json:"representative"`
	Actions        []string `json:"actions"`
	TaxTypes       []string `json:"tax_types,omitempty"`
	ValidFrom      string   `json:"valid_from"`
	ValidUntil     string   `json:"valid_until"`
}

// MandateActionRequest carries the optional expected revision and reason for a
// mandate transition.
type MandateActionRequest struct {
	Revision *int    `json:"revision"`
	Reason   *string `json:"reason"`
}

// RepresentativeMandate is one dated mandate between a client taxpayer and a
// representative taxpayer. State reports the effective state, including expiry
// derived at read time before the daily run records it.
type RepresentativeMandate struct {
	Reference               string     `json:"reference"`
	Client                  string     `json:"client"`
	ClientTIN               string     `json:"client_tin"`
	Representative          string     `json:"representative"`
	RepresentativeTIN       string     `json:"representative_tin"`
	RepresentativeAgent     string     `json:"representative_agent"`
	Kind                    string     `json:"kind"`
	LicenceReference        string     `json:"licence_reference,omitempty"`
	Actions                 []string   `json:"actions"`
	TaxTypes                []string   `json:"tax_types"`
	ValidFrom               string     `json:"valid_from"`
	ValidUntil              string     `json:"valid_until"`
	State                   string     `json:"state"`
	EffectiveState          string     `json:"effective_state"`
	IneffectiveReason       string     `json:"ineffective_reason,omitempty"`
	RepresentativeRoleState string     `json:"representative_role_state"`
	EffectiveStart          string     `json:"effective_start,omitempty"`
	GrantedBy               string     `json:"granted_by"`
	GrantedAt               time.Time  `json:"granted_at"`
	AcceptedBy              string     `json:"accepted_by,omitempty"`
	AcceptedAt              *time.Time `json:"accepted_at,omitempty"`
	EndedBy                 string     `json:"ended_by,omitempty"`
	EndedAt                 *time.Time `json:"ended_at,omitempty"`
	EndReason               string     `json:"end_reason,omitempty"`
	PackVersion             string     `json:"pack_version"`
	Revision                int        `json:"revision"`
	CreatedAt               time.Time  `json:"created_at"`

	representativePrincipal string `json:"-"`
}

func mandateReference() string {
	return "mandate-" + strings.ToLower(rand.Text())
}

// mandateTransitions is the allowed mandate state machine.
var mandateTransitions = map[string]map[string]Event{
	MandateStateOffered: {
		MandateStateAccepted:  {PreviousState: MandateStateOffered, NextState: MandateStateAccepted, Action: ActionMandateAccepted, ChangedFields: []string{fieldState, fieldAcceptedAt}},
		MandateStateDeclined:  {PreviousState: MandateStateOffered, NextState: MandateStateDeclined, Action: ActionMandateDeclined, ChangedFields: []string{fieldState, fieldEndedAt, fieldEndReason}},
		MandateStateWithdrawn: {PreviousState: MandateStateOffered, NextState: MandateStateWithdrawn, Action: ActionMandateWithdrawn, ChangedFields: []string{fieldState, fieldEndedAt, fieldEndReason}},
		MandateStateExpired:   {PreviousState: MandateStateOffered, NextState: MandateStateExpired, Action: ActionMandateExpired, ChangedFields: []string{fieldState, fieldEndedAt, fieldEndReason}},
		MandateStateEnded:     {PreviousState: MandateStateOffered, NextState: MandateStateEnded, Action: ActionMandateEnded, ChangedFields: []string{fieldState, fieldEndedAt, fieldEndReason}},
	},
	MandateStateAccepted: {
		MandateStateRevoked:   {PreviousState: MandateStateAccepted, NextState: MandateStateRevoked, Action: ActionMandateRevoked, ChangedFields: []string{fieldState, fieldEndedAt, fieldEndReason}},
		MandateStateRenounced: {PreviousState: MandateStateAccepted, NextState: MandateStateRenounced, Action: ActionMandateRenounced, ChangedFields: []string{fieldState, fieldEndedAt, fieldEndReason}},
		MandateStateExpired:   {PreviousState: MandateStateAccepted, NextState: MandateStateExpired, Action: ActionMandateExpired, ChangedFields: []string{fieldState, fieldEndedAt, fieldEndReason}},
		MandateStateEnded:     {PreviousState: MandateStateAccepted, NextState: MandateStateEnded, Action: ActionMandateEnded, ChangedFields: []string{fieldState, fieldEndedAt, fieldEndReason}},
	},
}

// MandateTransition returns the history event for a legal mandate transition.
func MandateTransition(from, to string) (Event, bool) {
	byTarget, ok := mandateTransitions[from]
	if !ok {
		return Event{}, false
	}
	event, ok := byTarget[to]
	return event, ok
}

// MandateEffectiveState derives the effective state on day. Until is exclusive,
// so an open mandate whose valid until day is on or before today has expired
// even before the daily run persists that change.
func MandateEffectiveState(state, validUntil, day string) string {
	if (state == MandateStateOffered || state == MandateStateAccepted) && day >= validUntil {
		return MandateStateExpired
	}
	return state
}

// MandateEffectiveStart returns the day authority begins for an accepted
// mandate: the later of valid_from and the acceptance day.
func MandateEffectiveStart(validFrom string, acceptedAt *time.Time, packs ...*countrypack.Pack) string {
	if acceptedAt == nil {
		return ""
	}
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	acceptedDay := localDay(pack, *acceptedAt)
	if acceptedDay > validFrom {
		return acceptedDay
	}
	return validFrom
}

// MandatePartyOwner returns the principal that owns a party record.
func mandateActorOwns(actorID, owner string) bool {
	return owner != "" && actorID != "" && actorID == owner
}

// mandateActionAdapter is a compile-time seam for the local practice adapter.
var _ = context.Background
