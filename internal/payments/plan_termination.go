package payments

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	planTerminationName         = "plan_termination"
	planTerminationApprovalKind = planTerminationName
	planTerminationTargetKind   = planTerminationName
	planTerminationPurpose      = planTerminationName
	planTerminationPenaltyKind  = planTerminationName
	planTerminationReference    = "planterm-"
	planTerminationMakerPointer = "/maker"
	planTerminationReasonPaid   = "arrears_paid"
)

// PlanTerminationRequest asks an officer to propose terminating a plan.
type PlanTerminationRequest struct {
	Reason string `json:"reason,omitempty"`
}

// PlanTerminationDecisionRequest approves or rejects a proposed plan termination.
type PlanTerminationDecisionRequest struct {
	Revision int    `json:"revision,omitempty"`
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// PlanTermination is one proposal to terminate an instalment plan.
type PlanTermination struct {
	Reference     string             `json:"reference"`
	PlanReference string             `json:"plan_reference"`
	State         string             `json:"state"`
	Maker         domain.PrincipalID `json:"maker"`
	Reason        string             `json:"reason,omitempty"`
	DecidedBy     domain.PrincipalID `json:"decided_by,omitempty"`
	Revision      int                `json:"revision"`
	CreatedAt     time.Time          `json:"created_at"`
	UpdatedAt     time.Time          `json:"updated_at"`
}

// planTerminationIssue validates the decision value and rejection reason.
func planTerminationIssue(req PlanTerminationDecisionRequest) error {
	return planDecisionIssue(PlanDecisionRequest{Decision: req.Decision, Reason: req.Reason})
}

// planTerminationPenalty computes the pack's termination penalty on the unpaid
// capital for day. It returns nil when the pack configures no penalty policy.
func planTerminationPenalty(pack *countrypack.Pack, day string,
	unpaidCapitalMinor int64,
) (*string, error) {
	if pack == nil || unpaidCapitalMinor < 0 {
		return nil, fmt.Errorf("plan termination penalty inputs invalid")
	}
	index := slices.IndexFunc(pack.Accounting.Penalties,
		func(policy countrypack.PenaltyPolicy) bool {
			return policy.Kind == planTerminationPenaltyKind
		})
	if index < 0 {
		return nil, nil
	}
	policy := pack.Accounting.Penalties[index]
	if policy.Formula != pack.Payments.Plans.TerminationPenalty {
		return nil, fmt.Errorf("plan termination penalty formula does not match the pack")
	}
	row, err := policy.Rates.Lookup(pack, day)
	if err != nil {
		return nil, err
	}
	total, err := planTerminationPenaltyTotal(policy, row.Value, unpaidCapitalMinor,
		pack.FractionalDigits)
	if err != nil {
		return nil, err
	}
	zero, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return nil, err
	}
	money, err := zero.RoundMinorUnits(total, pack.Rounding)
	if err != nil {
		return nil, err
	}
	if money.MinorUnits() <= 0 {
		return nil, nil
	}
	out := money.String()
	return &out, nil
}

func planTerminationPenaltyTotal(policy countrypack.PenaltyPolicy,
	rate domain.Decimal, unpaidCapitalMinor int64, scale int,
) (*big.Rat, error) {
	basis := new(big.Rat).SetInt64(unpaidCapitalMinor)
	switch policy.Formula {
	case domain.Fixed, domain.PerDayLate:
		basis.SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil))
	case domain.PercentOfTax, domain.PercentPerMonthUnpaid:
	default:
		return nil, fmt.Errorf("unsupported plan termination penalty formula")
	}
	rateValue, ok := new(big.Rat).SetString(rate.String())
	if !ok {
		return nil, fmt.Errorf("plan termination penalty rate invalid")
	}
	total := new(big.Rat).Mul(rateValue, basis)
	limit, err := planTerminationPenaltyLimit(policy, unpaidCapitalMinor, scale)
	if err != nil {
		return nil, err
	}
	if total.Cmp(limit) >= 0 {
		return limit, nil
	}
	return total, nil
}

func planTerminationPenaltyLimit(policy countrypack.PenaltyPolicy,
	unpaidCapitalMinor int64, scale int,
) (*big.Rat, error) {
	if policy.CapAmount != "" {
		_, minor, err := domain.ParseMoneyInput(policy.CapAmount, scale)
		if err != nil {
			return nil, err
		}
		return new(big.Rat).SetInt64(minor), nil
	}
	ratio, ok := new(big.Rat).SetString(policy.CapRatio)
	if !ok {
		return nil, fmt.Errorf("plan termination penalty cap invalid")
	}
	return ratio.Mul(ratio, new(big.Rat).SetInt64(unpaidCapitalMinor)), nil
}

// planTerminatedPayload builds the plan_terminated instruction payload.
func planTerminatedPayload(plan Plan, penalty *string) *paymentcontract.PlanTerminated {
	in := &paymentcontract.PlanTerminated{PlanReference: plan.Reference, Penalty: penalty}
	*in.Marker() = domain.VersionOne(SchemaPlanTerminated)
	return in
}

// planApplyUnwoundAnswer marks a terminating plan terminated with the
// accelerated amount Accounting reports. A repeated answer changes nothing.
func planApplyUnwoundAnswer(plan Plan, answer InstructionAnswer, scale int,
) (Plan, bool, error) {
	if answer.Reference != plan.Reference {
		return plan, false, domain.ErrConflict
	}
	if plan.State != PlanStateTerminating {
		return plan, false, nil
	}
	if strings.TrimSpace(answer.AcceleratedAmount) == "" {
		return plan, false, domain.ErrMalformedPayload
	}
	_, minor, err := domain.ParseMoneyInput(answer.AcceleratedAmount, scale)
	if err != nil || minor < 0 {
		return plan, false, domain.ErrMalformedPayload
	}
	money, err := domain.NewMoney(plan.Currency, scale, minor)
	if err != nil {
		return plan, false, domain.ErrMalformedPayload
	}
	plan.State = PlanStateTerminated
	plan.AcceleratedAmount = money.String()
	plan.Revision++
	return plan, true, nil
}

func planNotActive() error {
	return domain.NewConflict(domain.ReasonPlanNotActive, planStatePointer, "The plan is not active.")
}

func planTerminationArrearsClear(items []planWatchInstalment, day string) (bool, error) {
	if _, err := planWatchDay(day); err != nil {
		return false, err
	}
	_, found, err := firstOverdueUnsettled(items, day)
	if err != nil {
		return false, err
	}
	return !found, nil
}

func planUnpaidCapitalMinor(items []planWatchInstalment) int64 {
	var total int64
	for _, item := range items {
		if !item.Settled {
			total += item.CapitalMinor
		}
	}
	return total
}
