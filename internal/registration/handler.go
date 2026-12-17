package registration

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type handler struct {
	svc *Service
}

// NewHandler returns the HTTP handler for registration decisions, review
// queue, duplicate resolution, withdrawal, return, rejection, approval,
// scoped TIN lookup and the owner's own profile.
func NewHandler(svc *Service) http.Handler {
	h := handler{svc: svc}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/registrations/review-queue", h.handleQueue)
	mux.HandleFunc("/api/v1/registrations/{id}", h.handleApplication)
	mux.HandleFunc("/api/v1/registrations/{id}/submit", h.handleSubmit)
	mux.HandleFunc("/api/v1/registrations/{id}/withdraw", h.handleWithdraw)
	mux.HandleFunc("/api/v1/registrations/{id}/return", h.handleReturn)
	mux.HandleFunc("/api/v1/registrations/{id}/reject", h.handleReject)
	mux.HandleFunc("/api/v1/registrations/{id}/revise", h.handleRevise)
	mux.HandleFunc("/api/v1/registrations/{id}/approve", h.handleApprove)
	mux.HandleFunc("/api/v1/registrations/{id}/candidates/{candidate}/resolve", h.handleResolve)
	mux.HandleFunc("/api/v1/registrations/{id}/selections/evaluate", h.handleEvaluateApplication)
	mux.HandleFunc("/api/v1/taxpayers/{tin}", h.handleLookup)
	mux.HandleFunc("/api/v1/taxpayers/{tin}/tax-types", h.handleTaxTypes)
	mux.HandleFunc("/api/v1/taxpayers/{tin}/tax-types/evaluate", h.handleEvaluateTaxChoices)
	mux.HandleFunc("/api/v1/profile", h.handleProfile)
	mux.HandleFunc("/", h.handleNotFound)
	return idempotency.New(svc.store).Handler(mux)
}

func (h handler) handleQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	apps, err := h.svc.ReviewQueue(r.Context(), principal, api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, apps)
}

func (h handler) handleApplication(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	app, err := h.svc.Get(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleSubmit(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[SubmitRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Submit(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleWithdraw(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReasonRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Withdraw(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleReturn(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReasonRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Return(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleReject(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReasonRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Reject(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleRevise(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReviseRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Revise(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleApprove(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ApproveRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Approve(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleResolve(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ResolveRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.ResolveCandidate(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("id"), r.PathValue("candidate"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleEvaluateApplication(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[EvaluateSelectionsRequest](w, r)
	if !ok {
		return
	}
	evaluation, err := h.svc.EvaluateApplicationSelections(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, evaluation)
}

func (h handler) handleTaxTypes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		principal, ok := principalFrom(w, r)
		if !ok {
			return
		}
		registrations, err := h.svc.ListTypeRegistrations(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"))
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, registrations)
	case http.MethodPost:
		principal, req, ok := decodeAction[RequestTaxTypesRequest](w, r)
		if !ok {
			return
		}
		batch, err := h.svc.RequestTaxTypes(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"), req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, batch)
	default:
		writeMethodNotAllowed(w, r, "GET, POST")
	}
}

func (h handler) handleEvaluateTaxChoices(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[EvaluateSelectionsRequest](w, r)
	if !ok {
		return
	}
	evaluation, err := h.svc.EvaluateTaxChoices(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, evaluation)
}

func (h handler) handleLookup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	view, err := h.svc.LookupByTIN(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	view, err := h.svc.OwnProfile(r.Context(), principal, api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func decodeAction[T any](w http.ResponseWriter, r *http.Request) (auth.Principal, T, bool) {
	var req T
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return auth.Principal{}, req, false
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return auth.Principal{}, req, false
	}
	if err := api.DecodeJSON(r, &req); err != nil {
		writeError(w, r, err)
		return auth.Principal{}, req, false
	}
	return principal, req, true
}

func principalFrom(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnauthorized),
			Status:   http.StatusUnauthorized,
			Detail:   "authentication required",
			Instance: api.RequestID(r.Context()),
		})
		return auth.Principal{}, false
	}
	return principal, true
}

func (h handler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   "not found",
		Instance: api.RequestID(r.Context()),
	})
}

func writeMethodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusMethodNotAllowed),
		Status:   http.StatusMethodNotAllowed,
		Detail:   "method not allowed",
		Instance: api.RequestID(r.Context()),
	})
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *party.ValidationError
	if errors.As(err, &validation) {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnprocessableEntity),
			Status:   http.StatusUnprocessableEntity,
			Detail:   "validation failed",
			Instance: api.RequestID(r.Context()),
			Errors:   apiIssues(validation.Issues),
		})
		return
	}
	status := api.Status(err)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(status),
		Status:   status,
		Detail:   safeDetail(status),
		Instance: api.RequestID(r.Context()),
	})
}

func apiIssues(issues []party.FieldIssue) []api.FieldError {
	out := make([]api.FieldError, 0, len(issues))
	for _, issue := range issues {
		out = append(out, api.FieldError{
			Pointer: issue.Pointer,
			Reason:  issue.Reason,
			Detail:  issue.Detail,
		})
	}
	return out
}

func safeDetail(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid request body"
	case http.StatusUnauthorized:
		return "authentication required"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusRequestEntityTooLarge:
		return "request body too large"
	case http.StatusUnprocessableEntity:
		return "invalid input"
	default:
		return "internal server error"
	}
}
