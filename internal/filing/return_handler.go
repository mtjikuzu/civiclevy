package filing

import (
	"encoding/json"
	"errors"
	"mime"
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

// Return draft and submitted version paths served by filing.NewReturnHandler.
const (
	NilReturnPath               = "/api/v1/obligations/{obligation}/nil-return"
	ObligationReturnsPath       = "/api/v1/obligations/{obligation}/returns"
	ReturnPath                  = "/api/v1/returns/{return}"
	ReturnDraftPath             = "/api/v1/returns/{return}/draft"
	ReturnSubmissionPath        = "/api/v1/returns/{return}/submission"
	ReturnAmendmentsPath        = "/api/v1/returns/{return}/amendments"
	ReturnVersionsPath          = "/api/v1/returns/{return}/versions"
	ReturnVersionPath           = "/api/v1/returns/{return}/versions/{n}"
	ReturnAssessmentPath        = "/api/v1/returns/{return}/versions/{n}/assessment"
	ReturnComparisonPath        = "/api/v1/returns/{return}/versions/{n}/comparison"
	ReturnCorrectionsPath       = "/api/v1/returns/{return}/versions/{n}/corrections"
	ReturnReceiptPath           = "/api/v1/returns/{return}/versions/{n}/receipt"
	ReturnVersionWithdrawalPath = "/api/v1/returns/{return}/versions/{n}/withdrawal"
)

var (
	returnWriteAccess = httproute.Access{
		Roles:             []string{string(auth.RoleApplicant)},
		Ownership:         filingRequestAccessOwnerMode,
		Office:            accessNoneValue,
		RequiresPrincipal: true,
		Description:       "The applicant owner of the obligation's registration, or an agent whose mandate covers file_return for its tax type and today, may open a return, start an amendment, fill the draft from a file, save the draft or discard it; another applicant receives 404 and an existing mandate missing the action or tax type receives 403 mandate_scope_missing.",
	}
	returnReadAccess = httproute.Access{
		Roles: []string{
			string(auth.RoleApplicant), string(auth.RoleMaker), string(auth.RoleChecker),
			string(auth.RoleAuditor), string(auth.RoleSupervisor),
			string(auth.RoleCommissioner), string(auth.RoleService),
		},
		Ownership:         "owner_or_staff_scoped",
		Office:            accessStaffScopeValue,
		RequiresPrincipal: true,
		Description:       "The taxpayer applicant owner, an agent whose mandate covers the action and the registration's tax type for today, or staff in the registration's office and segment. Another applicant without a mandate receives 404; an existing mandate missing the action or tax type receives 403 mandate_scope_missing; a caller without an allowed role receives 403 role_missing; an unassigned staff office receives 403 office_scope.",
	}
	returnSubmissionAccess = httproute.Access{
		Roles:             []string{string(auth.RoleApplicant)},
		Ownership:         filingRequestAccessOwnerMode,
		Office:            accessNoneValue,
		RequiresPrincipal: true,
		Description:       "The applicant owner of the obligation's registration, or an agent whose mandate covers file_return for its tax type and today, may submit its return; another applicant receives 404 and an existing mandate missing the action or tax type receives 403 mandate_scope_missing.",
	}
	nilReturnAccess = httproute.Access{
		Roles:             []string{string(auth.RoleApplicant)},
		Ownership:         filingRequestAccessOwnerMode,
		Office:            accessNoneValue,
		RequiresPrincipal: true,
		Description:       "The applicant owner of the obligation's registration, or an agent whose mandate covers file_return for its tax type and today, may file a nil return; another applicant receives 404 and an existing mandate missing the action or tax type receives 403 mandate_scope_missing.",
	}
	returnWithdrawalAccess = httproute.Access{
		Roles:             []string{string(auth.RoleApplicant)},
		Ownership:         filingRequestAccessOwnerMode,
		Office:            accessNoneValue,
		RequiresPrincipal: true,
		Description:       "The applicant owner of the obligation's registration, or an agent whose mandate covers file_return for its tax type and today, may withdraw a version that is not yet assessed; another applicant receives 404 and an existing mandate missing the action or tax type receives 403 mandate_scope_missing.",
	}
)

type returnHandler struct {
	service *ReturnService
}

// NewReturnHandler serves opening, reading, saving and discarding return
// drafts over the Filing schema store.
func NewReturnHandler(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	opts ...ReturnServiceOption,
) http.Handler {
	h := returnHandler{service: NewReturnService(st, pack, c, opts...)}
	mux := httproute.NewMux()
	submission := idempotency.New(st).Handler(http.HandlerFunc(h.handleSubmission))
	nilReturn := idempotency.New(st).Handler(http.HandlerFunc(h.handleNilReturn))
	mux.Handle(ObligationReturnsPath, h.handleOpen, httproute.POST(returnWriteAccess))
	mux.Handle(NilReturnPath, nilReturn.ServeHTTP, httproute.POST(nilReturnAccess))
	mux.Handle(ReturnPath, h.handleRead, httproute.GET(returnReadAccess))
	mux.Handle(ReturnDraftPath, h.handleDraft,
		httproute.PUT(returnWriteAccess), httproute.DELETE(returnWriteAccess))
	mux.Handle(DraftImportPath, h.handleDraftImport, httproute.POST(returnWriteAccess))
	mux.Handle(ScheduleUploadsPath, h.handleScheduleUpload, httproute.POST(returnWriteAccess))
	mux.Handle(ScheduleUploadPath, h.handleScheduleUploadStatus, httproute.GET(returnReadAccess))
	mux.Handle(ReturnValidationPath, h.handleValidation, httproute.POST(returnReadAccess))
	mux.Handle(ReturnSubmissionPath, submission.ServeHTTP, httproute.POST(returnSubmissionAccess))
	mux.Handle(ReturnAmendmentsPath, h.handleAmendments, httproute.POST(returnWriteAccess))
	mux.Handle(ReturnVersionsPath, h.handleVersions, httproute.GET(returnReadAccess))
	mux.Handle(ReturnVersionPath, h.handleVersion, httproute.GET(returnReadAccess))
	mux.Handle(ReturnAssessmentPath, h.handleAssessment, httproute.GET(returnReadAccess))
	mux.Handle(ReturnComparisonPath, h.handleComparison, httproute.GET(returnReadAccess))
	mux.Handle(ReturnCorrectionsPath, h.handleCorrections, httproute.GET(returnReadAccess))
	mux.Handle(ReturnReceiptPath, h.handleReceipt, httproute.GET(returnReadAccess))
	mux.Handle(ReturnVersionWithdrawalPath, h.handleWithdrawal,
		httproute.POST(returnWithdrawalAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h returnHandler) handleOpen(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	if !allowEmptyObjectBody(w, r) {
		return
	}
	view, err := h.service.Open(r.Context(), actor, r.PathValue("obligation"))
	writeReturnResult(w, r, http.StatusCreated, view, err)
}

func (h returnHandler) handleRead(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.service.Get(r.Context(), actor, r.PathValue("return"))
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func (h returnHandler) handleDraft(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, "PUT, DELETE", http.MethodPut, http.MethodDelete) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPut {
		h.saveDraft(w, r, actor)
		return
	}
	if !allowEmptyObjectBody(w, r) {
		return
	}
	view, err := h.service.DeleteDraft(r.Context(), actor, r.PathValue("return"))
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func (h returnHandler) handleValidation(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	if !allowEmptyObjectBody(w, r) {
		return
	}
	result, err := h.service.ValidateDraft(r.Context(), actor, r.PathValue("return"))
	writeReturnResult(w, r, http.StatusOK, result, err)
}

func (h returnHandler) handleSubmission(w http.ResponseWriter, r *http.Request) {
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
	var input ReturnSubmissionInput
	if r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
		if err := api.DecodeJSON(r, &input); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
	}
	view, err := h.service.Submit(r.Context(), actor, r.PathValue("return"), input)
	writeReturnResult(w, r, http.StatusCreated, view, err)
}

func (h returnHandler) handleNilReturn(w http.ResponseWriter, r *http.Request) {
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
	if !allowEmptyObjectBody(w, r) {
		return
	}
	view, err := h.service.FileNilReturn(r.Context(), actor, r.PathValue("obligation"))
	writeReturnResult(w, r, http.StatusCreated, view, err)
}

func (h returnHandler) handleAmendments(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	var input ReturnAmendmentInput
	if r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
		if err := api.DecodeJSON(r, &input); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
	}
	view, err := h.service.StartAmendment(r.Context(), actor, r.PathValue("return"), input)
	writeReturnResult(w, r, http.StatusCreated, view, err)
}

func (h returnHandler) handleVersions(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	versions, err := h.service.ListVersions(r.Context(), actor, r.PathValue("return"))
	writeReturnResult(w, r, http.StatusOK, versions, err)
}

func (h returnHandler) handleVersion(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	version, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || version < 1 {
		h.handleNotFound(w, r)
		return
	}
	view, err := h.service.GetVersion(r.Context(), actor, r.PathValue("return"), version)
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func (h returnHandler) handleAssessment(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	version, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || version < 1 {
		h.handleNotFound(w, r)
		return
	}
	view, err := h.service.GetAssessment(r.Context(), actor, r.PathValue("return"), version)
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func (h returnHandler) handleCorrections(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	version, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || version < 1 {
		h.handleNotFound(w, r)
		return
	}
	items, err := h.service.GetCorrections(r.Context(), actor, r.PathValue("return"), version)
	writeReturnResult(w, r, http.StatusOK, items, err)
}

func (h returnHandler) handleReceipt(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	w.Header().Set("Vary", "Accept")
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	version, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || version < 1 {
		h.handleNotFound(w, r)
		return
	}
	if acceptsPDF(r.Header.Get("Accept")) {
		h.writeReceiptDocument(w, r, actor, version)
		return
	}
	view, err := h.service.GetReceipt(r.Context(), actor, r.PathValue("return"), version)
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func (h returnHandler) writeReceiptDocument(w http.ResponseWriter, r *http.Request,
	actor auth.Principal, version int,
) {
	document, err := h.service.GetReceiptDocument(r.Context(), actor, r.PathValue("return"), version)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="filing-receipt.pdf"`)
	_, _ = w.Write(document) //nolint:gosec // G705: generated PDF from the stored receipt, never request input
}

func acceptsPDF(header string) bool {
	for _, rangeValue := range strings.Split(header, ",") {
		mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(rangeValue))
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

func (h returnHandler) handleComparison(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	version, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || version < 1 {
		h.handleNotFound(w, r)
		return
	}
	with, issue := parseComparisonWith(r)
	if issue != nil {
		writeReturnResult(w, r, http.StatusOK, nil, &ReturnValidationError{
			Issues: []api.FieldError{*issue},
		})
		return
	}
	view, err := h.service.CompareVersions(r.Context(), actor, r.PathValue("return"), version, with)
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func parseComparisonWith(r *http.Request) (int, *api.FieldError) {
	raw := r.URL.Query().Get("with")
	if raw == "" {
		return 0, newFieldIssue(comparisonWithPointer, reasonFieldRequired,
			"with is required")
	}
	version, err := strconv.Atoi(raw)
	if err != nil || version < 1 {
		return 0, newFieldIssue(comparisonWithPointer, reasonComparisonInvalidFormat,
			"with must be a positive version number")
	}
	return version, nil
}

func (h returnHandler) handleWithdrawal(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	version, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || version < 1 {
		h.handleNotFound(w, r)
		return
	}
	view, err := h.service.WithdrawVersion(r.Context(), actor, r.PathValue("return"), version)
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func writeIdempotencyKeyRequired(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusBadRequest),
		Status:   http.StatusBadRequest,
		Detail:   api.SafeDetail(http.StatusBadRequest),
		Instance: api.RequestID(r.Context()),
		Errors: []api.FieldError{{
			Pointer: "/idempotency_key",
			Reason:  "idempotency_key_required",
			Detail:  "Idempotency-Key header is required",
		}},
	})
}

func (h returnHandler) saveDraft(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	var raw map[string]json.RawMessage
	if err := api.DecodeJSON(r, &raw); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	currency := ""
	if h.service != nil && h.service.pack != nil {
		currency = h.service.pack.Currency
	}
	input := parseSaveDraftInput(raw, currency)
	view, err := h.service.SaveDraft(r.Context(), actor, r.PathValue("return"), input)
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func allowEmptyObjectBody(w http.ResponseWriter, r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return true
	}
	var raw map[string]json.RawMessage
	if err := api.DecodeJSON(r, &raw); err != nil {
		api.WriteErrorProblem(w, r, err)
		return false
	}
	return true
}

func requireReturnMethod(w http.ResponseWriter, r *http.Request, allow string, methods ...string) bool {
	for _, method := range methods {
		if r.Method == method {
			return true
		}
	}
	w.Header().Set("Allow", allow)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusMethodNotAllowed),
		Status:   http.StatusMethodNotAllowed,
		Detail:   "method not allowed",
		Instance: api.RequestID(r.Context()),
	})
	return false
}

func writeReturnResult(w http.ResponseWriter, r *http.Request, status int, body any, err error) {
	if err == nil {
		writeJSON(w, status, body)
		return
	}
	var validation *ReturnValidationError
	if errors.As(err, &validation) {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnprocessableEntity),
			Status:   http.StatusUnprocessableEntity,
			Detail:   validationFailedDetail,
			Instance: api.RequestID(r.Context()),
			Errors:   validation.Issues,
		})
		return
	}
	api.WriteErrorProblem(w, r, err)
}

func (h returnHandler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   api.SafeDetail(http.StatusNotFound),
		Instance: api.RequestID(r.Context()),
	})
}
