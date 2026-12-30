package payments

import (
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const paymentReferenceTooManyDetail = "too many requests"

var paymentReferenceAccess = httproute.Access{
	Ownership:         "none",
	Office:            "none",
	RequiresPrincipal: false,
	Description:       "Anonymous public payment reference lookup under the pack's public lookup rate limits; returns only state, amount rule, expected amount and masked payer name.",
}

// NewPaymentReferenceHandler serves the anonymous payment reference lookup.
func NewPaymentReferenceHandler(st *Store, pack *countrypack.Pack, c clock.Clock,
	registry RegistryFacts,
) http.Handler {
	s := NewPaymentReferenceService(st, pack, c, registry)
	mux := httproute.NewMux()
	mux.Handle(PaymentReferencePath, s.handle, httproute.GET(paymentReferenceAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (s *PaymentReferenceService) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	view, retry, err := s.Lookup(r.Context(), paymentReferenceClient(r.RemoteAddr),
		r.PathValue("reference"))
	if retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int((retry+time.Second-1)/time.Second)))
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusTooManyRequests, Detail: paymentReferenceTooManyDetail,
			Instance: api.RequestID(r.Context()),
		})
		return
	}
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(view)
}

func paymentReferenceClient(remoteAddr string) string {
	client, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return client
}
