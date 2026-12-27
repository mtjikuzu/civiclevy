// Package server assembles the CivicLevy HTTP surface: liveness, readiness,
// request-id propagation, principal attachment and safe RFC 9457 errors.
package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// ReadinessChecker reports whether the service is ready to serve traffic.
type ReadinessChecker interface {
	Ready(ctx context.Context) error
}

// ReadinessFunc adapts a function to ReadinessChecker.
type ReadinessFunc func(ctx context.Context) error

// Ready implements ReadinessChecker.
func (f ReadinessFunc) Ready(ctx context.Context) error {
	return f(ctx)
}

// ReadinessReporter optionally adds fields to a successful readiness answer.
type ReadinessReporter interface {
	ReadinessDetails(context.Context) (map[string]string, error)
}

// Server handles HTTP requests.
type Server struct {
	clock        clock.Clock
	ready        ReadinessChecker
	logger       *slog.Logger
	routes       []route
	publicRoutes []route
	root         http.Handler
	statusList   http.Handler
	verification http.Handler
}

// route is an additional business route mounted behind authentication.
type route struct {
	pattern string
	handler http.Handler
}

// Option configures a Server during assembly.
type Option func(*Server)

// WithStatusList exposes the signed public credential revocation list.
func WithStatusList(handler http.Handler) Option {
	return func(s *Server) { s.statusList = handler }
}

// WithVerification exposes the public certificate check by serial.
func WithVerification(handler http.Handler) Option {
	return func(s *Server) { s.verification = handler }
}

// WithPublicRoute mounts a catalogued operation without principal resolution.
func WithPublicRoute(pattern string, handler http.Handler) Option {
	return func(s *Server) { s.publicRoutes = append(s.publicRoutes, route{pattern: pattern, handler: handler}) }
}

// WithRoute mounts handler at pattern on the authenticated business mux.
func WithRoute(pattern string, handler http.Handler) Option {
	return func(s *Server) {
		s.routes = append(s.routes, route{pattern: pattern, handler: handler})
	}
}

const (
	statusKey = "status"
	timeKey   = "time"
)

// requestIDHeader carries the request correlation id into and out of the
// service.
const requestIDHeader = "X-Request-Id"

// New builds the HTTP handler. Public probes and issuer resources stay
// unauthenticated; every other route resolves a principal through resolver
// and carries a request id in its context and logs.
func New(c clock.Clock, ready ReadinessChecker, logger *slog.Logger, resolver auth.Resolver, opts ...Option) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{clock: c, ready: ready, logger: logger}
	for _, opt := range opts {
		opt(s)
	}

	business := http.NewServeMux()
	for _, r := range s.routes {
		business.Handle(r.pattern, r.handler)
	}
	business.HandleFunc("/", s.handleNotFound)

	protected := principalLogger(business)
	protected = auth.Middleware(resolver)(protected)
	protected = requestID(logger)(protected)

	root := http.NewServeMux()
	root.HandleFunc("/healthz", s.handleHealthz)
	root.HandleFunc("/readyz", s.handleReadyz)
	if s.statusList != nil {
		root.Handle("/credentials/status", s.statusList)
	}
	if s.verification != nil {
		root.Handle("/v/{serial}", s.verification)
	}
	for _, r := range s.publicRoutes {
		root.Handle(r.pattern, requestID(logger)(r.handler))
	}
	root.Handle("/", protected)

	s.root = recoverer(logger)(root)
	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.root.ServeHTTP(w, r)
}

// Inventory returns the deduplicated business route inventory collected from
// the mounted handlers, sorted by path and method.
func (s *Server) Inventory() []httproute.Route {
	seen := make(map[string]struct{})
	out := make([]httproute.Route, 0)
	for _, mounted := range slices.Concat(s.routes, s.publicRoutes) {
		for _, route := range httproute.CatalogFrom(mounted.handler) {
			key := route.Method + " " + route.Path
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, route)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path == out[j].Path {
			return out[i].Method < out[j].Method
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r, "GET, HEAD")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		statusKey: "ok",
		timeKey:   s.clock.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r, "GET, HEAD")
		return
	}
	err := s.ready.Ready(r.Context())
	var details map[string]string
	if reporter, ok := s.ready.(ReadinessReporter); ok && err == nil {
		details, err = reporter.ReadinessDetails(r.Context())
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "readiness check failed", slog.Any("error", err))
		api.WriteProblem(w, r, api.Problem{
			Type:   api.TypeBlank,
			Title:  http.StatusText(http.StatusServiceUnavailable),
			Status: http.StatusServiceUnavailable,
			Detail: "service is not ready",
		})
		return
	}
	body := map[string]string{
		statusKey: "ready",
	}
	for key, value := range details {
		body[key] = value
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   "not found",
		Instance: api.RequestID(r.Context()),
	})
}

func (s *Server) methodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusMethodNotAllowed),
		Status:   http.StatusMethodNotAllowed,
		Detail:   "method not allowed",
		Instance: api.RequestID(r.Context()),
	})
}

// requestID accepts a safe incoming X-Request-Id or generates one, echoes it,
// and attaches the request id to the context and slog logger.
func requestID(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get(requestIDHeader)
			if !safeRequestID(id) {
				id = newRequestID()
			}
			w.Header().Set(requestIDHeader, id)

			ctx := api.WithRequestID(r.Context(), id)
			l := logger.With(slog.String("request_id", id))
			ctx = api.WithLogger(ctx, l)

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// principalLogger attaches the resolved principal's actor and office to the
// request-scoped logger. It runs inside auth so the principal is present.
func principalLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := auth.PrincipalFrom(r.Context()); ok {
			l := api.LoggerFrom(r.Context()).With(
				slog.String("actor", p.ID.String()),
				slog.String("office", string(p.Office)),
			)
			r = r.WithContext(api.WithLogger(r.Context(), l))
		}
		next.ServeHTTP(w, r)
	})
}

func safeRequestID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9':
		case c == '-' || c == '_' || c == '.':
		default:
			return false
		}
	}
	return true
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "req-fallback"
	}
	return hex.EncodeToString(b[:])
}

// recoverer converts any handler panic into a safe JSON 500 problem.
func recoverer(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			defer func(ctx context.Context) {
				if rec := recover(); rec != nil {
					logger.ErrorContext(ctx, "recovered panic while serving request",
						slog.String("method", r.Method),
						slog.String("path", r.URL.Path),
						slog.Any("panic", rec))
					api.WriteProblem(w, r, api.Problem{
						Type:     api.TypeBlank,
						Title:    http.StatusText(http.StatusInternalServerError),
						Status:   http.StatusInternalServerError,
						Detail:   "internal server error",
						Instance: api.RequestID(ctx),
					})
				}
			}(ctx)
			next.ServeHTTP(w, r)
		})
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
