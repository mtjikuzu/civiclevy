package payments

import (
	"net/http"
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

const touristPayoutAccessDescription = "A payments officer with manage_payments records tourist claim payouts."

type touristPayoutHandler struct {
	svc   *TouristPayoutService
	roles []string
}

// NewTouristPayoutHandler exposes the tourist claim payout route.
func NewTouristPayoutHandler(db *Store, pack *countrypack.Pack, c clock.Clock) http.Handler {
	svc := NewTouristPayoutService(TouristPayoutDeps{Store: db, Pack: pack, Clock: c})
	h := touristPayoutHandler{svc: svc, roles: touristPayoutRoles(pack)}
	access := httproute.Access{
		Roles: h.roles, Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true, Description: touristPayoutAccessDescription,
	}
	payout := idempotency.New(db).Handler(http.HandlerFunc(h.payout))
	mux := httproute.NewMux()
	mux.Handle(TouristClaimPayoutPath, h.authorize(http.MethodPost, payout.ServeHTTP), httproute.POST(access))
	return mux
}

func touristPayoutRoles(pack *countrypack.Pack) []string {
	if pack != nil && len(pack.Permissions[PermissionManagePayments]) > 0 {
		return slices.Clone(pack.Permissions[PermissionManagePayments])
	}
	return []string{RolePaymentsOfficer}
}

func (h touristPayoutHandler) authorize(method string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(refundCacheControl, refundCacheControlNoStore)
		if r.Method != method {
			w.Header().Set("Allow", method)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
			return
		}
		actor, ok := auth.PrincipalFrom(r.Context())
		if !ok || actor.ID == "" {
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
			return
		}
		if h.svc == nil || h.svc.available() != nil {
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
			return
		}
		if !slices.ContainsFunc(h.roles, func(role string) bool { return actor.HasRole(auth.Role(role)) }) {
			api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing,
				payoutBatchRolesPointer, touristPayoutAccessDescription))
			return
		}
		next(w, r)
	}
}

func (h touristPayoutHandler) payout(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.PrincipalFrom(r.Context())
	var req TouristPayoutRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	claim, err := h.svc.Payout(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("claim"), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, claim)
}
