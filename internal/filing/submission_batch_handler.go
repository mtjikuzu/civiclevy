package filing

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Bulk return submission batch paths served by
// filing.NewSubmissionBatchHandler.
const (
	ReturnSubmissionBatchesPath    = "/api/v1/return-submission-batches"
	ReturnSubmissionBatchPath      = "/api/v1/return-submission-batches/{batch}"
	ReturnSubmissionBatchItemsPath = "/api/v1/return-submission-batches/{batch}/items"
)

var (
	submissionBatchSubmitAccess = httproute.Access{
		Roles:             []string{string(auth.RoleApplicant)},
		Ownership:         accessNoneValue,
		Office:            accessNoneValue,
		RequiresPrincipal: true,
		Description:       "An applicant agent submits a bulk return batch and receives 202 with the batch reference and a status link; a caller without an applicant role receives 403 role_missing. Each item's mandate action and tax type are checked when the claimed job processes the item. An empty batch or one above the pack item limit stores nothing.",
	}
	submissionBatchReadAccess = httproute.Access{
		Roles:             []string{string(auth.RoleApplicant)},
		Ownership:         accessNoneValue,
		Office:            accessNoneValue,
		RequiresPrincipal: true,
		Description:       "The applicant who submitted the batch reads its state, counts and status link; another applicant or an unknown batch receives 404; a caller without an applicant role receives 403 role_missing.",
	}
	submissionBatchItemsReadAccess = httproute.Access{
		Roles:             []string{string(auth.RoleApplicant)},
		Ownership:         accessNoneValue,
		Office:            accessNoneValue,
		RequiresPrincipal: true,
		Description:       "The applicant who submitted the batch reads its items in position order; another applicant or an unknown batch receives 404; a caller without an applicant role receives 403 role_missing. With complete=true, any pending item answers 409 batch_not_complete at /items.",
	}
)

type submissionBatchHandler struct {
	service *SubmissionBatchService
}

// NewSubmissionBatchHandler serves accepting a bulk return submission batch
// and reading its state over the Filing schema store.
func NewSubmissionBatchHandler(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	opts ...ReturnServiceOption,
) http.Handler {
	h := submissionBatchHandler{service: NewSubmissionBatchService(st, pack, c, opts...)}
	mux := httproute.NewMux()
	submit := idempotency.New(st).Handler(http.HandlerFunc(h.handleSubmit))
	mux.Handle(ReturnSubmissionBatchesPath, submit.ServeHTTP, httproute.POST(submissionBatchSubmitAccess))
	mux.Handle(ReturnSubmissionBatchPath, h.handleGet, httproute.GET(submissionBatchReadAccess))
	mux.Handle(ReturnSubmissionBatchItemsPath, h.handleItems,
		httproute.GET(submissionBatchItemsReadAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h submissionBatchHandler) handleSubmit(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	if r.Header.Get(idempotency.HeaderKey) == "" {
		writeIdempotencyKeyRequired(w, r)
		return
	}
	var input SubmissionBatchInput
	if err := api.DecodeJSON(r, &input); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.service.SubmitBatch(r.Context(), actor, input)
	if err == nil {
		w.Header().Set("Location", view.StatusLink)
	}
	writeReturnResult(w, r, http.StatusAccepted, view, err)
}

func (h submissionBatchHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.service.GetBatch(r.Context(), actor, r.PathValue("batch"))
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func (h submissionBatchHandler) handleItems(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	complete, ok := submissionBatchCompleteQuery(w, r)
	if !ok {
		return
	}
	items, err := h.service.ListItems(r.Context(), actor, r.PathValue("batch"), complete)
	writeReturnResult(w, r, http.StatusOK, items, err)
}

func submissionBatchCompleteQuery(w http.ResponseWriter, r *http.Request) (bool, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("complete"))
	if raw == "" {
		return false, true
	}
	complete, err := strconv.ParseBool(raw)
	if err != nil {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnprocessableEntity),
			Status:   http.StatusUnprocessableEntity,
			Detail:   validationFailedDetail,
			Instance: api.RequestID(r.Context()),
			Errors: []api.FieldError{{
				Pointer: submissionBatchCompletePointer, Reason: reasonFieldWrongType,
				Detail: "complete must be true or false",
			}},
		})
		return false, false
	}
	return complete, true
}

func (h submissionBatchHandler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   api.SafeDetail(http.StatusNotFound),
		Instance: api.RequestID(r.Context()),
	})
}
