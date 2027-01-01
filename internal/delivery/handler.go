package delivery

import (
	"encoding/json"
	"net/http"
	"net/url"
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

type recoveryResponse struct {
	ID     int64  `json:"dead_letter_id,omitempty"`
	Handle string `json:"handle,omitempty"`
	State  string `json:"state"`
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
			body, err = d.status(ctx, p, api.RequestID(ctx), strings.TrimSpace(q.Get("subject")), strings.TrimSpace(q.Get("destination")), parsePage(q))
		} else {
			handle := r.PathValue("id")
			letter := parseLetterHandle(handle)
			err = d.recoverLetter(ctx, p, api.RequestID(ctx), letter)
			if letter.source == registrySourceName {
				body = recoveryResponse{ID: letter.id, State: StatePending}
			} else {
				body = recoveryResponse{Handle: handle, State: StatePending}
			}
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

func parsePage(q url.Values) page {
	return page{limit: pageNumber(q, "limit", 100), offset: pageNumber(q, "offset", 0)}
}

func pageNumber(q url.Values, key string, fallback int) int {
	if !q.Has(key) {
		return fallback
	}
	n, err := strconv.Atoi(q.Get(key))
	if err != nil || len(q[key]) != 1 {
		return -1
	}
	return n
}
