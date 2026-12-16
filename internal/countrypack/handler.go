package countrypack

import (
	"encoding/json"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

// Handler serves the safe, public self-service choices from a validated pack.
type Handler struct {
	pack *Pack
}

// NewHandler returns a read-only handler for p's public choices.
func NewHandler(p *Pack) http.Handler {
	return &Handler{pack: p}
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
