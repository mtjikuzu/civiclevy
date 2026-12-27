package countrypack

import (
	"encoding/json"
	"slices"
)

const holdsSetting = "accounting.holds"

// HoldPolicy says which accruals and collection one hold kind suspends.
type HoldPolicy struct {
	StopsInterest   bool `json:"stopsInterest"`
	StopsPenalty    bool `json:"stopsPenalty"`
	StopsCollection bool `json:"stopsCollection"`
}

// UnmarshalJSON requires an explicit decision for each stop. An omitted
// or null field must never silently enable accrual or collection.
func (h *HoldPolicy) UnmarshalJSON(data []byte) error {
	var flags map[string]*bool
	if err := json.Unmarshal(data, &flags); err != nil {
		return invalid(holdsSetting, err.Error())
	}
	interest, penalty, collection := flags["stopsInterest"], flags["stopsPenalty"], flags["stopsCollection"]
	if len(flags) != 3 || interest == nil || penalty == nil || collection == nil {
		return invalid(holdsSetting, "expected stopsInterest, stopsPenalty and stopsCollection")
	}
	*h = HoldPolicy{StopsInterest: *interest, StopsPenalty: *penalty, StopsCollection: *collection}
	return nil
}

// holdKinds lists every hold kind the ledger schema accepts.
var holdKinds = []string{"dispute", "relief", "extension", "plan", "refund_verify"}

// HoldPolicy returns the pack policy for a hold kind.
func (p *Pack) HoldPolicy(kind string) (HoldPolicy, bool) {
	if p == nil {
		return HoldPolicy{}, false
	}
	policy, ok := p.Accounting.Holds[kind]
	return policy, ok
}

func (p *Pack) checkHolds() error {
	if len(p.Accounting.Holds) == 0 {
		return invalid(holdsSetting, reasonMissingCode)
	}
	for kind := range p.Accounting.Holds {
		if !slices.Contains(holdKinds, kind) {
			return invalid(holdsSetting, "unknown hold kind \""+kind+"\"")
		}
	}
	for _, kind := range holdKinds {
		if _, ok := p.Accounting.Holds[kind]; !ok {
			return invalid(holdsSetting, "missing hold kind \""+kind+"\"")
		}
	}
	return nil
}
