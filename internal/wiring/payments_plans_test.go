package wiring

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestPlanRoutesWiring(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	registry := NewRegistryFacts(&fakeRegistryFactsSource{})
	if routes := planRoutes(nil, new(store.Store), new(store.Store), registry, pack, c); routes != nil {
		t.Fatalf("nil payments store routes = %v", routes)
	}
	if routes := planRoutes(new(store.Store), nil, new(store.Store), registry, pack, c); routes != nil {
		t.Fatalf("nil accounting store routes = %v", routes)
	}
	if routes := planRoutes(new(store.Store), new(store.Store), nil, registry, pack, c); routes != nil {
		t.Fatalf("nil filing store routes = %v", routes)
	}
	if routes := planRoutes(new(store.Store), new(store.Store), new(store.Store), nil, pack, c); routes != nil {
		t.Fatalf("nil registry routes = %v", routes)
	}
	if routes := planRoutes(new(store.Store), new(store.Store), new(store.Store), registry, nil, c); routes != nil {
		t.Fatalf("nil pack routes = %v", routes)
	}
	if routes := planRoutes(new(store.Store), new(store.Store), new(store.Store), registry, pack, clock.Clock(nil)); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := planRoutes(new(store.Store), new(store.Store), new(store.Store), registry, pack, c); len(routes) != 8 {
		t.Fatalf("plan routes = %d, want 8", len(routes))
	}
}
