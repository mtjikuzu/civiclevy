package payments

import (
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
)

// Refund circuit breaker API paths.
const (
	RefundCircuitBreakersPath            = "/api/v1/refund-circuit-breakers"
	RefundCircuitBreakerLiftPath         = RefundCircuitBreakersPath + "/{breaker}/lift"
	RefundCircuitBreakerLiftDecisionPath = RefundCircuitBreakerLiftPath + "/decision"
)

// Circuit breaker scopes, kinds and states.
const (
	CircuitBreakerScopeTaxType = "tax_type"
	CircuitBreakerScopeLane    = "lane"

	CircuitBreakerKindPause   = "pause"
	CircuitBreakerKindTighten = "tighten"

	CircuitBreakerStateActive        = "active"
	CircuitBreakerStateLiftRequested = "lift_requested"
	CircuitBreakerStateLifted        = "lifted"

	CircuitBreakerDecisionApprove = "approve"
	CircuitBreakerDecisionReject  = "reject"

	circuitBreakerTargetKind     = "circuit_breaker"
	circuitBreakerPurpose        = "circuit_breaker"
	circuitBreakerActionRaised   = "circuit_breaker_raised"
	circuitBreakerActionLiftAsk  = "circuit_breaker_lift_requested"
	circuitBreakerActionLifted   = "circuit_breaker_lifted"
	circuitBreakerActionLiftDeny = "circuit_breaker_lift_rejected"
	circuitBreakerPointer        = "/breaker"
	circuitBreakerStatePointer   = "/state"
	circuitBreakerLiftPointer    = "/lift"
	circuitBreakerRolesPointer   = "/roles"
	circuitBreakerRoleDetail     = "A commissioner role is required."
	circuitBreakerLiftRoleDetail = "A commissioner or refund approver role is required."
	circuitBreakerScopePointer   = "/scope"
	circuitBreakerTargetPointer  = "/target"
	circuitBreakerKindPointer    = "/kind"
	circuitBreakerBandPointer    = "/automatic_band"
	circuitBreakerDecisionPtr    = "/decision"
	circuitBreakerScopeReason    = "invalid_scope"
	circuitBreakerKindReason     = "invalid_kind"
	circuitBreakerTargetReason   = "target_required"
	circuitBreakerUnknownTarget  = "target_unknown"
	circuitBreakerBandRequired   = "automatic_band_required"
	circuitBreakerBandInvalid    = "invalid_amount"
	circuitBreakerBandNotLower   = "automatic_band_not_lower"
	circuitBreakerBandPause      = "automatic_band_not_allowed"
	circuitBreakerDecisionReason = "decision_unknown"
	circuitBreakerUnknownDetail  = "Choose approve or reject."
	circuitBreakerKindField      = "kind"
	circuitBreakerRevisionField  = "revision"
)

