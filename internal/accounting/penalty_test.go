package accounting

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/charge"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const latePayment = "late_payment"

func TestPenaltyUsesRateOnFirstDayOfEachMonth(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	p, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	const change = "2026-02-15"
	rate, err := domain.ParseDecimal("0.20", 2)
	if err != nil {
		t.Fatal(err)
	}
	for i := range p.Accounting.Penalties {
		policy := &p.Accounting.Penalties[i]
		if policy.Kind == latePayment {
			policy.Rates[0].Until = change
			policy.Rates = append(policy.Rates, countrypack.DatedRow[domain.Decimal]{ID: "second", From: change, Value: rate})
		}
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	p, err = countrypack.Load(data, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ from, through, want string }{
		{"2026-01-31", "2026-02-28", "2000.00"},
		{change, "2026-02-28", "1000.00"},
		{change, "2026-03-01", "3000.00"},
	} {
		got, err := CalculatePenalty(p, latePayment, charge.Facts{TaxMinor: 1_000_000, From: tc.from, Through: tc.through})
		if err != nil || got.Amount.String() != tc.want {
			t.Errorf("%s through %s: got %+v, %v, want %s", tc.from, tc.through, got, err, tc.want)
		}
	}
}

func TestPenaltyRequiresPolicyForKindAndDates(t *testing.T) {
	t.Parallel()
	p := &countrypack.Pack{ValidFrom: "2026-01-01", ValidUntil: "2026-12-31"}
	for _, through := range []string{p.ValidUntil, "2027-01-01"} {
		_, err := CalculatePenalty(p, latePayment, charge.Facts{From: p.ValidFrom, Through: through})
		if !errors.Is(err, countrypack.ErrMissingPolicy) {
			t.Errorf("through %s: got %v", through, err)
		}
	}
}
