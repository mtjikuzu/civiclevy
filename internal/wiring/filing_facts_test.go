package wiring

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

func TestPaymentsFilingFactMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		got  any
		want any
	}{
		{
			"outstanding returns",
			paymentsOutstandingReturns([]filing.OutstandingReturn{{
				Obligation: "ob-1", PeriodStart: "2026-12-01",
				PeriodEnd: "2027-01-01", DueDate: "2027-01-20",
			}}),
			[]payments.OutstandingReturn{{
				Obligation: "ob-1", PeriodStart: "2026-12-01",
				PeriodEnd: "2027-01-01", DueDate: "2027-01-20",
			}},
		},
		{
			"empty outstanding returns",
			paymentsOutstandingReturns(nil),
			[]payments.OutstandingReturn{},
		},
	}
	for _, tc := range cases {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s = %#v, want %#v", tc.name, tc.got, tc.want)
		}
	}
}

func TestFilingFactsOutstandingReturns(t *testing.T) {
	t.Parallel()
	_, _, filingStore := openModuleStores(t)
	seedOutstandingFilingRows(t, filingStore)
	facts := NewFilingFacts(filingStore)

	items, err := facts.OutstandingReturns(t.Context(), payments.FilingQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType, Through: "2027-01-31",
	})
	if err != nil {
		t.Fatalf("OutstandingReturns: %v", err)
	}
	want := []payments.OutstandingReturn{{
		Obligation: "ob-f2o-dec", PeriodStart: "2026-12-01",
		PeriodEnd: "2027-01-01", DueDate: "2027-01-20",
	}}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("outstanding returns = %+v, want %+v", items, want)
	}
	empty, err := facts.OutstandingReturns(t.Context(), payments.FilingQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType, Through: "2026-12-31",
	})
	if err != nil || len(empty) != 0 || empty == nil {
		t.Fatalf("early outstanding returns = %#v, %v; want empty non-nil", empty, err)
	}
}

func TestFilingFactsRejectsUnavailableInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := NewFilingFacts(nil).OutstandingReturns(ctx, payments.FilingQuery{
		Taxpayer: "TP-1", TaxType: "vat", Through: "2027-01-31",
	}); err == nil {
		t.Fatal("filing facts without store succeeded")
	}
	if _, err := (&FilingFacts{}).OutstandingReturns(ctx, payments.FilingQuery{
		Taxpayer: "TP-1", TaxType: "vat", Through: "2027-01-31",
	}); err == nil {
		t.Fatal("zero filing facts succeeded")
	}
	facts := NewFilingFacts(nil)
	if _, err := facts.OutstandingReturns(cancelled, payments.FilingQuery{
		Taxpayer: "TP-1", TaxType: "vat", Through: "2027-01-31",
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled filing facts = %v, want context canceled", err)
	}
}
