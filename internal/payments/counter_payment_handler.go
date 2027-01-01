package payments

import (
	"context"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

const counterPaymentAccessDescription = "A cashier records a counter payment at their open till session; a caller without the cashier role receives 403 role_missing, a supervisor cannot operate the session they supervised and receives 403 supervisor_is_cashier, and another cashier receives 403 role_missing."

var counterPaymentAccess = httproute.Access{
	Roles:             []string{RoleCashier},
	Ownership:         accessNone,
	Office:            accessNone,
	SeparationOfDuty:  true,
	RequiresPrincipal: true,
	Description:       counterPaymentAccessDescription,
}

type counterPaymentHandler struct {
	svc   *CounterPaymentService
	keyed http.Handler
}

// NewCounterPaymentHandler exposes recording a counter payment at an open till
// session. A request that repeats an Idempotency-Key replays the stored
// answer and records nothing new. Every request answers 404 when the pack
// leaves the cash office disabled.
func NewCounterPaymentHandler(svc *CounterPaymentService) http.Handler {
	h := counterPaymentHandler{svc: svc}
	var db *Store
	if svc != nil {
		db = svc.store
	}
	h.keyed = idempotency.New(db).Handler(http.HandlerFunc(h.create))
	mux := httproute.NewMux()
	mux.Handle(CounterPaymentsPath, h.record, httproute.POST(counterPaymentAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h counterPaymentHandler) record(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil || h.svc.pack == nil || !h.svc.pack.CashOfficeEnabled() {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	h.keyed.ServeHTTP(w, r)
}

func (h counterPaymentHandler) create(w http.ResponseWriter, r *http.Request) {
	serveTillBody(w, r, http.StatusCreated,
		func(ctx context.Context, actor auth.Principal,
			request CounterPaymentRequest,
		) (CounterPayment, error) {
			return h.svc.Record(ctx, actor, api.RequestID(ctx), request)
		})
}
