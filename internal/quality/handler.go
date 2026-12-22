package quality

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Path serves the authenticated register quality report.
const Path = "/api/v1/register/quality"

// NewHandler mounts the aggregate and detailed views behind shared authentication.
func NewHandler(s *Service) http.Handler {
	mux := httproute.NewMux()
	mux.Handle(Path, s.handle, httproute.GET(httproute.Access{Ownership: "none", Office: "active for details", RequiresPrincipal: true, Description: "Authenticated aggregates. Only scoped staff can request active-office findings."}))
	return mux
}

func (s *Service) handle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := api.RequestID(ctx)
	fail := func(status int) { api.WriteProblem(w, r, api.Problem{Status: status, Instance: id}) }
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(http.StatusMethodNotAllowed)
		return
	}
	var report Report
	var err error
	switch r.URL.Query().Get("details") {
	case "true":
		p, _ := auth.PrincipalFrom(ctx)
		report, err = s.Details(ctx, p, id)
	case "", "false":
		report, err = s.Export(ctx)
	default:
		api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity, Instance: id, Errors: []api.FieldError{{Pointer: "/details", Reason: "invalid_boolean", Detail: "Use true or false."}}})
		return
	}
	if errors.Is(err, domain.ErrForbidden) {
		fail(http.StatusForbidden)
		return
	}
	if err != nil {
		fail(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(report)
}
