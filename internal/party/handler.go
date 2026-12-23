package party

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/micro"
)

type handler struct {
	svc *Service
}

const (
	draftServingOffice  = "draft_serving_office"
	accessNone          = "none"
	accessRoleApplicant = string(auth.RoleApplicant)
	accessRoleMaker     = string(auth.RoleMaker)
	accessRoleChecker   = string(auth.RoleChecker)
	accessRoleAuditor   = string(auth.RoleAuditor)
)

var (
	bindingAccess = httproute.Access{
		Roles: []string{accessRoleApplicant}, Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true,
		Description:       "An applicant proves identity and control of the phone on file for an unbound active individual.",
	}
	createDraftAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker},
		Ownership:         accessNone,
		Office:            "maker_active_office",
		RequiresPrincipal: true,
		Description:       "An applicant creates a self-service draft owned by its principal ID. A maker creates an assisted draft with no owner in its active, pack-configured office. Other roles are refused with 403.",
	}
	readDraftAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker, accessRoleChecker, accessRoleAuditor},
		Ownership:         "owner_or_staff_same_office",
		Office:            draftServingOffice,
		RequiresPrincipal: true,
		Description:       "The draft owner, or a maker, checker or auditor whose active office is in scope and matches the draft's serving office. Another applicant receives 404; other roles receive 403.",
	}
	writeDraftAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker},
		Ownership:         "owner_or_maker_same_office",
		Office:            draftServingOffice,
		RequiresPrincipal: true,
		Description:       "The draft owner, or a maker whose active office is in scope and matches the draft's serving office. A conversion draft is owner-only. Another applicant receives 404; other roles receive 403.",
	}
)

// NewHandler returns the HTTP handler for party draft routes. Field packets
// retain their own signed replay key. Other writes use shared idempotency.
func NewHandler(svc *Service) http.Handler {
	h := handler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(fieldPath, h.handleField, httproute.POST(httproute.Access{
		Roles: []string{accessRoleMaker}, Ownership: accessNone, Office: "maker_active_office",
		RequiresPrincipal: true,
		Description:       "Only the signing maker in the captured active office may synchronise a field packet.",
	}))
	mux.Handle("/api/v1/parties/account-binding", h.handleBinding, httproute.POST(bindingAccess))
	mux.Handle("/api/v1/parties/drafts", h.handleCollection, httproute.POST(createDraftAccess))
	mux.Handle("/api/v1/parties/identity-checks", h.handleIdentityCheck, httproute.POST(createDraftAccess))
	mux.Handle("/api/v1/parties/drafts/{id}", h.handleDraft,
		httproute.GET(readDraftAccess), httproute.PUT(writeDraftAccess))
	mux.Handle("/api/v1/parties/drafts/{id}/completeness", h.handleCompleteness, httproute.GET(readDraftAccess))
	mux.Handle("/api/v1/parties/drafts/{id}/evidence", h.handleEvidence, httproute.POST(writeDraftAccess))
	officer := httproute.Access{Roles: []string{accessRoleMaker, accessRoleChecker}, Ownership: accessNone, Office: draftServingOffice, RequiresPrincipal: true, Description: "Scoped officers may obtain and use personal download links. Only independent checkers may review evidence or record a paper receipt."}
	review := officer
	review.SeparationOfDuty = true
	mux.Handle("/api/v1/parties/drafts/{id}/evidence/{reference}", h.handleEvidenceItem, httproute.GET(officer), httproute.POST(review))
	mux.HandleUnattended("/", h.handleNotFound)
	wrapped := idempotency.New(svc.store).Handler(mux)
	return httproute.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Field replay is atomic with capture and must recheck scope on every delivery.
		if r.URL.Path == fieldPath {
			mux.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/evidence") {
			// Bound the base64 envelope separately from the decoded pack limit.
			r = api.WithRequestLimit(r, int64(svc.pack.Evidence.MaxMB)<<21+api.MaxRequestBytes)
		}
		wrapped.ServeHTTP(w, r)
	}), mux.Routes())
}

func (h handler) handleCollection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeUnauthorized(w, r)
		return
	}
	var req createRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		writeError(w, r, err)
		return
	}
	draft, err := h.svc.Create(r.Context(), principal, api.RequestID(r.Context()), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, draft)
}

