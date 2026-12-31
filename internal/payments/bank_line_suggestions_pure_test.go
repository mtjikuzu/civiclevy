package payments

import (
	"slices"
	"testing"
)

func TestNormalizeBankText(t *testing.T) {
	t.Parallel()
	if got := normalizeBankText(" rf61-exv 00017 "); got != "RF61EXV00017" {
		t.Fatalf("normalized = %q", got)
	}
	if got := normalizeBankText("--- / ."); got != "" {
		t.Fatalf("separator normalization = %q", got)
	}
}

func TestEditDistanceAtMostOne(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, left, right string
		want              int
	}{
		{"equal", "RF61EXV00017", "RF61EXV00017", 0},
		{"substitution", "RF61EXV00018", "RF61EXV00017", 1},
		{"insertion", "RF61EXV000177", "RF61EXV00017", 1},
		{"deletion", "RF61EXV0001", "RF61EXV00017", 1},
		{"two changes", "RF61EXV00018", "RF61EXV00026", 2},
		{"length apart", "ABC", "ABCDE", 2},
		{"tail leftover", "AB", "ABC", 1},
		{"tail two leftover", "A", "ABC", 2},
		{"middle insertion mismatch", "ABC", "ABXD", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := editDistanceAtMostOne(tc.left, tc.right); got != tc.want {
				t.Fatalf("distance(%q, %q) = %d, want %d", tc.left, tc.right, got, tc.want)
			}
		})
	}
}

func TestReferenceSimilarity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, text, reference string
		want                  int
	}{
		{"exact inside text", "PAYMENTRF61EXV00017THANKS", prefValidRef, 0},
		{"one changed digit", "PAYMENTRF61EXV00018THANKS", prefValidRef, 1},
		{"inserted character", "PAYMENTRF61EXV000137THANKS", prefValidRef, 1},
		{"removed character", "PAYMENTRF61EXV0001THANKS", prefValidRef, 1},
		{"far away", "PAYMENTRF00EXV99999THANKS", prefValidRef, 2},
		{"empty text", "", prefValidRef, 2},
		{"empty reference", "RF61EXV00017", "", 2},
		{"short reference too short", "A", "ABC", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := referenceSimilarity(tc.text, tc.reference); got != tc.want {
				t.Fatalf("similarity(%q, %q) = %d, want %d", tc.text, tc.reference, got, tc.want)
			}
		})
	}
}

func suggestionTestOrders() []bankOrderCandidate {
	return []bankOrderCandidate{
		{Reference: "RF91EXV17", State: PaymentOrderStateIssued, AmountMinor: 120000},
		{Reference: prefValidRef, State: PaymentOrderStateIssued, AmountMinor: 120000},
		{Reference: "1747", State: PaymentOrderStatePartPaid, AmountMinor: 5000},
		{Reference: "closed", State: PaymentOrderStateCancelled, AmountMinor: 5000},
	}
}

func TestRankReferenceOrdersPutsClosestFirst(t *testing.T) {
	t.Parallel()
	orders := suggestionTestOrders()
	matches := rankReferenceOrders("Payment RF61EXV00018 received", orders)
	if len(matches) == 0 || matches[0].order.Reference != prefValidRef || matches[0].distance != 1 {
		t.Fatalf("matches = %+v", matches)
	}
	if got := rankReferenceOrders("", orders); got != nil {
		t.Fatalf("empty text matches = %+v", got)
	}
	if got := rankReferenceOrders("no clues", orders); len(got) != 0 {
		t.Fatalf("unrelated text matches = %+v", got)
	}
	equal := rankReferenceOrders("Payment RF61EXV00017", orders)
	if len(equal) != 1 || equal[0].distance != 0 || equal[0].order.Reference != prefValidRef {
		t.Fatalf("exact matches = %+v", equal)
	}
}

func TestOpenSameAmountOrdersFiltersAndSorts(t *testing.T) {
	t.Parallel()
	orders := []bankOrderCandidate{
		{Reference: "B", State: PaymentOrderStatePartPaid, AmountMinor: 5000},
		{Reference: "A", State: PaymentOrderStateIssued, AmountMinor: 5000},
		{Reference: "C", State: PaymentOrderStateCancelled, AmountMinor: 5000},
		{Reference: "D", State: PaymentOrderStateIssued, AmountMinor: 5001},
		{Reference: "E", State: PaymentOrderStateIssued, AmountMinor: 5000},
	}
	got := openSameAmountOrders(orders, 5000, map[string]bool{"E": true})
	var refs []string
	for _, order := range got {
		refs = append(refs, order.Reference)
	}
	if !slices.Equal(refs, []string{"A", "B"}) {
		t.Fatalf("same amount orders = %v", refs)
	}
}

func TestSortTaxpayerMatchesByReference(t *testing.T) {
	t.Parallel()
	got := sortTaxpayerMatches([]TaxpayerNumberMatch{
		{TaxpayerReference: "TP-2"}, {TaxpayerReference: "TP-1"},
	})
	if len(got) != 2 || got[0].TaxpayerReference != "TP-1" || got[1].TaxpayerReference != "TP-2" {
		t.Fatalf("sorted taxpayers = %+v", got)
	}
}
