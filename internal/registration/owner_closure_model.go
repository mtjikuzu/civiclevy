package registration

import "strings"

const ownerClosureChannel = "owner"

// OwnerClosureProposal is a declaration, without officer verification fields.
type OwnerClosureProposal struct {
	Revision  *int   `json:"revision,omitempty"`
	Ground    string `json:"ground"`
	EventDate string `json:"event_date"`
}

// OwnerClosure exposes only the declaration and outstanding actions.
type OwnerClosure struct {
	Reference     string   `json:"reference"`
	Channel       string   `json:"channel"`
	Ground        string   `json:"ground"`
	EventDate     string   `json:"event_date"`
	DecisionState string   `json:"decision_state"`
	Blockers      []string `json:"blockers"`
}

func ownerBlockers(gates []DeregistrationGate) []string {
	out := []string{}
	for _, g := range gates {
		if g.Outcome == SuspensionCheckPassed {
			continue
		}
		switch g.Kind {
		case SuspensionCheckOpenCases:
			out = append(out, "Open cases must be resolved.")
		case SuspensionCheckBalances:
			if strings.Contains(g.Reason, DeregistrationReasonCreditRefundPending) || strings.Contains(g.Reason, DeregistrationReasonCreditRefundRejected) {
				out = append(out, "Your refund must be settled.")
			} else {
				out = append(out, "Your outstanding balance must be settled.")
			}
		case SuspensionCheckUnpostedReturns:
			out = append(out, ownerReturnBlockers(g)...)
		}
	}
	return out
}

func ownerReturnBlockers(g DeregistrationGate) []string {
	entries, _ := g.Detail["returns"].([]any)
	var out []string
	for _, item := range entries {
		entry, _ := item.(map[string]any)
		period, _ := entry["obligation"].(string)
		filed, _ := entry["filed"].(bool)
		if filed {
			out = append(out, "Your return for "+period+" is awaiting processing.")
		} else {
			out = append(out, "File the outstanding return for "+period+".")
		}
	}
	return out
}
