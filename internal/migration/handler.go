package migration

import (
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
	pathPreview = "/api/v1/migrations/preview"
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
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h handler) handlePreview(w http.ResponseWriter, r *http.Request) {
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
	result, err := h.svc.Preview(r.Context(), principal, api.RequestID(r.Context()), format, data)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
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
