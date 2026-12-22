package taxpayer

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// ValidityPath accepts one TIN or VAT account number.
const ValidityPath = "/api/v1/public/validity"

// NewValidityHandler exposes only the anonymous projection.
func NewValidityHandler(s *Service, signer ConsultationSigner) http.Handler {
	mux := httproute.NewMux()
	mux.Handle(ValidityPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
			return
		}
		client, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			client = r.RemoteAddr
		}
		var input string
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err == nil && len(q) == 1 && len(q["number"]) == 1 {
			input = q.Get("number")
		}
		id := api.RequestID(r.Context())
		out, retry, err := s.lookup(r.Context(), client, input, id, signer)
		switch {
		case retry > 0:
			w.Header().Set("Retry-After", strconv.Itoa(int((retry+time.Second-1)/time.Second)))
			api.WriteProblem(w, r, api.Problem{Status: http.StatusTooManyRequests, Instance: id})
		case errors.Is(err, errInvalidNumber):
			api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity, Instance: id, Errors: []api.FieldError{{Pointer: "/number", Reason: "invalid", Detail: "Supply one TIN or VAT number."}}})
		case err != nil:
			api.WriteProblem(w, r, api.Problem{Status: http.StatusServiceUnavailable, Instance: id})
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(out)
		}
	}, httproute.GET(httproute.Access{Ownership: "none", Office: "none", Description: "Public validity lookup under the current disclosure grant."}))
	return mux
}
