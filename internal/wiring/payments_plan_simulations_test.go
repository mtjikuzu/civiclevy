package wiring

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestPlanSimulationRoutesWiring(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	registry := NewRegistryFacts(&fakeRegistryFactsSource{})
	if routes := planSimulationRoutes(nil, new(store.Store), registry, pack, c); routes != nil {
		t.Fatalf("nil accounting store routes = %v", routes)
	}
	if routes := planSimulationRoutes(new(store.Store), nil, registry, pack, c); routes != nil {
		t.Fatalf("nil filing store routes = %v", routes)
	}
	if routes := planSimulationRoutes(new(store.Store), new(store.Store), nil, pack, c); routes != nil {
		t.Fatalf("nil registry routes = %v", routes)
	}
	if routes := planSimulationRoutes(new(store.Store), new(store.Store), registry, nil, c); routes != nil {
		t.Fatalf("nil pack routes = %v", routes)
	}
	if routes := planSimulationRoutes(new(store.Store), new(store.Store), registry, pack, clock.Clock(nil)); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := planSimulationRoutes(new(store.Store), new(store.Store), registry, pack, c); len(routes) != 1 {
		t.Fatalf("plan simulation routes = %d, want 1", len(routes))
	}
}
