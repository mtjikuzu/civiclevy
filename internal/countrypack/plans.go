package countrypack

// PlansPolicy sets how a payment that names a plan allocates across its
// instalments.
type PlansPolicy struct {
	Allocation string `json:"allocation"`
}

// Plan payment allocation orders accepted by the pack.
const (
	PlanAllocationSetting               = "accounting.plans.allocation"
	PlanAllocationOldestInstalmentFirst = "oldest_instalment_first"
	PlanAllocationPrincipalFirst        = "principal_first"
)

// EffectiveAllocation returns the configured plan payment allocation order.
// A pack that predates the setting settles the oldest instalment first.
func (p PlansPolicy) EffectiveAllocation() string {
	if p.Allocation == "" {
		return PlanAllocationOldestInstalmentFirst
	}
	return p.Allocation
}

func (p PlansPolicy) validate() error {
	switch p.EffectiveAllocation() {
	case PlanAllocationOldestInstalmentFirst, PlanAllocationPrincipalFirst:
		return nil
	default:
		return invalid(PlanAllocationSetting, "unknown plan payment allocation order")
	}
}
