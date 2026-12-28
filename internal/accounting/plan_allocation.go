package accounting

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	planInterestRecognitionKind         = "plan_interest_recognition"
	planInterestRecognitionReversalKind = "plan_interest_recognition_reversal"
	planRecognitionSuffix               = "/plan-interest"
)

// planAllocatableComponents is the ordinary reading of what can be collected,
// except that the hold a plan places on its own account does not stop a
// payment that names that plan. Any other hold still does. With no plan the
// parameter is empty and no hold matches it.
var planAllocatableComponents = strings.Replace(allocatableComponents,
	"AND h.stops_collection", "AND h.stops_collection AND NOT (h.kind='plan' AND h.hold_reference=$7)", 1)

// planAllocationOrder spends the instalments in due order. Within an
// instalment the pack's component order decides between interest and capital,
// so both of one instalment clear before the next instalment is touched. When
// the pack takes principal first, every instalment's capital clears in due
// order before any plan interest.
func (p journalPoster) planAllocationOrder() allocation.Policy {
	order := allocation.Policy{
		Tiers:          []allocation.Tier{allocation.DueDate},
		ComponentOrder: p.pack.Accounting.Allocation.ComponentOrder,
	}
	if p.pack.Accounting.Plans.EffectiveAllocation() == countrypack.PlanAllocationPrincipalFirst {
		order.LeadComponent = planCapitalComponent
	}
	return order
}

// activePlan reports whether a plan is booked and still active on the account.
func activePlan(ctx context.Context, tx pgx.Tx, accountID int64, reference string) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM plan_marker
		WHERE plan_reference=$1 AND account_id=$2 AND state='active')`, reference, accountID).Scan(&found)
	return found, err
}

// planRecognitionReversalHandler authorises the revenue that a payment
// reversal takes back with its released allocations. Those entries post inside
// that journal and are never dispatched on their own.
func planRecognitionReversalHandler() MovementHandler {
	return MovementHandler{Kind: planInterestRecognitionReversalKind, Handle: func(context.Context, MovementInstruction) error {
		return domain.ErrMalformedPayload
	}}
}

// recogniseInterest moves interest an allocation has just cleared from
// deferred plan interest to interest revenue. It joins the allocation's own
// journal, so the two cannot be told apart in time.
func (a *allocationPosting) recogniseInterest(ctx context.Context, allocated postingEntry) error {
	entries := recognitionEntry(planInterestRecognitionKind, allocated.BusinessReference+planRecognitionSuffix,
		a.effective, allocated.Parts)
	if len(entries) == 0 {
		return nil
	}
	_, rules, err := a.poster.appendEntry(ctx, a.tx, a.journal.ID, a.day, entries[0])
	a.rules = append(a.rules, rules...)
	return err
}

// recognitionEntry is the one entry that recognises, or takes back, the plan
// interest in the supplied allocation parts. It is empty when no part clears
// plan interest.
func recognitionEntry(kind, reference, effectiveOn string, allocated []postingPart) []postingEntry {
	var parts []postingPart
	for _, part := range allocated {
		if part.Component == planInterestComponent {
			parts = append(parts, postingPart{Amount: part.Amount, TaxType: part.TaxType})
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return []postingEntry{{
		MovementInstruction: MovementInstruction{Kind: kind, Source: accountingSource},
		BusinessReference:   reference, EffectiveOn: effectiveOn, Parts: parts,
	}}
}

// recognitionReversal takes back the revenue recognised when a released
// allocation cleared plan interest. It is empty for every other component.
func recognitionReversal(reversed postingEntry, rel allocationRelease) []postingEntry {
	return recognitionEntry(planInterestRecognitionReversalKind,
		fmt.Sprintf("allocation/reversal/%d%s", rel.allocationID, planRecognitionSuffix), rel.effectiveOn, reversed.Parts)
}

// withRecognitionReversal puts the revenue taken back behind the allocation
// reversal that released it.
func withRecognitionReversal(reversed postingEntry, rel allocationRelease) []postingEntry {
	return append([]postingEntry{reversed}, recognitionReversal(reversed, rel)...)
}
