package registration

import "testing"

func TestF3lTransferSkipsUndatedUnpostedReturn(t *testing.T) {
	t.Parallel()
	set := map[string]struct{}{}
	addUnpostedObligation(set, UnpostedReturn{
		Obligation: "accepted-unposted", UnpostedAt: fixedInstant,
	}, "vat", 0)
	addUnpostedObligation(set, UnpostedReturn{
		Obligation: "overdue-unfiled",
	}, "vat", 1)
	addUnpostedObligation(set, UnpostedReturn{
		Obligation: "processed", UnpostedAt: fixedInstant, Processed: true,
	}, "vat", 2)
	if len(set) != 1 {
		t.Fatalf("transfer unposted blockers = %v, want only the accepted unposted return", set)
	}
	if _, ok := set["accepted-unposted"]; !ok {
		t.Fatalf("transfer unposted blockers = %v, want accepted-unposted", set)
	}
}
