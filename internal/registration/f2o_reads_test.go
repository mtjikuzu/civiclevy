package registration

import (
	"context"
	"errors"
	"testing"
)

type f2oReadsPort struct {
	outstanding []OutstandingReturn
	drafts      []string
	err         error
	lastQuery   FilingQuery
	lastDraft   FilingQuery
}

func (f *f2oReadsPort) OutstandingReturns(_ context.Context,
	query FilingQuery,
) ([]OutstandingReturn, error) {
	f.lastQuery = query
	if f.err != nil {
		return nil, f.err
	}
	return append([]OutstandingReturn(nil), f.outstanding...), nil
}

func (f *f2oReadsPort) DraftReturns(_ context.Context,
	query FilingQuery,
) ([]string, error) {
	f.lastDraft = query
	if f.err != nil {
		return nil, f.err
	}
	return append([]string(nil), f.drafts...), nil
}

const (
	f2oReadTaxpayer = "tax"
	f2oReadTaxType  = "vat"
	f2oReadThrough  = "2026-12-10"
)

func TestF2oReadsPortAnswersOutstandingAndDraftsNotSimulation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sim := newFilingSimulation()
	sim.SeedReturn(f2oReadTaxpayer, f2oReadTaxType, OutstandingReturn{
		Obligation: "sim-out", PeriodStart: "2026-11-01", PeriodEnd: "2026-12-01",
		DueDate: "2026-12-10",
	})
	sim.SeedDraftReturn(f2oReadTaxpayer, f2oReadTaxType, "sim-draft")
	reads := &f2oReadsPort{
		outstanding: []OutstandingReturn{{
			Obligation: "real-out", PeriodStart: "2026-11-01", PeriodEnd: "2026-12-01",
			DueDate: "2026-12-09",
		}},
		drafts: []string{"real-draft"},
	}
	s := newTestServerWith(t, WithFilingSimulation(sim), WithFilingReadsPort(reads))
	items, err := s.svc.loadOutstandingReturns(ctx, f2oReadTaxpayer, "tin", f2oReadTaxType, f2oReadThrough)
	if err != nil || len(items) != 1 || items[0].Obligation != "real-out" {
		t.Fatalf("outstanding returns = %+v, %v; want real-out", items, err)
	}
	wantQuery := FilingQuery{
		Taxpayer: f2oReadTaxpayer, TIN: "tin", TaxType: f2oReadTaxType, Through: f2oReadThrough,
	}
	if reads.lastQuery != wantQuery {
		t.Fatalf("outstanding query = %+v, want %+v", reads.lastQuery, wantQuery)
	}
	warnings := s.svc.draftWarnings(ctx, FilingQuery{
		Taxpayer: f2oReadTaxpayer, TIN: "tin", TaxType: f2oReadTaxType,
	})
	wantWarnings := []TransferWarning{{
		Source: "draft_returns", TaxType: "vat", Reference: "real-draft",
	}}
	if len(warnings) != 1 || warnings[0] != wantWarnings[0] {
		t.Fatalf("draft warnings = %+v, want %+v", warnings, wantWarnings)
	}
	if reads.lastDraft.Taxpayer != f2oReadTaxpayer || reads.lastDraft.TaxType != f2oReadTaxType {
		t.Fatalf("draft query = %+v", reads.lastDraft)
	}

	sim.SeedMissingReturn(f2oReadTaxpayer, f2oReadTaxType, OutstandingReturn{
		Obligation: "sim-missing", PeriodStart: "2026-11-01", PeriodEnd: "2026-12-01",
		DueDate: "2026-12-10",
	})
	if err := s.svc.prepareMissingReturns(ctx, f2oReadTaxpayer, "tin", f2oReadTaxType, f2oReadThrough); err != nil {
		t.Fatalf("prepareMissingReturns: %v", err)
	}
	prepared := sim.PreparedReturns()
	if len(prepared) != 1 || prepared[0].Obligation != "sim-missing" {
		t.Fatalf("prepared returns = %+v, want simulated prepare unchanged", prepared)
	}
}

func TestF2oReadsPortErrorsPropagateAndNilFallsBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sim := newFilingSimulation()
	svc := &Service{filing: sim}
	if items, err := svc.loadOutstandingReturns(ctx, f2oReadTaxpayer, "tin", f2oReadTaxType, f2oReadThrough); err != nil || len(items) != 0 {
		t.Fatalf("default simulation reads = %+v, %v", items, err)
	}
	if svc.draftReturnsPort() == nil || svc.outstandingReturnsPort() == nil {
		t.Fatal("simulation Filing does not answer the default read ports")
	}
	var zero Service
	if zero.outstandingReturnsPort() != nil || zero.draftReturnsPort() != nil {
		t.Fatal("zero Service exposed a Filing read port")
	}
	WithFilingReadsPort(nil)(svc)
	if svc.filingReads != nil {
		t.Fatal("WithFilingReadsPort(nil) installed a port")
	}

	boom := errors.New("filing reads unavailable")
	WithFilingReadsPort(&f2oReadsPort{err: boom})(svc)
	if _, err := svc.loadOutstandingReturns(ctx, f2oReadTaxpayer, "tin", f2oReadTaxType, f2oReadThrough); !errors.Is(err, boom) {
		t.Fatalf("outstanding read error = %v, want %v", err, boom)
	}
	warnings := svc.draftWarnings(ctx, FilingQuery{Taxpayer: f2oReadTaxpayer, TaxType: f2oReadTaxType})
	want := TransferWarning{Source: "draft_returns", TaxType: "vat", Unavailable: true}
	if len(warnings) != 1 || warnings[0] != want {
		t.Fatalf("draft warnings on error = %+v, want %+v", warnings, want)
	}
}
