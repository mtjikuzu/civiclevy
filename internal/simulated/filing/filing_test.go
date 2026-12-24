package filing

import (
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/registration"
)

func filingReturn(obligation, start, end, due string) registration.OutstandingReturn {
	return registration.OutstandingReturn{
		Obligation: obligation, PeriodStart: start, PeriodEnd: end, DueDate: due,
	}
}

func TestLocalFilingSimulationDraftsAndPreparation(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	sim.SeedReturn("tax", "vat", filingReturn("vat-oct", "2026-10-01", "2026-10-31", "2026-11-20"))
	sim.SeedMissingReturn("tax", "vat", filingReturn("vat-nov", "2026-11-01", "2026-11-30", "2026-12-20"))
	sim.SeedMissingReturn("tax", "vat", filingReturn("vat-dec", "2026-12-01", "2026-12-31", "2027-01-20"))
	sim.SeedDraftReturn("tax", "vat", "draft-1")
	sim.SeedDraftReturn("tax", "vat", "draft-2")

	prepared, err := sim.PrepareReturns(t.Context(), registration.FilingQuery{
		Taxpayer: "tax", TaxType: "vat", Through: "2026-12-20",
		DueDate: "2026-12-15", PeriodThrough: "2026-11-30",
	})
	if err != nil {
		t.Fatalf("PrepareReturns: %v", err)
	}
	if len(prepared) != 1 || prepared[0].Obligation != "vat-nov" || prepared[0].DueDate != "2026-12-15" {
		t.Fatalf("prepared = %+v, want vat-nov due 2026-12-15", prepared)
	}
	if got := sim.PreparedReturns(); len(got) != 1 || got[0].Obligation != "vat-nov" {
		t.Fatalf("PreparedReturns = %+v, want vat-nov", got)
	}
	again, err := sim.PrepareReturns(t.Context(), registration.FilingQuery{
		Taxpayer: "tax", TaxType: "vat", Through: "2026-12-20",
		DueDate: "2026-12-15", PeriodThrough: "2026-11-30",
	})
	if err != nil || len(again) != 0 || len(sim.PreparedReturns()) != 1 {
		t.Fatalf("repeated preparation = %+v, %v; prepared=%d", again, err, len(sim.PreparedReturns()))
	}

	drafts, err := sim.DraftReturns(t.Context(), registration.FilingQuery{Taxpayer: "tax", TaxType: "vat"})
	if err != nil || !slices.Equal(drafts, []string{"draft-1", "draft-2"}) {
		t.Fatalf("DraftReturns = %v, %v", drafts, err)
	}
	drafts[0] = "changed"
	againDrafts, err := sim.DraftReturns(t.Context(), registration.FilingQuery{Taxpayer: "tax", TaxType: "vat"})
	if err != nil || againDrafts[0] != "draft-1" {
		t.Fatalf("DraftReturns after caller mutation = %v, %v", againDrafts, err)
	}
	if got, err := sim.DraftReturns(t.Context(), registration.FilingQuery{Taxpayer: "other", TaxType: "vat"}); err != nil || len(got) != 0 {
		t.Fatalf("other taxpayer drafts = %v, %v", got, err)
	}
}

func TestLocalFilingSimulationOutstandingOrderingAndFixtures(t *testing.T) {
	t.Parallel()
	sim := &LocalFilingSimulation{}
	sim.SeedReturn("tax", "vat", filingReturn("z", "2026-11-01", "2026-11-30", "2026-12-10"))
	sim.SeedReturn("tax", "vat", filingReturn("a", "2026-11-01", "2026-11-30", "2026-12-10"))
	sim.SeedReturn("tax", "vat", filingReturn("b", "2026-10-01", "2026-10-31", "2026-12-10"))
	sim.SeedReturn("tax", "vat", filingReturn("c", "2026-10-01", "2026-10-20", "2026-12-10"))
	sim.SeedReturn("tax", "vat", filingReturn("d", "2026-10-01", "2026-10-20", "2026-12-11"))
	sim.SeedMissingReturn("tax", "vat", filingReturn("a", "2026-11-01", "2026-11-30", "2026-12-10"))
	sim.SeedMissingReturn("tax", "vat", filingReturn("  missing-new  ", " 2026-09-01 ", " 2026-09-30 ", " 2026-12-10 "))

	items, err := sim.OutstandingReturns(t.Context(), registration.FilingQuery{
		Taxpayer: "tax", TaxType: "vat", Through: "2026-12-10", IncludeMissing: true,
	})
	if err != nil {
		t.Fatalf("OutstandingReturns: %v", err)
	}
	wantOrder := []string{"missing-new", "c", "b", "a", "z"}
	if len(items) != len(wantOrder) {
		t.Fatalf("outstanding items = %+v, want %v", items, wantOrder)
	}
	for i, obligation := range wantOrder {
		if items[i].Obligation != obligation {
			t.Fatalf("ordered obligations = %+v, want %v", items, wantOrder)
		}
	}
	if items[0].PeriodStart != "2026-09-01" || items[0].PeriodEnd != "2026-09-30" || items[0].DueDate != "2026-12-10" {
		t.Fatalf("missing return not trimmed = %+v", items[0])
	}

	sim.MarkFiled("tax", "vat", "a")
	sim.MarkFiled("tax", "vat", "unknown")
	filed := sim.FiledReturns("tax", "vat")
	if len(filed) != 1 || filed[0].Obligation != "a" {
		t.Fatalf("FiledReturns = %+v, want a", filed)
	}
	items, err = sim.OutstandingReturns(t.Context(), registration.FilingQuery{
		Taxpayer: "tax", TaxType: "vat", Through: "2026-12-10",
	})
	if err != nil || len(items) != 3 {
		t.Fatalf("outstanding after MarkFiled = %+v, %v", items, err)
	}
	for _, item := range items {
		if item.Obligation == "a" {
			t.Fatalf("filed return still outstanding: %+v", items)
		}
	}
}

func TestLocalFilingSimulationValidationErrors(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	for name, query := range map[string]registration.FilingQuery{
		"through":        {Through: "bad-day"},
		"due date":       {Through: "2026-12-10", DueDate: "bad-day"},
		"period through": {Through: "2026-12-10", PeriodThrough: "bad-day"},
	} {
		if _, err := sim.PrepareReturns(t.Context(), query); err == nil {
			t.Fatalf("%s accepted: %+v", name, query)
		}
	}
	sim.SeedMissingReturn("tax", "vat", filingReturn("bad", "2026-11-01", "2026-11-30", "bad-day"))
	if _, err := sim.PrepareReturns(t.Context(), registration.FilingQuery{
		Taxpayer: "tax", TaxType: "vat", Through: "2026-12-10",
	}); err == nil || !strings.Contains(err.Error(), "invalid due date") {
		t.Fatalf("missing return invalid due date = %v", err)
	}
	if _, err := sim.OutstandingReturns(t.Context(), registration.FilingQuery{
		Taxpayer: "tax", TaxType: "vat", Through: "bad-day",
	}); err == nil {
		t.Fatal("OutstandingReturns accepted invalid through date")
	}
	bad := NewLocalFilingSimulation()
	bad.SeedReturn("tax", "vat", filingReturn("bad", "2026-11-01", "2026-11-30", "bad-day"))
	if _, err := bad.OutstandingReturns(t.Context(), registration.FilingQuery{
		Taxpayer: "tax", TaxType: "vat", Through: "2026-12-10",
	}); err == nil || !strings.Contains(err.Error(), "invalid due date") {
		t.Fatalf("invalid seeded return due date = %v", err)
	}
}
