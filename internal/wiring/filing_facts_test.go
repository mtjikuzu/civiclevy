package wiring

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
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

func seedReturnFactsFilingRows(t *testing.T, st *store.Store) {
	t.Helper()
	seedFilingReadViews(t, st)
	insertF2oObligation(t, st, f2oRegistration, f2oObligation{
		reference: "ob-facts", start: "2026-10-01", end: "2027-01-01",
		statutory: "2027-01-20", effective: "2027-01-20", state: "filed",
		filed: "return-facts",
	})
	seedFilingTaxReturn(t, st, f2oRegistration, "return-facts", "ob-facts")
	if _, err := st.Exec(t.Context(), `INSERT INTO return_version
		("return", version_no, state, channel, definition_code, definition_version,
		 content, content_digest, submitted_by, filed_at, filed_on)
		VALUES ('return-facts', 1, 'posted', 'api', 'vat_monthly', 1,
		        '{"fields":{"box_01_std_sales":1000000,"box_02_output_vat":100000,
		                   "box_03_input_vat":50000}}'::jsonb,
		        repeat('c', 64), 'principal-owner', '2027-01-05T09:00:00Z', '2027-01-05')`,
	); err != nil {
		t.Fatalf("seed return facts version: %v", err)
	}
}

func TestFilingFactsReturnFactsSumsDistinctVersions(t *testing.T) {
	t.Parallel()
	_, _, filingStore := openModuleStores(t)
	seedReturnFactsFilingRows(t, filingStore)
	facts := NewFilingFacts(filingStore)
	ref := payments.ReturnVersionRef{ReturnReference: "return-facts", Version: 1}

	got, err := facts.ReturnFacts(t.Context(), payments.FilingReturnQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType, Returns: []payments.ReturnVersionRef{ref, ref},
	})
	if err != nil {
		t.Fatalf("ReturnFacts: %v", err)
	}
	if !got.Found || !got.HasDeclaredTurnover || got.DeclaredTurnoverMinor != 1_000_000 ||
		!got.HasInputVAT || got.InputVATMinor != 50_000 ||
		!got.HasOutputVAT || got.OutputVATMinor != 100_000 {
		t.Fatalf("return facts = %+v", got)
	}
	none, err := facts.ReturnFacts(t.Context(), payments.FilingReturnQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType,
	})
	if err != nil || none.Found {
		t.Fatalf("return facts without versions = %+v, %v", none, err)
	}
	missing, err := facts.ReturnFacts(t.Context(), payments.FilingReturnQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType,
		Returns: []payments.ReturnVersionRef{{ReturnReference: "return-missing", Version: 1}},
	})
	if err != nil || missing.Found {
		t.Fatalf("return facts without filed return = %+v, %v", missing, err)
	}
}

func TestFilingFactsReturnFactsRejectsUnavailableInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	query := payments.FilingReturnQuery{
		Taxpayer: "TP-1", TaxType: "vat",
		Returns: []payments.ReturnVersionRef{{ReturnReference: "return-1", Version: 1}},
	}
	if _, err := NewFilingFacts(nil).ReturnFacts(ctx, query); err == nil {
		t.Fatal("filing facts without store succeeded")
	}
	if _, err := (&FilingFacts{}).ReturnFacts(ctx, query); err == nil {
		t.Fatal("zero filing facts succeeded")
	}
	if _, err := NewFilingFacts(nil).ReturnFacts(cancelled, query); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled filing facts = %v, want context canceled", err)
	}
}

func TestAddReturnMinorKeepsMissingDistinctFromZero(t *testing.T) {
	t.Parallel()
	var total int64
	var present bool
	addReturnMinor(&total, &present, nil)
	if present || total != 0 {
		t.Fatalf("nil return metric = %d present=%t", total, present)
	}
	zero, value := int64(0), int64(150)
	addReturnMinor(&total, &present, &zero)
	addReturnMinor(&total, &present, &value)
	if !present || total != 150 {
		t.Fatalf("summed return metric = %d present=%t", total, present)
	}
}

func TestWithFilingFactsForTestAppliesOption(t *testing.T) {
	t.Parallel()
	facts := &FilingFacts{}
	config := applyBuildOptions([]BuildOption{WithFilingFactsForTest(facts)})
	if config.filingFacts != facts {
		t.Fatalf("filing facts option = %#v, want the supplied port", config.filingFacts)
	}
}

func TestPaymentsFilingFactsDefaultsToTheRealAdapter(t *testing.T) {
	t.Parallel()
	facts := buildOptions{filingStore: &store.Store{}}.paymentsFilingFacts()
	if _, ok := facts.(*FilingFacts); !ok {
		t.Fatalf("default Payments filing facts = %T, want *FilingFacts", facts)
	}
}

func TestPaymentsFilingFactsUsesTheSuppliedPort(t *testing.T) {
	t.Parallel()
	supplied := &FilingFacts{}
	if got := (buildOptions{filingFacts: supplied}).paymentsFilingFacts(); got != payments.FilingFacts(supplied) {
		t.Fatalf("Payments filing facts = %#v, want the supplied port", got)
	}
}

func TestRequireTestBinaryPanicsOutsideTests(t *testing.T) {
	t.Parallel()
	requireTestBinary(true, "doubles")
	defer func() {
		if recover() == nil {
			t.Fatal("requireTestBinary(false) did not panic")
		}
	}()
	requireTestBinary(false, "doubles")
}
