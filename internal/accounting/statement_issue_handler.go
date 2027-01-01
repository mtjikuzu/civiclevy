package accounting

import (
	"encoding/json"
	"errors"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/publiclimit"
)

// Statement issue routes.
const (
	StatementIssuesPath       = "/api/v1/statement-issues"
	StatementIssuePath        = StatementIssuesPath + "/{issue}"
	StatementVerificationPath = StatementIssuePath + "/verification"
)

const statementIssueAccessDescription = "The owner, an agent with read_account for every tax type today, an officer with read_account in every account's office, or a service principal issuing for a registration."

type statementIssueHandler struct {
	issuer StatementIssuer
	window publiclimit.Window
}

// NewStatementIssueHandler exposes statement issue creation and reading.
func NewStatementIssueHandler(st *Store, pack *countrypack.Pack, c clock.Clock, lookup ScopeLookup, office OfficeLookup, signer StatementSigner) http.Handler {
	h := statementIssueHandler{issuer: NewStatementIssuer(st, pack, c, lookup, office, signer)}
	var roles []string
	if pack != nil {
		roles = append(roles, pack.Permissions[readAccount]...)
	}
	roles = append(roles, string(auth.RoleApplicant), string(auth.RoleService))
	access := httproute.Access{
		Roles: roles, Ownership: "owner_or_staff_scoped", Office: staffScope, RequiresPrincipal: true,
		Description: statementIssueAccessDescription,
	}
	mux := httproute.NewMux()
	var create http.Handler = http.HandlerFunc(h.create)
	if st != nil {
		create = idempotency.New(st).Handler(create)
	}
	mux.Handle(StatementIssuesPath, create.ServeHTTP, httproute.POST(access))
	mux.Handle(StatementIssuePath, h.read, httproute.GET(access))
	mux.Handle(StatementVerificationPath, h.verify, httproute.GET(httproute.Access{
		Ownership: noRouteScope, Office: noRouteScope,
		Description: "Anonymous statement verification under the public lookup limits.",
	}))
	return mux
}

func allowStatementMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != method {
		writeMethodNotAllowed(w, r, method)
		return false
	}
	return true
}

func (h *statementIssueHandler) create(w http.ResponseWriter, r *http.Request) {
	if !allowStatementMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok || actor.ID == "" {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	var req StatementIssueRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	result, err := h.issuer.Issue(r.Context(), actor, api.RequestID(r.Context()), req)
	if err != nil {
		writeStatementIssueError(w, r, err)
		return
	}
	w.Header().Set("Location", StatementIssuesPath+"/"+result.IssueReference)
	writeStatementIssueJSON(w, r, result)
}

func (h *statementIssueHandler) read(w http.ResponseWriter, r *http.Request) {
	if !allowStatementMethod(w, r, http.MethodGet) {
		return
	}
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok || actor.ID == "" {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	result, err := h.issuer.Read(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("issue"))
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if acceptsStatementPDF(r.Header.Get("Accept")) {
		w.Header().Set("Vary", "Accept")
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", `attachment; filename="statement-`+result.IssueReference+`.pdf"`)
		_, _ = w.Write(result.Document)
		return
	}
	writeStatementIssueJSON(w, r, result)
}

func writeStatementIssueJSON(w http.ResponseWriter, r *http.Request, result any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(result); err != nil {
		api.WriteErrorProblem(w, r, err)
	}
}

func writeStatementIssueError(w http.ResponseWriter, r *http.Request, err error) {
	if issues, ok := errors.AsType[requestIssues](err); ok {
		api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity,
			Instance: api.RequestID(r.Context()), Errors: issues})
		return
	}
	var input *statementInputError
	if errors.As(err, &input) {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusUnprocessableEntity),
			Status: http.StatusUnprocessableEntity, Instance: api.RequestID(r.Context()),
			Detail: api.SafeDetail(http.StatusUnprocessableEntity),
			Errors: []api.FieldError{{Pointer: input.pointer, Reason: input.reason, Detail: input.detail}},
		})
		return
	}
	api.WriteErrorProblem(w, r, err)
}

func acceptsStatementPDF(header string) bool {
	for _, value := range strings.Split(header, ",") {
		mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(value))
		if err != nil || mediaType != "application/pdf" {
			continue
		}
		if q, ok := params["q"]; ok {
			quality, err := strconv.ParseFloat(q, 64)
			if err != nil || quality <= 0 {
				continue
			}
		}
		return true
	}
	return false
}

func (h *statementIssueHandler) verify(w http.ResponseWriter, r *http.Request) {
	if !allowStatementMethod(w, r, http.MethodGet) {
		return
	}
	s := h.issuer
	if s.store == nil || s.clock == nil || s.pack == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if retry := h.window.Admit(host, s.clock.Now(), s.pack.PublicLookup); retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int((retry+time.Second-1)/time.Second)))
		api.WriteProblem(w, r, api.Problem{Status: http.StatusTooManyRequests, Instance: api.RequestID(r.Context())})
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeStatementIssueJSON(w, r, StatementVerification{})
		return
	}
	view, err := s.verify(r.Context(), r.PathValue("issue"), query["document_sha256"])
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	writeStatementIssueJSON(w, r, view)
}
