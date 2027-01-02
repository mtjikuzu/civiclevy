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

const (
	operatorReimbursementCreateDescription = "A refund operator claims one reimbursement for a list of its validated claims."
	operatorReimbursementReadDescription   = "Payments staff roles read an operator reimbursement."
	operatorReimbursementRolesPointer      = "/roles"
)

type operatorReimbursementHandler struct {
	svc *OperatorReimbursementService
}

// NewOperatorReimbursementHandler exposes operator reimbursement create and reads.
func NewOperatorReimbursementHandler(db *Store, pack *countrypack.Pack,
	c clock.Clock,
) http.Handler {
	h := operatorReimbursementHandler{svc: NewOperatorReimbursementService(
		OperatorReimbursementDeps{Store: db, Pack: pack, Clock: c})}
	create := httproute.Access{
		Roles: []string{RoleRefundOperator}, Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true, Description: operatorReimbursementCreateDescription,
	}
	read := httproute.Access{
		Roles: paymentStaffRoles, Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true, Description: operatorReimbursementReadDescription,
	}
	closure := httproute.Access{
		Roles: h.svc.batches.releasePayoutRoles(), Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true, Description: operatorReimbursementClosureAccess,
	}
	keyedCreate := idempotency.New(db).Handler(http.HandlerFunc(h.create))
	keyedClose := idempotency.New(db).Handler(http.HandlerFunc(h.closeReimbursement))
	mux := httproute.NewMux()
	mux.Handle(OperatorReimbursementsPath,
		h.authorize(http.MethodPost, create, keyedCreate.ServeHTTP), httproute.POST(create))
	mux.Handle(OperatorReimbursementPath,
		h.authorize(http.MethodGet, read, h.get), httproute.GET(read))
	mux.Handle(OperatorReimbursementClosurePath,
		h.authorize(http.MethodPost, closure, keyedClose.ServeHTTP), httproute.POST(closure))
	return mux
}

func (h operatorReimbursementHandler) authorize(method string, access httproute.Access,
	next http.HandlerFunc,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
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
		if !slices.ContainsFunc(access.Roles, func(role string) bool {
			return actor.HasRole(auth.Role(role))
		}) {
			api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing,
				operatorReimbursementRolesPointer, access.Description))
			return
		}
		next(w, r)
	}
}

func (h operatorReimbursementHandler) create(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.PrincipalFrom(r.Context())
	var req CreateOperatorReimbursementRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.Create(r.Context(), actor, api.RequestID(r.Context()), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	w.Header().Set("Location", OperatorReimbursementsPath+"/"+view.Reference)
	writePaymentJSON(w, http.StatusCreated, view)
}

func (h operatorReimbursementHandler) get(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.PrincipalFrom(r.Context())
	view, err := h.svc.Get(r.Context(), actor, r.PathValue("reimbursement"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}

func (h operatorReimbursementHandler) closeReimbursement(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.PrincipalFrom(r.Context())
	var req CloseOperatorReimbursementRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.Close(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("reimbursement"), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}
