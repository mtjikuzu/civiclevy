package httproute

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func sampleAccess() Access {
	return Access{
		Roles:             []string{"maker"},
		Ownership:         "owner_or_maker_same_office",
		Office:            "application_serving_office",
		SeparationOfDuty:  false,
		RequiresPrincipal: true,
		Description:       "sample policy",
	}
}

func TestMuxRecordsDeclaredMethodsAndServes(t *testing.T) {
	t.Parallel()
	mux := NewMux()
	ok := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	access := sampleAccess()
	mux.Handle("/api/v1/things/{id}", ok,
		GET(access), HEAD(access), POST(access), PUT(access), DELETE(access))
	mux.HandleUnattended("/", http.NotFound)

	routes := mux.Routes()
	if len(routes) != 5 {
		t.Fatalf("routes = %d, want 5", len(routes))
	}
	methods := make(map[string]bool)
	for _, route := range routes {
		methods[route.Method] = true
		if route.Path != "/api/v1/things/{id}" {
			t.Fatalf("route path = %q", route.Path)
		}
		if !reflect.DeepEqual(route.Access, access) {
			t.Fatalf("route access = %+v, want %+v", route.Access, access)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
		if !methods[method] {
			t.Errorf("missing method %s", method)
		}
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/things/abc", http.NoBody)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("mux POST status = %d, want 204", rec.Code)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/missing", http.NoBody))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("mux catch-all status = %d, want 404", rec.Code)
	}
}

func TestRoutesAndWrapReturnIndependentCopies(t *testing.T) {
	t.Parallel()
	mux := NewMux()
	access := sampleAccess()
	mux.Handle("/api/v1/things", func(http.ResponseWriter, *http.Request) {}, GET(access))
	routes := mux.Routes()
	routes[0].Path = "mutated"
	routes[0].Access.Roles[0] = "mutated"
	again := mux.RouteCatalog()
	if again[0].Path != "/api/v1/things" || again[0].Access.Roles[0] != "maker" {
		t.Fatalf("mutating returned inventory changed mux state: %+v", again[0])
	}

	wrapped := Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}), again)
	again[0].Path = "changed again"
	cataloged, ok := wrapped.(Cataloger)
	if !ok {
		t.Fatal("Wrap result does not implement Cataloger")
	}
	got := cataloged.RouteCatalog()
	if got[0].Path != "/api/v1/things" {
		t.Fatalf("mutating input routes changed wrapped inventory: %+v", got[0])
	}
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("wrapped handler status = %d, want 418", rec.Code)
	}
}

type nilCataloger struct{}

func (n *nilCataloger) ServeHTTP(http.ResponseWriter, *http.Request) {}

func (n *nilCataloger) RouteCatalog() []Route {
	return []Route{{Method: http.MethodGet, Path: "/nil"}}
}

type emptyCataloger struct{}

func (e emptyCataloger) ServeHTTP(http.ResponseWriter, *http.Request) {}

func (e emptyCataloger) RouteCatalog() []Route { return nil }

func TestCatalogFrom(t *testing.T) {
	t.Parallel()
	if got := CatalogFrom(nil); got != nil {
		t.Fatalf("CatalogFrom(nil) = %v, want nil", got)
	}
	if got := CatalogFrom(http.NotFoundHandler()); got != nil {
		t.Fatalf("CatalogFrom(plain handler) = %v, want nil", got)
	}
	var typedNil *nilCataloger
	if got := CatalogFrom(typedNil); got != nil {
		t.Fatalf("CatalogFrom(typed nil) = %v, want nil", got)
	}
	live := &nilCataloger{}
	if got := CatalogFrom(live); len(got) != 1 || got[0].Path != "/nil" {
		t.Fatalf("CatalogFrom(live) = %+v, want one /nil route", got)
	}
	if got := CatalogFrom(emptyCataloger{}); got != nil {
		t.Fatalf("CatalogFrom(empty cataloger) = %v, want nil", got)
	}
}
