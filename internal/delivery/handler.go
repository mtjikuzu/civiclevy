package delivery

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// Path is the collection of office-scoped event deliveries.
const Path = "/api/v1/deliveries"

// NewHandler exposes delivery metadata and separately authorised recovery.
func NewHandler(d *Dispatcher) http.Handler {
	mux := httproute.NewMux()
	read := httproute.Access{Roles: []string{"auditor", "supervisor"}, Ownership: "own_office", Office: "own_office", RequiresPrincipal: true, Description: "Auditors and supervisors may inspect deliveries in their assigned active office."}
	recoverAccess := read
	recoverAccess.Roles = []string{"supervisor"}
	recoverAccess.Description = "Supervisors may requeue unresolved dead letters in their assigned active office."
	mux.Handle(Path, d.endpoint(http.MethodGet), httproute.GET(read))
	mux.Handle(Path+"/dead-letters/{id}/requeue", d.endpoint(http.MethodPost), httproute.POST(recoverAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) { deliveryProblem(w, r, http.StatusNotFound) })
	return httproute.Wrap(idempotency.New(d.store).Handler(mux), mux.Routes())
}

func (d *Dispatcher) endpoint(method string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.Header().Set("Allow", method)
			deliveryProblem(w, r, http.StatusMethodNotAllowed)
			return
		}
		p, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			deliveryProblem(w, r, http.StatusUnauthorized)
			return
		}
		ctx := r.Context()
		var body any
		var err error
		if method == http.MethodGet {
			q := r.URL.Query()
			body, err = d.status(ctx, p, api.RequestID(ctx), strings.TrimSpace(q.Get("subject")), strings.TrimSpace(q.Get("destination")))
		} else {
			id, parseErr := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if parseErr != nil {
				id = 0
			}
			err = d.recoverLetter(ctx, p, api.RequestID(ctx), id)
			body = map[string]any{"dead_letter_id": id, "state": StatePending}
		}
		if err != nil {
			deliveryProblem(w, r, api.Status(err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}
}

func deliveryProblem(w http.ResponseWriter, r *http.Request, status int) {
	api.WriteProblem(w, r, api.Problem{Type: api.TypeBlank, Title: http.StatusText(status), Status: status, Instance: api.RequestID(r.Context())})
}
