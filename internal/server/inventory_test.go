package server

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

type inventoryHandler struct {
	routes []httproute.Route
}

func (h inventoryHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (h inventoryHandler) RouteCatalog() []httproute.Route {
	return h.routes
}

func TestInventoryCollectsDeduplicatedSortedRoutes(t *testing.T) {
	t.Parallel()
	access := httproute.Access{Ownership: "none", Office: "none", RequiresPrincipal: true}
	first := inventoryHandler{routes: []httproute.Route{
		{Method: http.MethodPost, Path: "/api/v1/z", Access: access},
		{Method: http.MethodGet, Path: "/api/v1/a", Access: access},
	}}
	second := inventoryHandler{routes: []httproute.Route{
		{Method: http.MethodGet, Path: "/api/v1/a", Access: access},
		{Method: http.MethodGet, Path: "/api/v1/z", Access: access},
	}}
	fixed := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	srv := New(
		clock.NewFixedClock(fixed),
		ReadinessFunc(func(context.Context) error { return nil }),
		slog.New(slog.DiscardHandler),
		auth.NewStaticResolver(fixedPrincipal()),
		WithRoute("/api/v1/a", first),
		WithRoute("/api/v1/z", second),
		WithRoute("/api/v1/plain", http.NotFoundHandler()),
	)
	inventory := srv.Inventory()
	if len(inventory) != 3 {
		t.Fatalf("inventory = %+v, want 3 deduplicated routes", inventory)
	}
	want := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/a"},
		{http.MethodGet, "/api/v1/z"},
		{http.MethodPost, "/api/v1/z"},
	}
	for i, route := range inventory {
		if route.Method != want[i].method || route.Path != want[i].path {
			t.Fatalf("inventory[%d] = %s %s, want %s %s", i, route.Method, route.Path, want[i].method, want[i].path)
		}
	}
}
