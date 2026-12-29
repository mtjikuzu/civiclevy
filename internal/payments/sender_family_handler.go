package payments

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

const (
	senderFamilyCacheControl = "Cache-Control"
	senderFamilyNoStore      = "no-store"
)

type senderFamilyHandler struct {
	svc *SenderFamilyService
}

// NewSenderFamilyHandler exposes sender family reads, takeover and adoption.
func NewSenderFamilyHandler(svc *SenderFamilyService) http.Handler {
	h := senderFamilyHandler{svc: svc}
	access := httproute.Access{
		Roles: paymentStaffRoles, Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true, Description: senderFamilyAccessDescription,
	}
	var takeover http.Handler = http.HandlerFunc(h.takeover)
	if svc != nil && svc.store != nil {
		takeover = idempotency.New(svc.store).Handler(takeover)
	}
	mux := httproute.NewMux()
	mux.Handle(SenderFamiliesPath, h.list, httproute.GET(access))
	mux.Handle(SenderFamilyAdoptionsPath, h.adopt, httproute.POST(access))
	mux.Handle(SenderFamilyTakeoverPath, takeover.ServeHTTP, httproute.POST(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h senderFamilyHandler) list(w http.ResponseWriter, r *http.Request) {
	if !allowSenderFamilyMethod(w, r, http.MethodGet) {
		return
	}
	actor, ok := senderFamilyPrincipal(w, r)
	if !ok || !authorizeSenderFamily(w, r, actor) {
		return
	}
	families, err := h.svc.List(r.Context())
	if err != nil {
		writeSenderFamilyError(w, r, err)
		return
	}
	w.Header().Set(senderFamilyCacheControl, senderFamilyNoStore)
	writeSenderFamilyJSON(w, http.StatusOK, families)
}

func (h senderFamilyHandler) adopt(w http.ResponseWriter, r *http.Request) {
	if !allowSenderFamilyMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := senderFamilyPrincipal(w, r)
	if !ok || !authorizeSenderFamily(w, r, actor) {
		return
	}
	var req SenderFamilyAdoptionRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	adoption, err := h.svc.Adopt(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue(senderFamilyFieldFamily), req)
	if err != nil {
		writeSenderFamilyError(w, r, err)
		return
	}
	w.Header().Set(senderFamilyCacheControl, senderFamilyNoStore)
	writeSenderFamilyJSON(w, http.StatusCreated, adoption)
}

func (h senderFamilyHandler) takeover(w http.ResponseWriter, r *http.Request) {
	if !allowSenderFamilyMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := senderFamilyPrincipal(w, r)
	if !ok || !authorizeSenderFamily(w, r, actor) {
		return
	}
	family, err := h.svc.Takeover(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue(senderFamilyFieldFamily))
	if err != nil {
		writeSenderFamilyError(w, r, err)
		return
	}
	w.Header().Set(senderFamilyCacheControl, senderFamilyNoStore)
	writeSenderFamilyJSON(w, http.StatusOK, family)
}

func allowSenderFamilyMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
	return false
}

func senderFamilyPrincipal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok || actor.ID == "" {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return auth.Principal{}, false
	}
	return actor, true
}

func authorizeSenderFamily(w http.ResponseWriter, r *http.Request, actor auth.Principal) bool {
	if hasPaymentStaffRole(actor) {
		return true
	}
	api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing,
		"/roles", paymentRoleRequiredDetail))
	return false
}

func writeSenderFamilyError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *senderFamilyValidationError
	if errors.As(err, &validation) {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusUnprocessableEntity),
			Status: http.StatusUnprocessableEntity, Detail: api.SafeDetail(http.StatusUnprocessableEntity),
			Instance: api.RequestID(r.Context()), Errors: validation.issues,
		})
		return
	}
	api.WriteErrorProblem(w, r, err)
}

func writeSenderFamilyJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
