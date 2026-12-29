package payments

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	liabilityTestPartSettled = "part_settled"
	liabilityTestLaterAmount = "900.00"
	liabilityTestOtherRef    = "LIAB-2"
)

type liabilityFactState struct {
	Account      string
	Registration string
	TaxType      string
	Currency     string
	Origin       string
	PeriodStart  string
	PeriodEnd    string
	DueDate      string
	Settlement   string
	Open         string
	Revision     int
}

func TestLiabilityFactFollowsHighestRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := OpenStore(ctx, storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(historyInstant)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	receiver := NewLiabilityFactReceiver(st, pack, c)
	if err := receiver.Receive(ctx, []byte(`{"`)); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("malformed event error = %v", err)
	}
	assertLiabilityFactCount(t, st, 0)

	first := liabilityTestJSON(t, nil)
	later := liabilityTestJSON(t, func(m map[string]any) {
		m[liabilityTestRevisionField] = 3
		m[liabilityTestSettlementField] = liabilityTestPartSettled
		m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: liabilityTestLaterAmount}
	})
	base := liabilityFactState{
		Account: liabilityTestAccount, Registration: liabilityTestReg,
		TaxType: liabilityTestTaxType, Currency: liabilityTestCurrency, Origin: "return",
		PeriodStart: liabilityTestPeriodStart, PeriodEnd: liabilityTestPeriodEnd,
		DueDate: liabilityTestDueDate,
	}
	stateAt := func(revision int, settlement, open string) liabilityFactState {
		state := base
		state.Revision = revision
		state.Settlement = settlement
		state.Open = open
		return state
	}
	steps := []struct {
		name    string
		payload []byte
		want    liabilityFactState
		count   int
	}{
		{"first return", first, stateAt(1, "open", liabilityTestAmount), 1},
		{"higher revision replaces", later, stateAt(3, liabilityTestPartSettled, liabilityTestLaterAmount), 1},
		{"lower revision ignored", liabilityTestJSON(t, func(m map[string]any) {
			m[liabilityTestRevisionField] = 2
			m[liabilityTestSettlementField] = "open"
			m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: "1000.00"}
		}), stateAt(3, liabilityTestPartSettled, liabilityTestLaterAmount), 1},
		{"duplicate event changes nothing", later, stateAt(3, liabilityTestPartSettled, liabilityTestLaterAmount), 1},
		{"equal revision ignored", liabilityTestJSON(t, func(m map[string]any) {
			m[liabilityTestRevisionField] = 3
			m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: "1.00"}
		}), stateAt(3, liabilityTestPartSettled, liabilityTestLaterAmount), 1},
		{"settled replaces", liabilityTestJSON(t, func(m map[string]any) {
			m[liabilityTestRevisionField] = 4
			m[liabilityTestSettlementField] = "settled"
			m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: "0.00"}
		}), stateAt(4, "settled", "0.00"), 1},
	}
	for _, step := range steps {
		if err := receiver.Receive(ctx, step.payload); err != nil {
			t.Fatalf("%s: Receive: %v", step.name, err)
		}
		got := readLiabilityFact(t, st, liabilityTestRef)
		if got != step.want {
			t.Fatalf("%s: fact = %+v, want %+v", step.name, got, step.want)
		}
		assertLiabilityFactCount(t, st, step.count)
	}

	other := liabilityTestJSON(t, func(m map[string]any) {
		m["liability_reference"] = liabilityTestOtherRef
		m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: "50.00"}
	})
	if err := receiver.Receive(ctx, other); err != nil {
		t.Fatalf("second liability: %v", err)
	}
	assertLiabilityFactCount(t, st, 2)
	if got := readLiabilityFact(t, st, liabilityTestOtherRef); got.Open != "50.00" || got.Revision != 1 {
		t.Fatalf("second liability fact = %+v", got)
	}
}

func readLiabilityFact(t *testing.T, st *Store, liability string) liabilityFactState {
	t.Helper()
	var fact liabilityFactState
	err := st.QueryRow(t.Context(), `
		SELECT account_reference, registration_reference, tax_type, currency, origin,
		       period_start::text, period_end::text, due_date::text, settlement,
		       open_by_component->>'TAXLB', revision
		  FROM payments.liability_fact
		 WHERE liability_reference = $1`, liability).Scan(
		&fact.Account, &fact.Registration, &fact.TaxType, &fact.Currency, &fact.Origin,
		&fact.PeriodStart, &fact.PeriodEnd, &fact.DueDate, &fact.Settlement,
		&fact.Open, &fact.Revision)
	if err != nil {
		t.Fatalf("read liability fact %s: %v", liability, err)
	}
	return fact
}

func assertLiabilityFactCount(t *testing.T, st *Store, want int) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.liability_fact`).Scan(&count); err != nil {
		t.Fatalf("count liability facts: %v", err)
	}
	if count != want {
		t.Fatalf("liability facts = %d, want %d", count, want)
	}
}
