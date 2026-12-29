package accounting

import (
	"testing"
	"time"
)

func TestPlanFactsExposeAccountIdentityAndUnwoundDefaults(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	readyForBalance(t, p)
	account, _ := accountByRegistration(t, p, p.Registration)
	q := PlanFactsQuery{Store: p.store, Pack: p.Pack}
	at := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	before, err := q.PlanFacts(t.Context(), account, at)
	if err != nil {
		t.Fatal(err)
	}
	if before.TaxpayerReference != p.Taxpayer || before.RegistrationReference != p.Registration ||
		before.TaxType != "vat" || before.PriorDefaults != 0 {
		t.Fatalf("plan facts identity = %+v", before)
	}
	if balance := balanceOnDay(t, p, "2026-04-10"); before.NotYetDue != balance.NotYetDue {
		t.Fatalf("not yet due = %q, balance = %q", before.NotYetDue, balance.NotYetDue)
	}
	var replies planReplies
	if err := replies.activations(p).Terminate(t.Context(), p.service, "terminate", terminate("")); err != nil ||
		len(replies.unwound) != 1 {
		t.Fatalf("terminate = %v, unwound %+v", err, replies.unwound)
	}
	readyForBalance(t, p)
	after, err := q.PlanFacts(t.Context(), account, at)
	if err != nil || after.PriorDefaults != 1 || after.ActivePlan != "" {
		t.Fatalf("after default = %+v, %v", after, err)
	}
}
