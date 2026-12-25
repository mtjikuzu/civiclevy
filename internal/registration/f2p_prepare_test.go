package registration

import (
	"context"
	"errors"
	"testing"
)

type f2pPreparePort struct {
	queries []FilingQuery
	result  []OutstandingReturn
	err     error
}

func (f *f2pPreparePort) PrepareReturns(_ context.Context,
	query FilingQuery,
) ([]OutstandingReturn, error) {
	f.queries = append(f.queries, query)
	if f.err != nil {
		return nil, f.err
	}
	return append([]OutstandingReturn(nil), f.result...), nil
}

const (
	f2pPrepareTaxpayer = "tax-f2p-prepare"
	f2pPrepareTaxType  = "vat"
	f2pPrepareThrough  = "2027-02-15"
)

func TestF2pPrepareReturnsPortOverridesSimulation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sim := newFilingSimulation()
	sim.SeedMissingReturn(f2pPrepareTaxpayer, f2pPrepareTaxType, OutstandingReturn{
		Obligation: "sim-prepared", PeriodStart: "2026-11-01", PeriodEnd: "2026-12-01",
		DueDate: "2026-12-10",
	})
	port := &f2pPreparePort{result: []OutstandingReturn{{Obligation: "real-prepared"}}}
	s := newTestServerWith(t, WithFilingSimulation(sim), WithPrepareReturnsPort(port))

	if err := s.svc.prepareMissingReturns(ctx, f2pPrepareTaxpayer, "tin",
		f2pPrepareTaxType, f2pPrepareThrough); err != nil {
		t.Fatalf("prepareMissingReturns: %v", err)
	}
	wantQuery := FilingQuery{
		Taxpayer: f2pPrepareTaxpayer, TIN: "tin", TaxType: f2pPrepareTaxType,
		Through: f2pPrepareThrough,
	}
	if len(port.queries) != 1 || port.queries[0] != wantQuery {
		t.Fatalf("prepare returns queries = %+v, want [%+v]", port.queries, wantQuery)
	}
	if prepared := sim.PreparedReturns(); len(prepared) != 0 {
		t.Fatalf("simulation prepared returns = %+v, want none", prepared)
	}

	if err := s.svc.prepareDeregistrationReturns(ctx, f2pPrepareTaxpayer, "tin",
		f2pPrepareTaxType, "2027-02-15", "2027-02-15", "2027-02-01"); err != nil {
		t.Fatalf("prepareDeregistrationReturns: %v", err)
	}
	wantDereg := FilingQuery{
		Taxpayer: f2pPrepareTaxpayer, TIN: "tin", TaxType: f2pPrepareTaxType,
		Through: "2027-02-15", DueDate: "2027-02-15", PeriodThrough: "2027-02-01",
	}
	if len(port.queries) != 2 || port.queries[1] != wantDereg {
		t.Fatalf("deregistration prepare queries = %+v, want second %+v", port.queries, wantDereg)
	}
	if prepared := sim.PreparedReturns(); len(prepared) != 0 {
		t.Fatalf("deregistration simulation prepared returns = %+v, want none", prepared)
	}
}

func TestF2pPrepareReturnsPortErrorsPropagateAndNilFallsBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sim := newFilingSimulation()
	sim.SeedMissingReturn(f2pPrepareTaxpayer, f2pPrepareTaxType, OutstandingReturn{
		Obligation: "sim-prepared", PeriodStart: "2026-11-01", PeriodEnd: "2026-12-01",
		DueDate: f2pPrepareThrough,
	})
	fallback := &Service{filing: sim}
	if err := fallback.prepareMissingReturns(ctx, f2pPrepareTaxpayer, "tin",
		f2pPrepareTaxType, f2pPrepareThrough); err != nil {
		t.Fatalf("default simulation prepare: %v", err)
	}
	if prepared := sim.PreparedReturns(); len(prepared) != 1 ||
		prepared[0].Obligation != "sim-prepared" {
		t.Fatalf("default simulation prepared returns = %+v, want sim-prepared", prepared)
	}
	var zero Service
	if zero.prepareReturnsPort() != nil {
		t.Fatal("zero Service exposed a Filing prepare port")
	}
	if err := zero.prepareMissingReturns(ctx, f2pPrepareTaxpayer, "tin",
		f2pPrepareTaxType, f2pPrepareThrough); err != nil {
		t.Fatalf("zero Service prepareMissingReturns: %v", err)
	}
	if err := zero.prepareDeregistrationReturns(ctx, f2pPrepareTaxpayer, "tin",
		f2pPrepareTaxType, f2pPrepareThrough, "", ""); err != nil {
		t.Fatalf("zero Service prepareDeregistrationReturns: %v", err)
	}
	WithPrepareReturnsPort(nil)(fallback)
	if fallback.prepareReturns != nil {
		t.Fatal("WithPrepareReturnsPort(nil) installed a port")
	}

	boom := errors.New("filing prepare unavailable")
	s := newTestServerWith(t, WithPrepareReturnsPort(&f2pPreparePort{err: boom}))
	if err := s.svc.prepareMissingReturns(ctx, f2pPrepareTaxpayer, "tin",
		f2pPrepareTaxType, f2pPrepareThrough); !errors.Is(err, boom) {
		t.Fatalf("prepareMissingReturns error = %v, want %v", err, boom)
	}
	if err := s.svc.prepareDeregistrationReturns(ctx, f2pPrepareTaxpayer, "tin",
		f2pPrepareTaxType, f2pPrepareThrough, "", ""); !errors.Is(err, boom) {
		t.Fatalf("prepareDeregistrationReturns error = %v, want %v", err, boom)
	}
}
