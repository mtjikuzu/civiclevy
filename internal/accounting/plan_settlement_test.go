package accounting

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func balanceOnDay(t *testing.T, f assessmentFixture, day string) BalanceSnapshot {
	t.Helper()
	cutoff, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatal(err)
	}
	b, err := BalanceQuery{Store: f.store, Pack: f.Pack}.Balance(t.Context(),
		AccountKey{Registration: f.Registration, TaxType: "vat", Currency: f.Pack.Currency}, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// readyForBalance finishes the recalculations that the booking queued, so the
// registry's read is complete.
func readyForBalance(t *testing.T, f assessmentFixture) {
	t.Helper()
	processRecalculation(t, f)
}

func TestBalanceReportsActivePlanAndCountsOnlyDueInstalments(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	readyForBalance(t, p)
	// The first instalment falls due on 1 March.
	if b := balanceOnDay(t, p, "2026-02-20"); b.ActivePlan != planReference || b.Unpaid {
		t.Fatalf("no instalment overdue: plan %q, unpaid %t", b.ActivePlan, b.Unpaid)
	}
	if b := balanceOnDay(t, p, "2026-03-01"); b.ActivePlan != planReference || b.Unpaid {
		t.Fatalf("on the due day: plan %q, unpaid %t", b.ActivePlan, b.Unpaid)
	}
	if b := balanceOnDay(t, p, "2026-04-10"); b.ActivePlan != planReference || !b.Unpaid {
		t.Fatalf("40 days overdue: plan %q, unpaid %t", b.ActivePlan, b.Unpaid)
	}
	p.payPlan(t, "PLAN-DUE", planReference, 1050_00)
	if b := balanceOnDay(t, p, "2026-03-15"); b.ActivePlan != planReference || b.Unpaid {
		t.Fatalf("paid instalment: plan %q, unpaid %t", b.ActivePlan, b.Unpaid)
	}
}

func TestLastInstalmentSettlesThePlan(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	p.payPlan(t, "PLAN-MOST", planReference, 11*1050_00)
	// Eleven instalments are not the plan.
	assertQuery(t, p, `SELECT (SELECT state FROM plan_marker)='active'
		AND (SELECT state FROM hold WHERE kind='plan')='active'
		AND NOT EXISTS (SELECT FROM outbox WHERE event_type='io.civiclevy.accounting.plan_settled')`)
	p.payPlan(t, "PLAN-LAST", planReference, 1050_00)
	readyForBalance(t, p)
	if b := balanceOnDay(t, p, "2026-04-10"); b.ActivePlan != "" || b.Unpaid || b.Kind != "none" {
		t.Fatalf("after the last instalment: plan %q, unpaid %t, kind %s", b.ActivePlan, b.Unpaid, b.Kind)
	}
	assertQuery(t, p, `SELECT (SELECT state FROM plan_marker)='settled' AND (SELECT revision FROM plan_marker)=2
		AND (SELECT state FROM hold WHERE kind='plan')='lifted'
		AND (SELECT count(*) FROM outbox WHERE event_type='io.civiclevy.accounting.plan_settled')=1
		AND (SELECT count(*) FROM outbox WHERE event_type='io.civiclevy.accounting.plan_settled'
			AND subject='PLAN-1' AND source='urn:civiclevy:accounting'
			AND data->>'plan_reference'='PLAN-1' AND data->>'accelerated_amount'='0.00'
			AND data->>'journal_reference'=(SELECT j.journal_reference FROM ledger_entry e JOIN ledger_journal j ON j.id=e.journal_id
				WHERE e.kind='allocation' ORDER BY j.id DESC LIMIT 1))=1
		AND (SELECT count(*) FROM core.history_record WHERE target_kind='plan_marker' AND target='PLAN-1'
			AND action='plan_settled' AND previous_state='active' AND next_state='settled')=1
		AND (SELECT count(*) FROM core.history_record WHERE target_kind='hold' AND target='PLAN-1' AND action='hold_lifted')=1`)
}

func TestInstalmentSettlementIsPublishedForEachInstalment(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	p.payPlan(t, "PLAN-EVENT", planReference, 1050_00+500_00)
	// Booking publishes the twelve open instalments. The payment publishes the two it moved.
	assertQuery(t, p, `WITH latest AS (SELECT DISTINCT ON (subject) subject, data FROM outbox
			WHERE event_type='io.civiclevy.accounting.liability_settlement_changed' AND data->>'origin'='plan'
			ORDER BY subject, revision DESC)
		SELECT (SELECT count(*) FROM latest)=12
		AND (SELECT count(*) FROM latest WHERE data->>'settlement'='settled' AND data->'open_by_component'->>'RPPISTL'='0.00')=1
		AND (SELECT count(*) FROM latest WHERE data->>'settlement'='part_settled')=1
		AND (SELECT count(*) FROM latest WHERE data->>'settlement'='open')=10
		AND (SELECT count(*) FROM latest WHERE data->>'due_date'='')=0`)
}

func TestPlanFactsReportOpenInstalmentsHoldsAndTheActivePlan(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	readyForBalance(t, p)
	p.payPlan(t, "PLAN-FACT", planReference, 1050_00+500_00)
	account, _ := accountByRegistration(t, p, p.Registration)
	q := PlanFactsQuery{Store: p.store, Pack: p.Pack}
	at := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	facts, err := q.PlanFacts(t.Context(), account, at)
	if err != nil {
		t.Fatal(err)
	}
	if facts.AccountReference != account || facts.ActivePlan != planReference || !facts.Unpaid || len(facts.Liabilities) != 11 ||
		len(facts.Holds) != 1 || facts.Holds[0].Kind != planKind || !facts.Holds[0].StopsCollection || facts.Holds[0].HoldReference != planReference {
		t.Fatalf("facts = %+v", facts)
	}
	// Instalment 1 is settled. Instalment 2 has 550.00 of 1,050.00 left, the interest cleared first.
	second := facts.Liabilities[0]
	if second.Origin != planKind || second.PlanReference != planReference || second.DueDate != "2026-04-01" ||
		len(second.OpenByComponent) != 1 || second.OpenByComponent["RPPISTL"] != "550.00" {
		t.Fatalf("second instalment = %+v", second)
	}
	if third := facts.Liabilities[1]; third.OpenByComponent["RPPISTL"] != "1000.00" || third.OpenByComponent["RPPIN"] != "50.00" {
		t.Fatalf("third instalment = %+v", third)
	}
	// Two days before the booking nothing was owed and no plan was active.
	if before, err := q.PlanFacts(t.Context(), account, p.Clock.Now().AddDate(0, 0, -2)); err != nil ||
		before.ActivePlan != "" || len(before.Liabilities) != 0 || len(before.Holds) != 0 {
		t.Fatalf("before booking = %+v, %v", before, err)
	}
}

func TestPlanFactsAfterTheLastInstalmentShowNoPlan(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	p.payPlan(t, "PLAN-ALL", planReference, 12*1050_00)
	readyForBalance(t, p)
	account, _ := accountByRegistration(t, p, p.Registration)
	facts, err := PlanFactsQuery{Store: p.store, Pack: p.Pack}.PlanFacts(t.Context(), account, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || facts.ActivePlan != "" || facts.Unpaid || len(facts.Liabilities) != 0 || len(facts.Holds) != 0 {
		t.Fatalf("facts = %+v, %v", facts, err)
	}
}

func TestPlanFactsRefuseWhatTheyCannotAnswer(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	at := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	if _, err := (PlanFactsQuery{Store: p.store, Pack: p.Pack}).PlanFacts(t.Context(), "ACC-UNKNOWN", at); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown account = %v", err)
	}
	account, _ := accountByRegistration(t, p, p.Registration)
	// The booking's recalculations have not run, so the answer is not complete yet.
	if _, err := (PlanFactsQuery{Store: p.store, Pack: p.Pack}).PlanFacts(t.Context(), account, at); !errors.Is(err, ErrBalanceIncomplete) {
		t.Fatalf("pending recalculation = %v", err)
	}
	for _, q := range []PlanFactsQuery{{Pack: p.Pack}, {Store: p.store}} {
		if _, err := q.PlanFacts(t.Context(), account, at); !errors.Is(err, ErrBalanceUnavailable) {
			t.Fatalf("incomplete query = %v", err)
		}
	}
	if _, err := (PlanFactsQuery{Store: p.store, Pack: p.Pack}).PlanFacts(t.Context(), " ", at); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("blank account = %v", err)
	}
}
