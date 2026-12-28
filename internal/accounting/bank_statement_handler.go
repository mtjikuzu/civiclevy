package accounting

import (
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/accounting/bankfile"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Bank statement routes for treasury officers.
const (
	BankStatementsPath    = "/api/v1/bank-statements"
	BankStatementPath     = BankStatementsPath + "/{statement}"
	bankUploadOverhead    = 64 << 10
	bankAccountFieldBytes = 128
)

type bankStatementHandler struct {
	statements bankStatements
}

// NewBankStatementHandler exposes CSV and camt.052, camt.053 and camt.054 bank
// file intake and lookup.
func NewBankStatementHandler(st *Store, pack *countrypack.Pack, c clock.Clock) http.Handler {
	if c == nil {
		c = clock.RealClock{}
	}
	h := bankStatementHandler{statements: bankStatements{store: st, pack: pack, writer: audit.NewWriter(c), clock: c}}
	var roles []string
	if pack != nil {
		roles = pack.Permissions[reconcileBank]
	}
	access := httproute.Access{
		Roles: roles, Ownership: noRouteScope, Office: assignedOffice, RequiresPrincipal: true,
		Description: "Treasury officers with reconcile_bank permission and an assigned office can load and read bank statements.",
	}
	mux := httproute.NewMux()
	mux.Handle(BankStatementsPath, h.serveCollection, httproute.POST(access))
	mux.Handle(BankStatementPath, h.serveItem, httproute.GET(access))
	lines := bankLineHandler{store: st, pack: pack}
	matchAccess := httproute.Access{
		Roles: roles, Ownership: noRouteScope, Office: assignedOffice, RequiresPrincipal: true,
		Description: bankLineMatchDescription,
	}
	mux.Handle(BankStatementLineMatchPath, lines.serveMatch, httproute.POST(matchAccess), httproute.DELETE(matchAccess))
	explanationAccess := httproute.Access{
		Roles: roles, Ownership: noRouteScope, Office: assignedOffice, RequiresPrincipal: true,
		Description: bankLineExplanationDescription,
	}
	mux.Handle(BankStatementLineExplanationPath, lines.serveExplanation, httproute.POST(explanationAccess))
	return mux
}

func (h bankStatementHandler) serveCollection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok || actor.ID == "" {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	if h.statements.store == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	if err := h.authorize(actor); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	upload, err := readBankStatementUpload(w, r)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	bankAccount, issues := upload.validate()
	if issues != nil {
		writeRequestResult(w, r, nil, issues)
		return
	}
	result, err := h.statements.load(r.Context(), string(actor.ID), bankAccount, upload.content)
	writeRequestResult(w, r, result, err)
}

func (h bankStatementHandler) serveItem(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok || actor.ID == "" {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	if h.statements.store == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	if err := h.authorize(actor); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	result, err := h.statements.read(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("statement"))
	writeRequestResult(w, r, result, err)
}

func (h bankStatementHandler) authorize(actor auth.Principal) error {
	if h.statements.pack == nil || !hasAccountRole(actor, h.statements.pack.Permissions[reconcileBank]) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "An accounting treasury role is required.")
	}
	if actor.Office == "" || !actor.OfficeScoped(actor.Office) {
		return domain.NewForbidden(domain.ReasonOfficeScope, "/office", "an assigned office is required")
	}
	return nil
}

func writeMethodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: api.RequestID(r.Context())})
}

type bankStatementUpload struct {
	bankAccount string
	content     []byte
	hasAccount  bool
	hasFile     bool
}

func (u bankStatementUpload) validate() (string, requestIssues) {
	bankAccount := strings.TrimSpace(u.bankAccount)
	if !u.hasAccount || bankAccount == "" {
		return "", requestIssues{{
			Pointer: "/bank_account", Reason: string(domain.CodeInvalid),
			Detail: "Supply a bank account code from the pack.",
		}}
	}
	if !u.hasFile {
		return "", requestIssues{{
			Pointer: "/file", Reason: bankfile.ReasonFileMalformed,
			Detail: "Supply a CSV or camt.052, camt.053 or camt.054 bank file named file.",
		}}
	}
	return bankAccount, nil
}

func readBankStatementUpload(w http.ResponseWriter, r *http.Request) (bankStatementUpload, error) {
	var upload bankStatementUpload
	r.Body = http.MaxBytesReader(w, r.Body, int64(api.MaxRequestBytes)+bankUploadOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		return upload, domain.ErrBadRequest
	}
	for {
		part, nextErr := reader.NextPart()
		if errors.Is(nextErr, io.EOF) {
			return upload, nil
		}
		if nextErr != nil {
			return upload, bankUploadReadError(nextErr)
		}
		err := readBankStatementPart(part, &upload)
		_ = part.Close()
		if err != nil {
			return upload, err
		}
	}
}

func readBankStatementPart(part *multipart.Part, upload *bankStatementUpload) error {
	switch part.FormName() {
	case "bank_account":
		data, err := io.ReadAll(io.LimitReader(part, bankAccountFieldBytes))
		if err != nil {
			return bankUploadReadError(err)
		}
		if !upload.hasAccount {
			upload.bankAccount, upload.hasAccount = string(data), true
		}
	case "file":
		data, err := io.ReadAll(io.LimitReader(part, int64(api.MaxRequestBytes)+1))
		if err != nil {
			return bankUploadReadError(err)
		}
		if len(data) > api.MaxRequestBytes {
			return api.ErrBodyTooLarge
		}
		if !upload.hasFile {
			upload.content, upload.hasFile = data, true
		}
	}
	return nil
}

func bankUploadReadError(err error) error {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return api.ErrBodyTooLarge
	}
	return domain.ErrBadRequest
}
