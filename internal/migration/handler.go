package migration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

type handler struct {
	svc *Service
}

const (
	pathPreview         = "/api/v1/migrations/preview"
	pathScreen          = "/api/v1/migrations/screen"
	pathRelease         = "/api/v1/migrations/release"
	pathScreenOperators = "/api/v1/migrations/screen-operators"
)

var previewAccess = httproute.Access{
	Roles:             []string{string(auth.RoleService), string(auth.RoleMaker), string(auth.RoleChecker)},
	Ownership:         "none",
	Office:            "actor_active_office",
	RequiresPrincipal: true,
	Description:       "A service principal with an assigned active office in scope, or a maker or checker whose active office is valid and in scope previews a migration batch without writing business records.",
}

// NewHandler returns the HTTP handler for the migration preview dry run.
func NewHandler(svc *Service) http.Handler {
	h := handler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(pathPreview, h.handlePreview, httproute.POST(previewAccess))
	importAccess := previewAccess
	importAccess.Description = "A service, maker or checker imports a staged batch in their active office."
	resolveAccess := previewAccess
	resolveAccess.Roles = []string{string(auth.RoleMaker), string(auth.RoleChecker)}
	resolveAccess.SeparationOfDuty = true
	resolveAccess.Description = "A maker or checker in the batch office who did not upload it resolves an open cluster."
	reconcileAccess := previewAccess
	reconcileAccess.Description = "A service, maker or checker reconciles a staged batch in their active office."
	mux.Handle("/api/v1/migrations/reconcile", batchHandler(svc.Reconcile), httproute.POST(reconcileAccess))
	mux.Handle("/api/v1/migrations/import", batchHandler(svc.Import), httproute.POST(importAccess))
	mux.Handle("/api/v1/migrations/resolve", batchHandler(svc.Resolve), httproute.POST(resolveAccess))
	screenAccess := previewAccess
	screenAccess.Description = "A service, maker or checker screens a batch in their active office, admitting rows with complete evidence and quarantining the rest as dormant, unverified records."
	mux.Handle(pathScreen, h.handleScreen, httproute.POST(screenAccess))
	releaseAccess := previewAccess
	releaseAccess.Description = "A service, maker or checker in an active office rechecks a quarantined record's corrected evidence and duplicate checks and releases it only when both pass."
	mux.Handle(pathRelease, batchHandler(svc.release), httproute.POST(releaseAccess))
	operatorAccess := previewAccess
	operatorAccess.Description = "A service, maker or checker in an active office screens a vendor or importer batch for unregistered operators and records ranked leads."
	mux.Handle(pathScreenOperators, batchHandler(svc.screenOperatorBatch), httproute.POST(operatorAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h handler) handlePreview(w http.ResponseWriter, r *http.Request) {
	rawBatchHandler(func(ctx context.Context, actor auth.Principal, requestID, format string, data []byte) (PreviewResult, error) {
		return h.svc.preview(ctx, actor, requestID, format, data, r.URL.Query().Get("source"))
	})(w, r)
}

func (h handler) handleScreen(w http.ResponseWriter, r *http.Request) {
	rawBatchHandler(h.svc.Screen)(w, r)
}

// rawBatchHandler serves a POST whose body is a JSON or CSV migration batch
// chosen by Content-Type.
func rawBatchHandler[O any](run func(context.Context, auth.Principal, string, string, []byte) (O, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, r, http.MethodPost)
			return
		}
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			writeError(w, r, domain.ErrUnauthorized)
			return
		}
		format, err := previewFormat(r.Header.Get("Content-Type"))
		if err != nil {
			writeError(w, r, err)
			return
		}
		data, err := readPreviewBody(r)
		if err != nil {
			writeError(w, r, err)
			return
		}
		result, err := run(r.Context(), principal, api.RequestID(r.Context()), format, data)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func previewFormat(contentType string) (string, error) {
	if strings.TrimSpace(contentType) == "" {
		return "", domain.ErrBadRequest
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", domain.ErrBadRequest
	}
	switch strings.ToLower(mediaType) {
	case "application/json":
		return FormatJSON, nil
	case "text/csv", "application/csv":
		return FormatCSV, nil
	default:
		return "", domain.ErrBadRequest
	}
}

func readPreviewBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, api.ErrBadJSON
	}
	r.Body = http.MaxBytesReader(nil, r.Body, api.MaxRequestBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, api.ErrBodyTooLarge
		}
		return nil, err
	}
	return data, nil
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

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	status := api.Status(err)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(status),
		Status:   status,
		Detail:   safeDetail(status),
		Instance: api.RequestID(r.Context()),
	})
}

func safeDetail(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid request body"
	case http.StatusUnauthorized:
		return "authentication required"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusRequestEntityTooLarge:
		return "request body too large"
	default:
		return "request failed"
	}
}

func batchHandler[I, O any](run func(context.Context, auth.Principal, string, I) (O, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, r, http.MethodPost)
			return
		}
		actor, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			writeError(w, r, domain.ErrUnauthorized)
			return
		}
		var input I
		if err := api.DecodeJSON(r, &input); err != nil {
			writeError(w, r, err)
			return
		}
		out, err := run(r.Context(), actor, api.RequestID(r.Context()), input)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}
