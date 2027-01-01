package payments

import (
	"net/http"
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

const payoutBatchAccessDescription = "A treasury officer with release_payout prepares, reads, withdraws, releases and cancels payout batches."

type payoutBatchHandler struct {
	svc    *PayoutBatchService
	access httproute.Access
}

// NewPayoutBatchHandler exposes payout batch preparation, reads, withdrawal,
// release and cancellation.
func NewPayoutBatchHandler(svc *PayoutBatchService) http.Handler {
	access := httproute.Access{
		Roles: payoutBatchRoles(svc), Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true, Description: payoutBatchAccessDescription,
	}
	h := payoutBatchHandler{svc: svc, access: access}
	mux := httproute.NewMux()
	mux.Handle(PayoutBatchesPath, h.collection,
		httproute.GET(access), httproute.POST(access))
	mux.Handle(PayoutBatchPath, h.guard(http.MethodGet, h.get), httproute.GET(access))
	mux.Handle(PayoutBatchWithdrawalPath, h.guard(http.MethodPost, h.withdraw),
		httproute.POST(access))
	mux.Handle(PayoutBatchFilePath, h.guard(http.MethodGet, h.file), httproute.GET(access))
	signature := access
	signature.SeparationOfDuty = true
	signature.Description = "A treasury officer with release_payout can sign only if another officer prepared the batch and the signer neither made nor approved any included claim."
	mux.Handle(PayoutBatchSignaturePath, h.guard(http.MethodPost, h.release),
		httproute.POST(signature))
	mux.Handle(PayoutBatchCancellationPath, h.guard(http.MethodPost, h.cancel),
		httproute.POST(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func payoutBatchRoles(svc *PayoutBatchService) []string {
	if svc == nil {
		return nil
	}
	return svc.releasePayoutRoles()
}

func (h payoutBatchHandler) guard(method string,
	next func(http.ResponseWriter, *http.Request, auth.Principal),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(refundCacheControl, refundCacheControlNoStore)
		if r.Method != method {
			w.Header().Set("Allow", method)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
			return
		}
		actor, ok := h.authorized(w, r)
		if !ok {
			return
		}
		if method == http.MethodPost {
			h.command(w, r, actor, next)
			return
		}
		next(w, r, actor)
	}
}

func (h payoutBatchHandler) collection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(refundCacheControl, refundCacheControlNoStore)
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := h.authorized(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		h.list(w, r, actor)
		return
	}
	h.command(w, r, actor, h.prepare)
}

// Check current access before consulting a stored response, including for a
// signature replay, which must never attempt another channel handoff.
func (h payoutBatchHandler) command(w http.ResponseWriter, r *http.Request, actor auth.Principal,
	next func(http.ResponseWriter, *http.Request, auth.Principal),
) {
	idempotency.New(h.svc.store).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next(w, r, actor)
	})).ServeHTTP(w, r)
}

func (h payoutBatchHandler) authorized(w http.ResponseWriter, r *http.Request,
) (auth.Principal, bool) {
	actor, _ := auth.PrincipalFrom(r.Context())
	switch {
	case actor.ID == "":
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
	case h.svc.available() != nil:
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
	case !h.svc.permitted(actor):
		err := domain.NewForbidden(domain.ReasonRoleMissing, payoutBatchRolesPointer,
			h.access.Description)
		api.WriteErrorProblem(w, r, err)
	default:
		return actor, true
	}
	return auth.Principal{}, false
}

func (h payoutBatchHandler) prepare(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	var req PayoutBatchRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	batch, err := h.svc.Prepare(r.Context(), actor, api.RequestID(r.Context()), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusCreated, batch)
}

func (h payoutBatchHandler) list(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	batches, err := h.svc.List(r.Context(), actor)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, batches)
}

func (h payoutBatchHandler) get(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	batch, err := h.svc.Get(r.Context(), actor, r.PathValue("batch"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, batch)
}

func (h payoutBatchHandler) withdraw(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	batch, err := h.svc.Withdraw(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("batch"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, batch)
}

func (h payoutBatchHandler) release(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	batch, err := h.svc.Release(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("batch"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, batch)
}

func (h payoutBatchHandler) cancel(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	batch, err := h.svc.Cancel(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("batch"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, batch)
}

func (h payoutBatchHandler) file(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	file, err := h.svc.File(r.Context(), actor, r.PathValue("batch"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", payoutFileContentType)
	w.Header().Set("Content-Disposition",
		`attachment; filename="`+file.Reference+`.xml"`)
	w.Header().Set(payoutFileDigestHeader, file.SHA256)
	w.Header().Set(payoutFileCountHeader, strconv.Itoa(file.InstructionCount))
	w.Header().Set(payoutFileControlSumHeader, file.ControlSum)
	_, _ = w.Write(file.Bytes)
}
