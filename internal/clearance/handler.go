package clearance

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

type handler struct {
	svc *Service
}

var taskNoticeAccess = httproute.Access{
	Roles:             []string{"service", "maker", "checker"},
	Ownership:         "none",
	Office:            "actor_active_office",
	RequiresPrincipal: true,
	Description:       "A service, maker or checker with an assigned active office in scope reads or acknowledges a routed task notice. Acknowledgement is idempotent.",
}

// NewHandler returns the HTTP surface for reading a task notice and
// acknowledging it from the destination module.
func NewHandler(svc *Service) http.Handler {
	h := handler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle("/api/v1/task-notices/{id}", h.handleGet, httproute.GET(taskNoticeAccess))
	mux.Handle("/api/v1/task-notices/{id}/acknowledge", h.handleAcknowledge, httproute.POST(taskNoticeAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	var wrapped http.Handler = mux
	if svc != nil && svc.store != nil {
		wrapped = idempotency.New(svc.store).Handler(mux)
	}
	return httproute.Wrap(requireNoticeAccess(wrapped), mux.Routes())
}

// Check the current role before a stored acknowledgement can be replayed.
func requireNoticeAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, ok := auth.PrincipalFrom(r.Context())
		if !ok || actor.ID == "" {
			writeClearanceError(w, r, domain.ErrUnauthorized)
			return
		}
		if !actor.HasAnyRole(auth.RoleService, auth.RoleMaker, auth.RoleChecker) || !actor.OfficeAssigned() {
			writeClearanceError(w, r, domain.ErrForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h handler) handleGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeClearanceMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	id, err := parseNoticeID(r.PathValue("id"))
	if err != nil {
		writeClearanceError(w, r, err)
		return
	}
	notice, err := h.svc.GetNotice(r.Context(), id)
	if err != nil {
		writeClearanceError(w, r, err)
		return
	}
	writeClearanceJSON(w, http.StatusOK, notice)
}

func (h handler) handleAcknowledge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeClearanceMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	id, err := parseNoticeID(r.PathValue("id"))
	if err != nil {
		writeClearanceError(w, r, err)
		return
	}
	notice, err := h.svc.AcknowledgeNotice(r.Context(), id)
	if err != nil {
		writeClearanceError(w, r, err)
		return
	}
	writeClearanceJSON(w, http.StatusOK, notice)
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

func parseNoticeID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, ErrInvalidTaskNotice
	}
	return id, nil
}

func writeClearanceMethodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusMethodNotAllowed),
		Status:   http.StatusMethodNotAllowed,
		Detail:   "method not allowed",
		Instance: api.RequestID(r.Context()),
	})
}

func writeClearanceJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeClearanceError(w http.ResponseWriter, r *http.Request, err error) {
	status := api.Status(err)
	detail := "internal server error"
	switch status {
	case http.StatusNotFound:
		detail = "not found"
	case http.StatusUnprocessableEntity:
		detail = "invalid task notice request"
	case http.StatusUnauthorized:
		detail = "authentication required"
	case http.StatusForbidden:
		detail = "forbidden"
	case http.StatusConflict:
		detail = "conflict"
	case http.StatusBadRequest:
		detail = "invalid request body"
	}
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(status),
		Status:   status,
		Detail:   detail,
		Instance: api.RequestID(r.Context()),
	})
}