func (h handler) handleIdentityCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeUnauthorized(w, r)
		return
	}
	var req IdentityCheckRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		writeError(w, r, err)
		return
	}
	result, err := h.svc.CheckIdentityEntry(r.Context(), principal, api.RequestID(r.Context()), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h handler) handleDraft(w http.ResponseWriter, r *http.Request) {
	reference := r.PathValue("id")
	switch r.Method {
	case http.MethodGet:
		h.getDraft(w, r, reference)
	case http.MethodPut:
		h.reviseDraft(w, r, reference)
	default:
		writeMethodNotAllowed(w, r, http.MethodGet+", "+http.MethodPut)
	}
}

func (h handler) getDraft(w http.ResponseWriter, r *http.Request, reference string) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeUnauthorized(w, r)
		return
	}
	draft, err := h.svc.Get(r.Context(), principal, api.RequestID(r.Context()), reference)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, draft)
}

func (h handler) reviseDraft(w http.ResponseWriter, r *http.Request, reference string) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeUnauthorized(w, r)
		return
	}
	var req reviseRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		writeError(w, r, err)
		return
	}
	draft, err := h.svc.Revise(r.Context(), principal, api.RequestID(r.Context()), reference, req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, draft)
}

func (h handler) handleCompleteness(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeUnauthorized(w, r)
		return
	}
	result, err := h.svc.Completeness(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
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

func writeUnauthorized(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusUnauthorized),
		Status:   http.StatusUnauthorized,
		Detail:   "authentication required",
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

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *ValidationError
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
	detail := safeDetail(status)
	var open *openApplicationError
	var limited *rateLimitError
	switch {
	case errors.As(err, &open):
		detail = open.Error()
	case errors.As(err, &limited):
		status = http.StatusTooManyRequests
		detail = limited.Error()
		// Round up to HTTP-date precision so the retry cannot arrive early.
		retry := limited.retryAt.UTC().Add(time.Second - time.Nanosecond).Truncate(time.Second)
		w.Header().Set("Retry-After", retry.Format(http.TimeFormat))
	}
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(status),
		Status:   status,
		Detail:   detail,
		Instance: api.RequestID(r.Context()),
	})
}

func apiIssues(issues []FieldIssue) []api.FieldError {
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
	case http.StatusServiceUnavailable:
		return "service unavailable"
	case http.StatusRequestEntityTooLarge:
		return "request body too large"
	case http.StatusUnprocessableEntity:
		return "invalid input"
	default:
		return "internal server error"
	}
}

func (h handler) handleBinding(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeUnauthorized(w, r)
		return
	}
	var req bindingRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		writeError(w, r, err)
		return
	}
	result, err := h.svc.bindAccount(r.Context(), actor, api.RequestID(r.Context()), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h handler) handleEvidence(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeUnauthorized(w, r)
		return
	}
	var u uploadRequest
	if err := api.DecodeJSON(r, &u); err != nil {
		writeError(w, r, err)
		return
	}
	item, err := h.svc.upload(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("id"), u)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (h handler) handleEvidenceItem(w http.ResponseWriter, r *http.Request) {
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeUnauthorized(w, r)
		return
	}
	var q evidenceRequest
	switch r.Method {
	case http.MethodGet:
		q.Action = actionDownload
		q.token = r.URL.Query().Get("link")
	case http.MethodPost:
		if err := api.DecodeJSON(r, &q); err != nil {
			writeError(w, r, err)
			return
		}
	default:
		writeMethodNotAllowed(w, r, "GET, POST")
		return
	}
	q.id, q.ref, q.requestID = r.PathValue("id"), r.PathValue("reference"), api.RequestID(r.Context())
	result, err := h.svc.evidenceItem(r.Context(), actor, q)
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", result.MediaType)
		w.Header().Set("Content-Disposition", "attachment")
		_, _ = w.Write(result.content)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

const fieldPath = "/api/v1/parties/field-packets"

func (h handler) handleField(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeUnauthorized(w, r)
		return
	}
	var req micro.Envelope
	if err := api.DecodeJSON(r, &req); err != nil {
		writeError(w, r, err)
		return
	}
	key := r.Header.Get(idempotency.HeaderKey)
	ref, err := h.svc.syncPacket(r.Context(), actor, api.RequestID(r.Context()), key, req.Signed)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, micro.Receipt{ID: key, Reference: ref})
}
