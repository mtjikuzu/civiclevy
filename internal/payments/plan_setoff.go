package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// planSetOffReduction is a plan's tail instalments settled by a set-off and
// the remaining instalments that stay due on their original days.
type planSetOffReduction struct {
	lastOpenNumber     int
	lastDueDay         string
	settledInstalments []int
	instalments        []PlanInstalment
}

// reducePlansForSetOff checks every active or in-grace plan whose instalments
// appear in the liability references and publishes one notice per reduced
// tail. It is safe to call from either side of set-off delivery.
func reducePlansForSetOff(ctx context.Context, tx pgx.Tx, at time.Time,
	liabilityRefs []string,
) error {
	plans, err := plansForLiabilityRefs(ctx, tx, liabilityRefs)
	if err != nil {
		return err
	}
	for _, reference := range plans {
		if err := reducePlanForSetOff(ctx, tx, reference, at); err != nil {
			return err
		}
	}
	return nil
}

func plansForLiabilityRefs(ctx context.Context, tx pgx.Tx,
	liabilityRefs []string,
) ([]string, error) {
	if len(liabilityRefs) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT reference FROM payments.plan
		WHERE state IN ('active', 'in_grace')
		  AND instalment_liability_references && $1::text[]
		ORDER BY reference`, liabilityRefs)
	if err != nil {
		return nil, fmt.Errorf("find set-off plans: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func reducePlanForSetOff(ctx context.Context, tx pgx.Tx, reference string,
	at time.Time,
) error {
	row, found, err := lockPlanByReference(ctx, tx, reference)
	if err != nil || !found || !planCanReduce(row.State) {
		return err
	}
	instalments, err := loadPlanInstalments(ctx, tx, reference)
	if err != nil {
		return err
	}
	settlements, err := loadPlanLiabilitySettlements(ctx, tx, row.InstalmentLiabilityReferences)
	if err != nil {
		return err
	}
	setOffs, err := loadPlanSetOffRefs(ctx, tx, row.InstalmentLiabilityReferences)
	if err != nil {
		return err
	}
	reduction, ok, err := planReductionFor(row, instalments, settlements, setOffs)
	if err != nil || !ok {
		return err
	}
	return publishPlanReduced(ctx, tx, row, reduction, at)
}

func planCanReduce(state string) bool {
	return state == PlanStateActive || state == PlanStateInGrace
}

func loadPlanLiabilitySettlements(ctx context.Context, tx pgx.Tx,
	references []string,
) (map[string]string, error) {
	if len(references) == 0 {
		return map[string]string{}, nil
	}
	rows, err := tx.Query(ctx, `SELECT liability_reference, settlement
		FROM payments.liability_fact WHERE liability_reference = ANY($1::text[])`, references)
	if err != nil {
		return nil, fmt.Errorf("load plan liability settlements: %w", err)
	}
	defer rows.Close()
	result := make(map[string]string, len(references))
	for rows.Next() {
		var reference, settlement string
		if err := rows.Scan(&reference, &settlement); err != nil {
			return nil, err
		}
		result[reference] = settlement
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func loadPlanSetOffRefs(ctx context.Context, tx pgx.Tx,
	references []string,
) (map[string]bool, error) {
	if len(references) == 0 {
		return map[string]bool{}, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT liability_reference
		FROM payments.refund_set_off WHERE liability_reference = ANY($1::text[])`, references)
	if err != nil {
		return nil, fmt.Errorf("load plan set-offs: %w", err)
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	result := make(map[string]bool, len(refs))
	for _, reference := range refs {
		result[reference] = true
	}
	return result, nil
}

// planReductionFor finds a contiguous tail of settled instalments that at
// least partly came from a set-off. The remaining schedule is unchanged.
func planReductionFor(row storedPlan, instalments []storedPlanInstalment,
	settlements map[string]string, setOffs map[string]bool,
) (planSetOffReduction, bool, error) {
	if len(instalments) == 0 || len(row.InstalmentLiabilityReferences) < len(instalments) {
		return planSetOffReduction{}, false, nil
	}
	views, err := planInstalmentsView(row, instalments)
	if err != nil {
		return planSetOffReduction{}, false, err
	}
	settledTail, setOffSettled := planSettledTail(row.InstalmentLiabilityReferences,
		instalments, settlements, setOffs)
	lastOpen := len(instalments) - 1 - len(settledTail)
	if !setOffSettled || len(settledTail) == 0 || lastOpen < 0 {
		return planSetOffReduction{}, false, nil
	}
	remaining := planRemainingInstalments(row.InstalmentLiabilityReferences,
		views, settlements, lastOpen)
	if len(remaining) == 0 {
		return planSetOffReduction{}, false, nil
	}
	return planSetOffReduction{
		lastOpenNumber:     instalments[lastOpen].Number,
		lastDueDay:         instalments[lastOpen].DueDate,
		settledInstalments: reversePlanNumbers(settledTail),
		instalments:        remaining,
	}, true, nil
}

func planSettledTail(references []string, instalments []storedPlanInstalment,
	settlements map[string]string, setOffs map[string]bool,
) ([]int, bool) {
	var settled []int
	setOffSettled := false
	for index := len(instalments) - 1; index >= 0; index-- {
		reference := references[index]
		if settlements[reference] != liabilitySettlementSettled {
			break
		}
		settled = append(settled, instalments[index].Number)
		setOffSettled = setOffSettled || setOffs[reference]
	}
	return settled, setOffSettled
}

func planRemainingInstalments(references []string, views []PlanInstalment,
	settlements map[string]string, lastOpen int,
) []PlanInstalment {
	remaining := make([]PlanInstalment, 0, lastOpen+1)
	for index := 0; index <= lastOpen; index++ {
		if settlements[references[index]] == liabilitySettlementSettled {
			continue
		}
		entry := views[index]
		entry.State = planInstalmentOpen
		remaining = append(remaining, entry)
	}
	return remaining
}

func reversePlanNumbers(numbers []int) []int {
	out := make([]int, len(numbers))
	for index, number := range numbers {
		out[len(numbers)-1-index] = number
	}
	return out
}

func publishPlanReduced(ctx context.Context, tx pgx.Tx, row storedPlan,
	reduction planSetOffReduction, at time.Time,
) error {
	id := PlanReducedAction + ":" + row.Reference + ":" + strconv.Itoa(reduction.lastOpenNumber)
	exists, err := paymentEventExists(ctx, tx, id)
	if err != nil || exists {
		return err
	}
	data, err := json.Marshal(PlanReduced{
		PayloadSchema:      domain.VersionOne(SchemaPlanReduced),
		Reference:          row.Reference,
		AccountReference:   row.AccountReference,
		TaxpayerReference:  row.TaxpayerReference,
		Currency:           row.Currency,
		LastDueDay:         reduction.lastDueDay,
		SettledInstalments: reduction.settledInstalments,
		Instalments:        reduction.instalments,
	})
	if err != nil {
		return fmt.Errorf("encode plan reduced payload: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: id, Type: PlanReducedType, Subject: row.Reference,
		Time: at.UTC(), Data: data,
	}, row.Revision)
}
