// Package httproute wraps net/http's ServeMux so business handlers expose the
// routes they actually mount together with the access policy enforced for each
// operation. The inventory is used by documentation drift tests.
package httproute

import (
	"net/http"
	"reflect"
	"strings"
)

// Access describes the enforced authentication and authorization rule for one
// operation. Roles is an any-of list; an empty list means any authenticated
// principal. Ownership, Office and Separation describe the domain checks that
// run after the shared authentication middleware.
type Access struct {
	Roles             []string `json:"roles,omitempty"`
	Ownership         string   `json:"ownership"`
	Office            string   `json:"office"`
	SeparationOfDuty  bool     `json:"separation_of_duties"`
	RequiresPrincipal bool     `json:"requires_principal"`
	Description       string   `json:"description"`
}

// Route is one exposed method and path pattern with its enforced access rule.
type Route struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Access Access `json:"access"`
}

// MethodAccess pairs an HTTP method with the access rule for that method.
type MethodAccess struct {
	Method string
	Access Access
}

// DELETE returns a DELETE method route descriptor.
func DELETE(a Access) MethodAccess { return MethodAccess{Method: http.MethodDelete, Access: a} }

// GET returns a GET method route descriptor.
func GET(a Access) MethodAccess { return MethodAccess{Method: http.MethodGet, Access: a} }

// HEAD returns a HEAD method route descriptor.
func HEAD(a Access) MethodAccess { return MethodAccess{Method: http.MethodHead, Access: a} }

// POST returns a POST method route descriptor.
func POST(a Access) MethodAccess { return MethodAccess{Method: http.MethodPost, Access: a} }

// PUT returns a PUT method route descriptor.
func PUT(a Access) MethodAccess { return MethodAccess{Method: http.MethodPut, Access: a} }

// Mux wraps *http.ServeMux and records every business route mounted on it.
type Mux struct {
	*http.ServeMux
	routes []Route
}

// NewMux returns an empty instrumented mux.
func NewMux() *Mux {
	return &Mux{ServeMux: http.NewServeMux()}
}

// Handle mounts fn at pattern and records one route per declared method. The
// pattern is registered exactly once on the underlying ServeMux.
func (m *Mux) Handle(pattern string, fn http.HandlerFunc, methods ...MethodAccess) {
	m.HandleFunc(pattern, fn)
	m.record(pattern, methods...)
}

// HandleUnattended mounts fn at pattern without adding it to the business
// inventory. It is reserved for catch-all 404 handlers.
func (m *Mux) HandleUnattended(pattern string, fn http.HandlerFunc) {
	m.HandleFunc(pattern, fn)
}

func (m *Mux) record(pattern string, methods ...MethodAccess) {
	for _, method := range methods {
		m.routes = append(m.routes, Route{
			Method: strings.ToUpper(method.Method),
			Path:   pattern,
			Access: cloneAccess(method.Access),
		})
	}
}

// RouteCatalog implements Cataloger.
func (m *Mux) RouteCatalog() []Route {
	return m.Routes()
}

// Routes returns a copy of the recorded inventory.
func (m *Mux) Routes() []Route {
	out := make([]Route, len(m.routes))
	for i, route := range m.routes {
		out[i] = route
		out[i].Access = cloneAccess(route.Access)
	}
	return out
}

func cloneAccess(a Access) Access {
	a.Roles = append([]string(nil), a.Roles...)
	return a
}

type wrapped struct {
	next   http.Handler
	routes []Route
}

func (w wrapped) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.next.ServeHTTP(rw, r)
}

// RouteCatalog returns the routes exposed by the wrapped handler.
func (w wrapped) RouteCatalog() []Route {
	return w.routes
}

// Wrap attaches a route catalog to h without changing its HTTP behaviour.
func Wrap(h http.Handler, routes []Route) http.Handler {
	copied := make([]Route, len(routes))
	for i, route := range routes {
		copied[i] = route
		copied[i].Access = cloneAccess(route.Access)
	}
	return wrapped{next: h, routes: copied}
}

// Cataloger is implemented by handlers that expose a route inventory.
type Cataloger interface {
	RouteCatalog() []Route
}

// CatalogFrom returns a copy of h's route inventory when h exposes one.
func CatalogFrom(h http.Handler) []Route {
	if h == nil {
		return nil
	}
	value := reflect.ValueOf(h)
	if value.Kind() == reflect.Pointer && value.IsNil() {
		return nil
	}
	cataloger, ok := h.(Cataloger)
	if !ok {
		return nil
	}
	return cataloger.RouteCatalog()
}
