package payments

import (
	"encoding/json"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// NewPaymentHealthHandler serves the authenticated Payments health read.
func NewPaymentHealthHandler(st *Store, pack *countrypack.Pack, c clock.Clock,
	lines BankLineBacklog,
) http.Handler {
	svc := NewPaymentHealthService(PaymentHealthDeps{
		Store: st, Pack: pack, Clock: c, Lines: lines,
	})
	access := httproute.Access{
		Roles: paymentStaffRoles, Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true, Description: paymentHealthRoleDetail,
	}
	mux := httproute.NewMux()
	mux.Handle(PaymentHealthPath, servePaymentHealth(svc), httproute.GET(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func servePaymentHealth(svc *PaymentHealthService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			api.WriteProblem(w, r, api.Problem{
				Status: http.StatusMethodNotAllowed, Instance: api.RequestID(r.Context()),
			})
			return
		}
		actor, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
			return
		}
		health, err := svc.Read(r.Context(), actor, api.RequestID(r.Context()))
		if err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(health)
	}
}
