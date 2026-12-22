package statistics

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Path is the authenticated register statistics endpoint.
const Path = "/api/v1/register/statistics"

// NewHandler serves the register-wide report behind shared authentication.
func NewHandler(s *Service) http.Handler {
	mux := httproute.NewMux()
	mux.Handle(Path, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: api.RequestID(r.Context())})
			return
		}
		report, err := s.Export(r.Context())
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, ErrUnavailable) {
				status = http.StatusServiceUnavailable
			}
			api.WriteProblem(w, r, api.Problem{Status: status, Instance: api.RequestID(r.Context())})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(report)
	}, httproute.GET(httproute.Access{Ownership: "none", Office: "none", RequiresPrincipal: true, Description: "Any authenticated principal can read register-wide anonymous aggregates."}))
	return mux
}
