package registration

import (
	"math/big"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

func TestE7dOwnershipWalkerPureHelpers(t *testing.T) {
	t.Parallel()
	if !stakeActive(OwnershipParty{}, "2026-01-01") {
		t.Fatal("open stake should be active")
	}
	if stakeActive(OwnershipParty{EffectiveStart: "2026-02-01"}, "2026-01-01") {
		t.Fatal("future stake should be inactive")
	}
	if stakeActive(OwnershipParty{EffectiveEnd: "2026-01-01"}, "2026-01-01") {
		t.Fatal("ended stake should be inactive")
	}
	if _, ok := percentRat("0"); ok {
		t.Fatal("zero percent should be rejected")
	}
	if _, ok := percentRat("101"); ok {
		t.Fatal("percent above 100 should be rejected")
	}
	for raw, want := range map[*big.Rat]string{
		new(big.Rat):       "0",
		big.NewRat(1, 2):   "0.5",
		big.NewRat(1, 5):   "0.2",
		big.NewRat(10, 1):  "10",
		big.NewRat(1, 3):   "1/3",
		big.NewRat(25, 2):  "12.5",
		big.NewRat(1, 200): "0.005",
	} {
		if got := formatPercent(raw); got != want {
			t.Fatalf("formatPercent(%v) = %q, want %q", raw, got, want)
		}
	}
	if got := ownershipOwnerKey(OwnershipParty{Identifier: "ADA-ID"}); got != "ADA-ID" {
		t.Fatalf("owner key = %q, want identifier", got)
	}

	walker := newOwnershipWalker(nil, nil, "2026-01-04")
	walker.recordDirect("tin-1", OwnershipParty{FullName: "Ada", OwnershipPercent: "0"}, nil, big.NewRat(100, 1))
	if err := walker.followParent(t.Context(), "tin-1", party.Relationship{TIN: "tin-2", OwnershipPercent: "0"},
		nil, big.NewRat(100, 1), []string{"tin-1"}); err != nil {
		t.Fatalf("followParent invalid percent = %v, want nil", err)
	}

	aggregation := newOwnerAggregation()
	aggregation.add("", "", ownerKey{value: "key-1"}, OwnershipPath{}, big.NewRat(1, 1))
	aggregation.add("Ada Lovelace", "", ownerKey{value: "key-1"}, OwnershipPath{}, big.NewRat(1, 1))
	owners := aggregation.sorted(2)
	if len(owners) != 1 || owners[0].FullName != "Ada Lovelace" || owners[0].EffectivePercent != "2" {
		t.Fatalf("aggregated owners = %+v", owners)
	}
}
