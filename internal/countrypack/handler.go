package countrypack

import (
	"encoding/json"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Handler serves the safe, public self-service choices from a validated pack.
type Handler struct {
	pack *Pack
}

// NewHandler returns a read-only handler for p's public choices.
func NewHandler(p *Pack) http.Handler {
	return &Handler{pack: p}
}

var publicChoicesAccess = httproute.Access{
	Ownership:         "none",
	Office:            "none",
	RequiresPrincipal: true,
	Description:       "Any authenticated principal with an assigned active office; the shared auth middleware enforces authentication and office assignment. No role or ownership check runs in the handler.",
}

// RouteCatalog lists the routes this handler exposes.
func (h *Handler) RouteCatalog() []httproute.Route {
	return []httproute.Route{
		{Method: http.MethodGet, Path: "/api/v1/pack", Access: publicChoicesAccess},
		{Method: http.MethodHead, Path: "/api/v1/pack", Access: publicChoicesAccess},
	}
}

// ServeHTTP answers GET and HEAD with the public choices.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", http.MethodGet+", "+http.MethodHead)
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusMethodNotAllowed),
			Status:   http.StatusMethodNotAllowed,
			Detail:   "method not allowed",
			Instance: api.RequestID(r.Context()),
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(h.pack.Public())
}