// CircuitBreakerRequest raises one breaker for a tax type or lane.
type CircuitBreakerRequest struct {
	Scope         string `json:"scope"`
	Target        string `json:"target"`
	Kind          string `json:"kind"`
	AutomaticBand string `json:"automatic_band,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// CircuitBreakerDecisionRequest decides a pending lift request.
type CircuitBreakerDecisionRequest struct {
	Decision string `json:"decision"`
}

// CircuitBreaker is one raised pause or tightened automatic band.
type CircuitBreaker struct {
	Reference       string             `json:"reference"`
	Scope           string             `json:"scope"`
	Target          string             `json:"target"`
	Kind            string             `json:"kind"`
	AutomaticBand   string             `json:"automatic_band,omitempty"`
	Reason          string             `json:"reason,omitempty"`
	State           string             `json:"state"`
	RaisedBy        domain.PrincipalID `json:"raised_by"`
	RaisedAt        time.Time          `json:"raised_at"`
	LiftRequestedBy domain.PrincipalID `json:"lift_requested_by,omitempty"`
	LiftRequestedAt *time.Time         `json:"lift_requested_at,omitempty"`
	LiftDecidedBy   domain.PrincipalID `json:"lift_decided_by,omitempty"`
	LiftDecidedAt   *time.Time         `json:"lift_decided_at,omitempty"`
	Revision        int                `json:"revision"`
}

type storedCircuitBreaker struct {
	Reference       string
	Scope           string
	Target          string
	Kind            string
	AutomaticBand   string
	Reason          string
	State           string
	RaisedBy        domain.PrincipalID
	RaisedAt        time.Time
	LiftRequestedBy domain.PrincipalID
	LiftRequestedAt *time.Time
	LiftDecidedBy   domain.PrincipalID
	LiftDecidedAt   *time.Time
	Revision        int
}

func (row storedCircuitBreaker) view() CircuitBreaker {
	view := CircuitBreaker{
		Reference: row.Reference, Scope: row.Scope, Target: row.Target, Kind: row.Kind,
		AutomaticBand: row.AutomaticBand, Reason: row.Reason, State: row.State,
		RaisedBy: row.RaisedBy, RaisedAt: row.RaisedAt.UTC(), Revision: row.Revision,
	}
	if row.LiftRequestedBy != "" {
		view.LiftRequestedBy = row.LiftRequestedBy
	}
	if row.LiftRequestedAt != nil {
		at := row.LiftRequestedAt.UTC()
		view.LiftRequestedAt = &at
	}
	if row.LiftDecidedBy != "" {
		view.LiftDecidedBy = row.LiftDecidedBy
	}
	if row.LiftDecidedAt != nil {
		at := row.LiftDecidedAt.UTC()
		view.LiftDecidedAt = &at
	}
	return view
}

func validateCircuitBreakerRequest(pack *countrypack.Pack,
	req CircuitBreakerRequest,
) (CircuitBreaker, error) {
	scope, target := strings.TrimSpace(req.Scope), strings.TrimSpace(req.Target)
	kind, band, reason := strings.TrimSpace(req.Kind), strings.TrimSpace(req.AutomaticBand), strings.TrimSpace(req.Reason)
	var issues []api.FieldError
	if scope != CircuitBreakerScopeTaxType && scope != CircuitBreakerScopeLane {
		issues = append(issues, breakerIssue(circuitBreakerScopePointer, circuitBreakerScopeReason,
			"Choose tax_type or lane."))
	}
	if kind != CircuitBreakerKindPause && kind != CircuitBreakerKindTighten {
		issues = append(issues, breakerIssue(circuitBreakerKindPointer, circuitBreakerKindReason,
			"Choose pause or tighten."))
	}
	if target == "" {
		issues = append(issues, breakerIssue(circuitBreakerTargetPointer, circuitBreakerTargetReason,
			"Name the tax type or lane to which the breaker applies."))
	} else if issue := breakerTargetIssue(pack, scope, target); issue != nil {
		issues = append(issues, *issue)
	}
	normalizedBand, issue := breakerBand(pack, kind, band)
	if issue != nil {
		issues = append(issues, *issue)
	}
	if len(issues) > 0 {
		return CircuitBreaker{}, newPayoutValidationError(issues...)
	}
	return CircuitBreaker{
		Scope: scope, Target: target, Kind: kind, AutomaticBand: normalizedBand, Reason: reason,
	}, nil
}

func breakerTargetIssue(pack *countrypack.Pack, scope, target string) *api.FieldError {
	switch scope {
	case CircuitBreakerScopeTaxType:
		if pack == nil || !pack.HasTaxType(target) {
			return &api.FieldError{Pointer: circuitBreakerTargetPointer, Reason: circuitBreakerUnknownTarget,
				Detail: "Choose a tax type configured by the pack."}
		}
	case CircuitBreakerScopeLane:
		if !slices.Contains([]string{risk.LaneGreen, risk.LaneAmber, risk.LaneRed}, target) {
			return &api.FieldError{Pointer: circuitBreakerTargetPointer, Reason: circuitBreakerUnknownTarget,
				Detail: "Choose green, amber or red."}
		}
	}
	return nil
}

func breakerBand(pack *countrypack.Pack, kind, band string) (string, *api.FieldError) {
	if kind != CircuitBreakerKindPause && kind != CircuitBreakerKindTighten {
		return "", nil
	}
	if kind == CircuitBreakerKindPause {
		if band != "" {
			return "", &api.FieldError{Pointer: circuitBreakerBandPointer, Reason: circuitBreakerBandPause,
				Detail: "A pause breaker takes no automatic band."}
		}
		return "", nil
	}
	if band == "" {
		return "", &api.FieldError{Pointer: circuitBreakerBandPointer, Reason: circuitBreakerBandRequired,
			Detail: "Supply the lower automatic band in the pack currency."}
	}
	if pack == nil {
		return "", &api.FieldError{Pointer: circuitBreakerBandPointer, Reason: circuitBreakerBandInvalid,
			Detail: "Supply an amount in the pack currency."}
	}
	money, err := pack.Money(band)
	baseBand, baseErr := pack.MoneyMinor(pack.Payments.Risk.AutomaticBand)
	if err != nil || money.MinorUnits() <= 0 {
		return "", &api.FieldError{Pointer: circuitBreakerBandPointer, Reason: circuitBreakerBandInvalid,
			Detail: "Supply a positive amount in the pack currency."}
	}
	if baseErr != nil || baseBand <= 0 || money.MinorUnits() >= baseBand {
		return "", &api.FieldError{Pointer: circuitBreakerBandPointer, Reason: circuitBreakerBandNotLower,
			Detail: "Supply an automatic band lower than the pack automatic band."}
	}
	return money.String(), nil
}

func breakerIssue(pointer, reason, detail string) api.FieldError {
	return api.FieldError{Pointer: pointer, Reason: reason, Detail: detail}
}

func breakerInvalidState(detail string) error {
	return domain.NewConflict(domain.ReasonInvalidState, circuitBreakerStatePointer, detail)
}

func breakerActiveError(claimReference string) error {
	return domain.NewConflict(domain.ReasonBreakerActive, "/claims",
		"Claim "+claimReference+" is held by an active pause circuit breaker.")
}

func (b CircuitBreaker) requestLift(actor domain.PrincipalID, at time.Time) (CircuitBreaker, error) {
	if b.State != CircuitBreakerStateActive {
		return b, breakerInvalidState("Only an active circuit breaker accepts a lift request.")
	}
	stamp := at.UTC().Truncate(time.Microsecond)
	b.State, b.LiftRequestedBy, b.LiftRequestedAt = CircuitBreakerStateLiftRequested, actor, &stamp
	b.Revision++
	return b, nil
}

func (b CircuitBreaker) decideLift(actor domain.PrincipalID, decision string, at time.Time) (CircuitBreaker, error) {
	decision = strings.TrimSpace(decision)
	if decision != CircuitBreakerDecisionApprove && decision != CircuitBreakerDecisionReject {
		return b, newPayoutValidationError(breakerIssue(circuitBreakerDecisionPtr,
			circuitBreakerDecisionReason, circuitBreakerUnknownDetail))
	}
	if b.State != CircuitBreakerStateLiftRequested {
		return b, breakerInvalidState("The circuit breaker has no pending lift request.")
	}
	if b.LiftRequestedBy == actor {
		return b, domain.NewForbidden(domain.ReasonMakerIsApprover, circuitBreakerLiftPointer,
			"The officer who asked to lift the breaker cannot approve the lift.")
	}
	stamp := at.UTC().Truncate(time.Microsecond)
	b.Revision++
	if decision == CircuitBreakerDecisionApprove {
		b.State, b.LiftDecidedBy, b.LiftDecidedAt = CircuitBreakerStateLifted, actor, &stamp
		return b, nil
	}
	b.State, b.LiftRequestedBy, b.LiftRequestedAt = CircuitBreakerStateActive, "", nil
	b.LiftDecidedBy, b.LiftDecidedAt = "", nil
	return b, nil
}

type breakerEffect struct {
	pause     bool
	bandMinor int64
}

func evaluateBreakerEffect(pack *countrypack.Pack, breakers []CircuitBreaker,
	taxType, lane string, baseBandMinor int64,
) (breakerEffect, error) {
	effect := breakerEffect{bandMinor: baseBandMinor}
	for _, breaker := range breakers {
		if breaker.State == CircuitBreakerStateLifted || !breakerApplies(breaker, taxType, lane) {
			continue
		}
		if breaker.Kind == CircuitBreakerKindPause {
			effect.pause = true
			continue
		}
		band, err := tightenBand(pack, breaker, baseBandMinor)
		if err != nil {
			return breakerEffect{}, err
		}
		if band > 0 && (effect.bandMinor <= 0 || band < effect.bandMinor) {
			effect.bandMinor = band
		}
	}
	return effect, nil
}

func tightenBand(pack *countrypack.Pack, breaker CircuitBreaker, baseBandMinor int64) (int64, error) {
	if pack == nil || baseBandMinor <= 0 {
		return 0, domain.ErrUnavailable
	}
	band, err := pack.MoneyMinor(breaker.AutomaticBand)
	if err != nil || band <= 0 || band >= baseBandMinor {
		return 0, domain.ErrUnavailable
	}
	return band, nil
}

func breakerApplies(breaker CircuitBreaker, taxType, lane string) bool {
	switch breaker.Scope {
	case CircuitBreakerScopeTaxType:
		return breaker.Target == taxType
	case CircuitBreakerScopeLane:
		return breaker.Target == lane
	default:
		return false
	}
}

func routeRefundRiskWithBreakers(lane string, amountMinor, bandMinor int64, pause bool) refundRiskRoute {
	if lane == risk.LaneGreen && pause {
		return refundRiskRoute{State: refundPendingApproval}
	}
	return routeRefundRisk(lane, amountMinor, bandMinor)
}
