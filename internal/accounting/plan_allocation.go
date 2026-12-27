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
// so both of one instalment clear before the next instalment is touched.
func (p journalPoster) planAllocationOrder() allocation.Policy {
	return allocation.Policy{
		Tiers:          []allocation.Tier{allocation.DueDate},
		ComponentOrder: p.pack.Accounting.Allocation.ComponentOrder,
	}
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
	var cleared int64
	for _, part := range allocated.Parts {
		if part.Component == planInterestComponent {
			cleared += part.Amount.MinorUnits()
		}
	}
	if cleared == 0 {
		return nil
	}
	entry, err := recognitionEntry(a.poster.pack, planInterestRecognitionKind, recognition{
		reference: allocated.BusinessReference + planRecognitionSuffix, effectiveOn: a.effective,
		taxType: a.grant.TaxType, minor: cleared})
	if err != nil {
		return err
	}
	_, rules, err := a.poster.appendEntry(ctx, a.tx, a.journal.ID, a.day, entry)
	a.rules = append(a.rules, rules...)
	return err
}

type recognition struct {
	reference, effectiveOn, taxType string
	minor                           int64
}

func recognitionEntry(pack *countrypack.Pack, kind string, r recognition) (postingEntry, error) {
	amount, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, r.minor)
	if err != nil {
		return postingEntry{}, err
	}
	return postingEntry{
		MovementInstruction: MovementInstruction{Kind: kind, Source: accountingSource},
		BusinessReference:   r.reference, EffectiveOn: r.effectiveOn,
		Parts: []postingPart{{Amount: amount, TaxType: r.taxType}},
	}, nil
}

// recognitionReversal takes back the revenue recognised when a release's
// allocation cleared plan interest. It is empty for every other component.
func recognitionReversal(pack *countrypack.Pack, rel allocationRelease) ([]postingEntry, error) {
	if rel.component != planInterestComponent {
		return nil, nil
	}
	entry, err := recognitionEntry(pack, planInterestRecognitionReversalKind, recognition{
		reference:   fmt.Sprintf("allocation/reversal/%d%s", rel.allocationID, planRecognitionSuffix),
		effectiveOn: rel.effectiveOn, taxType: rel.taxType, minor: rel.amountMinor})
	return []postingEntry{entry}, err
}
