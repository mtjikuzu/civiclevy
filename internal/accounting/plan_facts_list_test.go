package accounting

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func planInstalmentReferences(t *testing.T, p assessmentFixture) []string {
	t.Helper()
	rows, err := p.store.Query(t.Context(), `SELECT liability_reference FROM liability
		WHERE origin='plan' AND origin_reference=$1 ORDER BY period_start, id`, planReference)
	if err != nil {
		t.Fatal(err)
	}
	references, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return references
}

func assertPlanInstalmentList(t *testing.T, got []PlanInstalment, references []string, settled, unwound int) {
	t.Helper()
	if len(got) != 12 || len(references) != 12 {
		t.Fatalf("instalments = %d of %d references: %+v", len(got), len(references), got)
	}
	first := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for i, item := range got {
		state := PlanInstalmentOpen
		switch {
		case i < settled:
			state = PlanInstalmentSettled
		case i < settled+unwound:
			state = PlanInstalmentUnwound
		}
		want := PlanInstalment{Number: i + 1, LiabilityReference: references[i],
			DueDate: first.AddDate(0, i, 0).Format(time.DateOnly), Amount: "1050.00", State: state}
		if item != want {
			t.Fatalf("instalment %d = %+v, want %+v", i+1, item, want)
		}
	}
}

func TestPlanInstalmentsListTheWholeSchedule(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	readyForBalance(t, p)
	for _, n := range []string{"1", "2", "3", "4"} {
		p.payPlan(t, "PLAN-LIST-"+n, planReference, 1050_00)
	}
	account, _ := accountByRegistration(t, p, p.Registration)
	q := PlanFactsQuery{Store: p.store, Pack: p.Pack}
	references := planInstalmentReferences(t, p)
	listed, err := q.PlanInstalments(t.Context(), planReference)
	if err != nil {
		t.Fatal(err)
	}
	assertPlanInstalmentList(t, listed, references, 4, 0)
	active, err := q.ActivePlanInstalments(t.Context(), account)
	if err != nil || !slices.Equal(active, listed) {
		t.Fatalf("active instalments = %+v, %v; want %+v", active, err, listed)
	}
	assertUnwoundPlanInstalments(t, p, account, q, references)
}

func assertUnwoundPlanInstalments(t *testing.T, p assessmentFixture, account string, q PlanFactsQuery, references []string) {
	t.Helper()
	var replies planReplies
	if err := replies.activations(p).Terminate(t.Context(), p.service, "terminate", terminate("")); err != nil || len(replies.unwound) != 1 {
		t.Fatalf("terminate = %v, unwound %+v", err, replies.unwound)
	}
	unwound, err := q.PlanInstalments(t.Context(), planReference)
	if err != nil {
		t.Fatal(err)
	}
	assertPlanInstalmentList(t, unwound, references, 4, 8)
	active, err := q.ActivePlanInstalments(t.Context(), account)
	if err != nil || len(active) != 0 {
		t.Fatalf("unwound plan active instalments = %+v, %v", active, err)
	}
}

func TestPlanPositionReadsAccountStateAndWholeSchedule(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	readyForBalance(t, p)
	references := planInstalmentReferences(t, p)
	q := PlanFactsQuery{Store: p.store, Pack: p.Pack}
	position, err := q.PlanPosition(t.Context(), planReference)
	if err != nil {
		t.Fatal(err)
	}
	assertPlanPosition(t, p, position, planStateActive)
	assertPlanInstalmentList(t, position.Instalments, references, 0, 0)

	p.payPlan(t, "PLAN-POSITION-1", planReference, 1050_00)
	position, err = q.PlanPosition(t.Context(), planReference)
	if err != nil {
		t.Fatal(err)
	}
	assertPlanPosition(t, p, position, planStateActive)
	assertPlanInstalmentList(t, position.Instalments, references, 1, 0)

	p.payPlan(t, "PLAN-POSITION-REST", planReference, 11*1050_00)
	position, err = q.PlanPosition(t.Context(), planReference)
	if err != nil {
		t.Fatal(err)
	}
	assertPlanPosition(t, p, position, planStateSettled)
	assertPlanInstalmentList(t, position.Instalments, references, 12, 0)
}

func assertPlanPosition(t *testing.T, p assessmentFixture, got PlanPosition, state string) {
	t.Helper()
	if got.AccountReference == "" || got.RegistrationReference != p.Registration ||
		got.TaxpayerReference != p.Taxpayer || got.TaxType != "vat" ||
		got.Currency != p.Pack.Currency || got.State != state {
		t.Fatalf("plan position = %+v, want state %s", got, state)
	}
}

func TestPlanPositionRefusesUnknownAndUnavailable(t *testing.T) {
	t.Parallel()
	p := newAssessmentFixture(t)
	q := PlanFactsQuery{Store: p.store, Pack: p.Pack}
	if _, err := q.PlanPosition(t.Context(), "PLAN-NONE"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown plan position = %v", err)
	}
	if _, err := q.PlanPosition(t.Context(), " "); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("blank plan position = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.PlanPosition(cancelled, planReference); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled plan position = %v", err)
	}
	if _, err := (PlanFactsQuery{Pack: p.Pack}).PlanPosition(t.Context(), planReference); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("plan position without store = %v", err)
	}
	if _, err := (PlanFactsQuery{Store: p.store}).PlanPosition(t.Context(), planReference); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("plan position without pack = %v", err)
	}
}

func TestActivePlanInstalmentsAreEmptyWithNoPlan(t *testing.T) {
	t.Parallel()
	p := newAssessmentFixture(t)
	p.post(t, p.Handoff("NO-PLAN", 100000))
	account, _ := accountByRegistration(t, p, p.Registration)
	q := PlanFactsQuery{Store: p.store, Pack: p.Pack}
	empty, err := q.ActivePlanInstalments(t.Context(), account)
	if err != nil || len(empty) != 0 {
		t.Fatalf("no-plan instalments = %+v, %v", empty, err)
	}
	if unknown, err := q.PlanInstalments(t.Context(), "PLAN-NONE"); err != nil || len(unknown) != 0 {
		t.Fatalf("unknown-plan instalments = %+v, %v", unknown, err)
	}
	if _, err := q.ActivePlanInstalments(t.Context(), "ACC-UNKNOWN"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown account = %v", err)
	}
	if _, err := q.PlanInstalments(t.Context(), " "); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("blank plan = %v", err)
	}
	if _, err := q.ActivePlanInstalments(t.Context(), " "); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("blank account = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.PlanInstalments(cancelled, planReference); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled plan instalments = %v", err)
	}
	if _, err := q.ActivePlanInstalments(cancelled, account); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled active plan instalments = %v", err)
	}
}
