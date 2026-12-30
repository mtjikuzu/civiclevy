package payments

import (
	"strconv"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const setOffLiabilityPrefix = "LIA-"

func planSetOffTestPlan() (storedPlan, []storedPlanInstalment) {
	refs := make([]string, 10)
	instalments := make([]storedPlanInstalment, 10)
	for index := range instalments {
		refs[index] = setOffLiabilityPrefix + strconv.Itoa(index+1)
		instalments[index] = storedPlanInstalment{
			PlanReference: watchPlanRef, Number: index + 1,
			DueDate:      "2027-" + twoDigit(index+1) + "-01",
			CapitalMinor: 10000, InterestMinor: 500,
		}
	}
	row := storedPlan{
		Reference: watchPlanRef, Currency: "example", FractionalDigits: 2,
		InstalmentLiabilityReferences: refs,
	}
	return row, instalments
}

func twoDigit(value int) string {
	if value < 10 {
		return "0" + strconv.Itoa(value)
	}
	return strconv.Itoa(value)
}

func settlementMap(values map[int]string) map[string]string {
	out := make(map[string]string, len(values))
	for number, settlement := range values {
		out[setOffLiabilityPrefix+strconv.Itoa(number)] = settlement
	}
	return out
}

func setOffRefs(numbers ...int) map[string]bool {
	out := make(map[string]bool, len(numbers))
	for _, number := range numbers {
		out[setOffLiabilityPrefix+strconv.Itoa(number)] = true
	}
	return out
}

func TestPlanReductionMarksSettledTailAndKeepsEarlierDueDays(t *testing.T) {
	t.Parallel()
	row, instalments := planSetOffTestPlan()
	settlements := settlementMap(map[int]string{
		1: liabilitySettlementSettled, 8: liabilitySettlementPartSettled,
		9: liabilitySettlementSettled, 10: liabilitySettlementSettled,
	})
	got, ok, err := planReductionFor(row, instalments, settlements, setOffRefs(8, 9, 10))
	if err != nil || !ok {
		t.Fatalf("reduction = %+v, %t, %v", got, ok, err)
	}
	if got.lastOpenNumber != 8 || got.lastDueDay != "2027-08-01" ||
		len(got.settledInstalments) != 2 || got.settledInstalments[0] != 9 ||
		got.settledInstalments[1] != 10 || len(got.instalments) != 7 {
		t.Fatalf("reduction = %+v", got)
	}
	for index, item := range got.instalments {
		if item.Number != index+2 || item.State != planInstalmentOpen ||
			item.DueDate != "2027-"+twoDigit(index+2)+"-01" {
			t.Fatalf("remaining instalment %d = %+v", index, item)
		}
	}
}

func TestPlanReductionRequiresSetOffSettledTail(t *testing.T) {
	t.Parallel()
	row, instalments := planSetOffTestPlan()
	cases := []struct {
		name        string
		settlements map[int]string
		setOffs     []int
		mutate      func(*storedPlan, *[]storedPlanInstalment)
	}{
		{"no settled tail", map[int]string{10: liabilitySettlementPartSettled}, []int{10}, nil},
		{"tail paid without set-off", map[int]string{9: liabilitySettlementSettled, 10: liabilitySettlementSettled}, nil, nil},
		{"gap before settled tail", map[int]string{8: liabilitySettlementSettled, 9: "open", 10: liabilitySettlementSettled}, []int{9}, nil},
		{"all settled", map[int]string{1: liabilitySettlementSettled, 2: liabilitySettlementSettled,
			3: liabilitySettlementSettled, 4: liabilitySettlementSettled, 5: liabilitySettlementSettled,
			6: liabilitySettlementSettled, 7: liabilitySettlementSettled, 8: liabilitySettlementSettled,
			9: liabilitySettlementSettled, 10: liabilitySettlementSettled}, []int{10}, nil},
		{"only part settled set off", map[int]string{10: liabilitySettlementPartSettled}, []int{10}, nil},
		{"no instalments", map[int]string{}, nil, func(_ *storedPlan, items *[]storedPlanInstalment) {
			*items = nil
		}},
		{"short references", map[int]string{10: liabilitySettlementSettled}, []int{10}, func(plan *storedPlan, _ *[]storedPlanInstalment) {
			plan.InstalmentLiabilityReferences = plan.InstalmentLiabilityReferences[:5]
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			caseRow, caseInstalments := row, append([]storedPlanInstalment(nil), instalments...)
			if tc.mutate != nil {
				tc.mutate(&caseRow, &caseInstalments)
			}
			got, ok, err := planReductionFor(caseRow, caseInstalments,
				settlementMap(tc.settlements), setOffRefs(tc.setOffs...))
			if err != nil || ok || got.lastOpenNumber != 0 {
				t.Fatalf("reduction = %+v, %t, %v", got, ok, err)
			}
		})
	}
}

func TestPlanReductionRejectsMalformedSchedule(t *testing.T) {
	t.Parallel()
	row, instalments := planSetOffTestPlan()
	row.Currency = " "
	if _, _, err := planReductionFor(row, instalments,
		settlementMap(map[int]string{10: liabilitySettlementSettled}), setOffRefs(10)); err == nil {
		t.Fatal("malformed plan currency succeeded")
	}
}

func TestPlanSetOffHelpers(t *testing.T) {
	t.Parallel()
	if planCanReduce(PlanStateActive) != true || planCanReduce(PlanStateInGrace) != true ||
		planCanReduce(PlanStateCompleted) != false {
		t.Fatal("plan reduction states are wrong")
	}
	if got := reversePlanNumbers([]int{9, 10}); got[0] != 10 || got[1] != 9 {
		t.Fatalf("reversed = %v", got)
	}
	refs := claimSetOffRefs(RefundClaim{SetOffs: []paymentcontract.LiabilityAmount{
		{LiabilityReference: "LIA-9"}, {LiabilityReference: "LIA-10"},
	}})
	if len(refs) != 2 || refs[0] != "LIA-9" || refs[1] != "LIA-10" {
		t.Fatalf("claim set-off refs = %v", refs)
	}
	if err := reducePlansForSetOff(t.Context(), nil, watchDay(t, watchBaseDay), nil); err != nil {
		t.Fatalf("empty set-off reduction = %v", err)
	}
}
