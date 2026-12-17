package audit

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

type timelineHandler struct {
	svc *TimelineService
}

var (
	timelineAccess = httproute.Access{
		Roles:             []string{"auditor"},
		Ownership:         "own_office",
		Office:            "own_office",
		RequiresPrincipal: true,
		Description:       "An auditor with an assigned active office. When a target filter is supplied and resolves, the target's office must equal the auditor's active office; otherwise 403.",
	}
	progressAccess = httproute.Access{
		Roles:             []string{"applicant", "maker", "checker", "auditor"},
		Ownership:         "owner_or_staff_same_office",
		Office:            "target_same_office",
		RequiresPrincipal: true,
		Description:       "The target owner, or a maker, checker or auditor whose active office is in scope and matches the target's office. Another applicant receives 404; other roles receive 403.",
	}
)

// NewTimelineHandler returns the read-only HTTP surface for the auditor
// timeline and applicant-safe progress. Every other method is rejected with
// 405 so no transport path can edit, delete or reorder trail records.
func NewTimelineHandler(svc *TimelineService) http.Handler {
	h := timelineHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle("/api/v1/audit/timeline", h.handleTimeline, httproute.GET(timelineAccess))
	mux.Handle("/api/v1/audit/progress", h.handleProgress, httproute.GET(progressAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h timelineHandler) handleTimeline(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeTimelineMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeTimelineUnauthorized(w, r)
		return
	}
	filter, err := parseTimelineQuery(r)
	if err != nil {
		writeTimelineError(w, r, err)
		return
	}
	page, err := h.svc.Timeline(r.Context(), principal, api.RequestID(r.Context()), filter)
	if err != nil {
		writeTimelineError(w, r, err)
		return
	}
	writeTimelineJSON(w, http.StatusOK, page)
}

func (h timelineHandler) handleProgress(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeTimelineMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeTimelineUnauthorized(w, r)
		return
	}
	query := r.URL.Query()
	targetType := query.Get("target_type")
	if targetType == "" {
		targetType = query.Get("target_kind")
	}
	view, err := h.svc.Progress(r.Context(), principal, api.RequestID(r.Context()),
		targetType, query.Get("target"))
	if err != nil {
		writeTimelineError(w, r, err)
		return
	}
	writeTimelineJSON(w, http.StatusOK, view)
}

func (h timelineHandler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   "not found",
		Instance: api.RequestID(r.Context()),
	})
}

func parseTimelineQuery(r *http.Request) (TimelineFilter, error) {
	query := r.URL.Query()
	filter := TimelineFilter{
		TargetType: query.Get("target_type"),
		Target:     query.Get("target"),
		Actor:      query.Get("actor"),
		Cursor:     query.Get("cursor"),
	}
	if filter.TargetType == "" {
		filter.TargetType = query.Get("target_kind")
	}
	if raw := query.Get("from"); raw != "" {
		parsed, err := parseTimelineTime(raw)
		if err != nil {
			return TimelineFilter{}, err
		}
		filter.From = &parsed
	}
	if raw := query.Get("to"); raw != "" {
		parsed, err := parseTimelineTime(raw)
		if err != nil {
			return TimelineFilter{}, err
		}
		filter.To = &parsed
	}
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			return TimelineFilter{}, domain.NewError(domain.CodeInvalid, "invalid limit")
		}
		filter.Limit = limit
	}
	return filter, nil
}

func parseTimelineTime(raw string) (time.Time, error) {
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed, nil
	}
	if parsed, err := time.Parse(time.DateOnly, raw); err == nil {
		return parsed, nil
	}
	return time.Time{}, domain.NewError(domain.CodeInvalid, "invalid time")
}

func writeTimelineUnauthorized(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusUnauthorized),
		Status:   http.StatusUnauthorized,
		Detail:   "authentication required",
		Instance: api.RequestID(r.Context()),
	})
}

func writeTimelineMethodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusMethodNotAllowed),
		Status:   http.StatusMethodNotAllowed,
		Detail:   "method not allowed",
		Instance: api.RequestID(r.Context()),
	})
}

func writeTimelineError(w http.ResponseWriter, r *http.Request, err error) {
	status := api.Status(err)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(status),
		Status:   status,
		Detail:   timelineSafeDetail(status),
		Instance: api.RequestID(r.Context()),
	})
}

func timelineSafeDetail(status int) string {
	switch status {
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not found"
	case http.StatusUnprocessableEntity:
		return "invalid input"
	case http.StatusUnauthorized:
		return "authentication required"
	default:
		return "internal server error"
	}
}

func writeTimelineJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
