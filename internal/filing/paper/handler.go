package paper

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	accessNone        = "none"
	accessStaffScope  = "staff_scope"
	validationFailed  = "validation failed"
	reasonKeyRequired = "idempotency_key_required"
)

var paperReceiptAccess = httproute.Access{
	Roles:             []string{RoleIntakeOfficer},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "An intake officer whose active office and segment cover the registration may record a counter receipt. A caller without the intake_officer role receives 403 role_missing; an out-of-scope office or segment receives 403 office_scope.",
}

var paperDocumentReadAccess = httproute.Access{
	Roles: []string{
		string(auth.RoleAuditor), RoleCaptureOfficer, string(auth.RoleChecker),
		string(auth.RoleCommissioner), RoleIntakeOfficer, string(auth.RoleMaker),
		string(auth.RoleService), string(auth.RoleSupervisor),
	},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  true,
	RequiresPrincipal: true,
	Description:       "A capture officer, intake officer or in-scope staff in the document's office and segment may read it. During blind capture the first officer cannot open the second pass. A caller without an allowed role receives 403 role_missing. An out-of-scope office or segment receives 403 office_scope.",
}

var captureAttemptAccess = httproute.Access{
	Roles:             []string{RoleCaptureOfficer, RoleIntakeOfficer},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  true,
	RequiresPrincipal: true,
	Description:       "A capture officer in the document's office and segment may open or save a capture pass; an intake officer may do so only for a front-capture document. The officer who keyed the first pass cannot key the second and receives 403 separation_of_duties; a caller without a permitted role receives 403 role_missing; an out-of-scope office or segment receives 403 office_scope. A missing document receives 404; a completed document or exhausted passes answers 409 capture_already_complete; a document not in an allocated batch answers 409 capture_not_allocated; a concurrent pass answers 409 capture_pass_taken.",
}

var paperStaffRoles = []string{
	string(auth.RoleAuditor), RoleCaptureOfficer, RoleCaptureSupervisor,
	string(auth.RoleChecker), string(auth.RoleCommissioner), RoleDispatchOfficer,
	RoleIntakeOfficer, string(auth.RoleMaker), string(auth.RoleService),
	string(auth.RoleSupervisor),
}

var filingReceiptPrintAccess = httproute.Access{
	Roles:             paperStaffRoles,
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "An officer or in-scope staff in the document's office and segment may print or reprint a fact-of-filing receipt. A caller without an allowed role receives 403 role_missing; an out-of-scope office or segment receives 403 office_scope.",
}

var prepopulatedCreateAccess = httproute.Access{
	Roles:             paperStaffRoles,
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "An officer or in-scope staff in the obligation's office and segment may create a pre-populated return. A caller without an allowed role receives 403 role_missing; an out-of-scope office or segment receives 403 office_scope.",
}

var prepopulatedPrintAccess = httproute.Access{
	Roles:             paperStaffRoles,
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "An officer or in-scope staff in the pre-populated return's office and segment may print or reprint it. A caller without an allowed role receives 403 role_missing; an out-of-scope office or segment receives 403 office_scope.",
}

var barcodeDecodingAccess = httproute.Access{
	Roles:             []string{RoleIntakeOfficer},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "An intake officer whose active office and segment cover the barcode's registration may decode it. A caller without the intake_officer role receives 403 role_missing; an out-of-scope office or segment receives 403 office_scope.",
}

type handler struct {
	service *Service
}

// NewHandler serves counter receipts and paper document reads over the
// Filing schema store.
func NewHandler(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	opts ...ServiceOption,
) http.Handler {
	h := handler{service: NewService(st, pack, c, opts...)}
	mux := httproute.NewMux()
	idempotent := idempotency.New(st)
	receipts := idempotent.Handler(http.HandlerFunc(h.handleCreate))
	createPrepopulated := idempotent.Handler(http.HandlerFunc(h.handleCreatePrepopulated))
	printPrepopulated := idempotent.Handler(http.HandlerFunc(h.handlePrintPrepopulated))
	assembleBatches := idempotent.Handler(http.HandlerFunc(h.handleAssembleBatches))
	confirmBatch := idempotent.Handler(http.HandlerFunc(h.handleConfirmBatch))
	dispatchBatch := idempotent.Handler(http.HandlerFunc(h.handleDispatchBatch))
	receiptBatch := idempotent.Handler(http.HandlerFunc(h.handleReceiptBatch))
	discardDocument := idempotent.Handler(http.HandlerFunc(h.handleDiscardDocument))
	rejectAllocation := idempotent.Handler(http.HandlerFunc(h.handleAllocationRejection))
	mux.Handle(PaperReceiptsPath, receipts.ServeHTTP, httproute.POST(paperReceiptAccess))
	mux.Handle(PaperDocumentsPath, h.handleRead, httproute.GET(paperDocumentReadAccess))
	mux.Handle(CaptureAttemptsPath, h.handleCaptureAttempt,
		httproute.POST(captureAttemptAccess))
	mux.Handle(CaptureDiscrepanciesPath, h.handleDiscrepancies, httproute.GET(discrepancyAccess))
	resolve := idempotent.Handler(http.HandlerFunc(h.handleResolution))
	mux.Handle(CaptureResolutionPath, resolve.ServeHTTP, httproute.POST(discrepancyAccess))
	mux.Handle(PaperDocumentDiscardPath, discardDocument.ServeHTTP,
		httproute.POST(paperDocumentDiscardAccess))
	mux.Handle(PaperBatchesPath, assembleBatches.ServeHTTP, httproute.POST(paperBatchAssemblyAccess))
	mux.Handle(PaperBatchPath, h.handleGetBatch, httproute.GET(paperBatchReadAccess))
	mux.Handle(PaperBatchConfirmationPath, confirmBatch.ServeHTTP,
		httproute.POST(paperBatchConfirmationAccess))
	mux.Handle(PaperBatchDispatchPath, dispatchBatch.ServeHTTP,
		httproute.POST(paperBatchDispatchAccess))
	mux.Handle(PaperBatchReceiptPath, receiptBatch.ServeHTTP,
		httproute.POST(paperBatchReceiptAccess))
	mux.Handle(PaperBatchAllocationRejectionsPath, rejectAllocation.ServeHTTP,
		httproute.POST(paperBatchAllocationRejectionAccess))
	mux.Handle(FilingReceiptPrintsPath, h.handlePrint, httproute.POST(filingReceiptPrintAccess))
	mux.Handle(IntakeCorrectionsPath, h.handleIntakeCorrection, httproute.POST(intakeCorrectionAccess))
	mux.Handle(PrepopulatedReturnsForObligationPath, createPrepopulated.ServeHTTP,
		httproute.POST(prepopulatedCreateAccess))
	mux.Handle(PrepopulatedReturnPrintsPath, printPrepopulated.ServeHTTP,
		httproute.POST(prepopulatedPrintAccess))
	mux.Handle(BarcodeDecodingPath, http.HandlerFunc(h.handleDecodeBarcode),
		httproute.POST(barcodeDecodingAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h handler) handleCreate(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	if r.Header.Get(idempotency.HeaderKey) == "" {
		writeKeyRequired(w, r)
		return
	}
	var in ReceiptInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.service.CreateReceipt(r.Context(), actor, in)
	writePaperResult(w, r, http.StatusCreated, view, err)
}

func (h handler) handleRead(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.service.GetDocument(r.Context(), actor, r.PathValue("document"))
	writePaperResult(w, r, http.StatusOK, view, err)
}

func (h handler) handleCaptureAttempt(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	documentRef := r.PathValue("document")
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		view, err := h.service.OpenCaptureAttempt(r.Context(), actor, documentRef)
		writePaperResult(w, r, http.StatusOK, view, err)
		return
	}
	var in CaptureAttemptInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if in.Fields == nil && in.Schedules == nil {
		view, err := h.service.OpenCaptureAttempt(r.Context(), actor, documentRef)
		writePaperResult(w, r, http.StatusOK, view, err)
		return
	}
	view, err := h.service.RecordCaptureAttempt(r.Context(), actor, documentRef, in)
	writePaperResult(w, r, http.StatusOK, view, err)
}

func (h handler) handlePrint(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.service.PrintReceipt(r.Context(), actor, r.PathValue("reference"))
	writePaperResult(w, r, http.StatusOK, view, err)
}

func (h handler) handleCreatePrepopulated(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	if !allowEmptyObjectBody(w, r) {
		return
	}
	view, err := h.service.CreatePrepopulated(r.Context(), actor, r.PathValue("obligation"))
	writePaperResult(w, r, http.StatusCreated, view, err)
}

func (h handler) handlePrintPrepopulated(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.service.PrintPrepopulated(r.Context(), actor, r.PathValue("id"))
	writePaperResult(w, r, http.StatusOK, view, err)
}

func (h handler) handleDecodeBarcode(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	var in BarcodeDecodingInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.service.DecodeBarcode(r.Context(), actor, in)
	writePaperResult(w, r, http.StatusOK, view, err)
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

func paperPrincipal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnauthorized),
			Status:   http.StatusUnauthorized,
			Detail:   api.SafeDetail(http.StatusUnauthorized),
			Instance: api.RequestID(r.Context()),
		})
		return auth.Principal{}, false
	}
	return actor, true
}

func requirePaperMethod(w http.ResponseWriter, r *http.Request, allow string,
	methods ...string,
) bool {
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

func writeKeyRequired(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusBadRequest),
		Status:   http.StatusBadRequest,
		Detail:   api.SafeDetail(http.StatusBadRequest),
		Instance: api.RequestID(r.Context()),
		Errors: []api.FieldError{{
			Pointer: "/idempotency_key",
			Reason:  reasonKeyRequired,
			Detail:  "Idempotency-Key header is required",
		}},
	})
}

func writePaperResult(w http.ResponseWriter, r *http.Request, status int, body any, err error) {
	if err == nil {
		writeJSON(w, status, body)
		return
	}
	var validation *ValidationError
	if errors.As(err, &validation) {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnprocessableEntity),
			Status:   http.StatusUnprocessableEntity,
			Detail:   validationFailed,
			Instance: api.RequestID(r.Context()),
			Errors:   validation.Issues,
		})
		return
	}
	api.WriteErrorProblem(w, r, err)
}

func (h handler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   api.SafeDetail(http.StatusNotFound),
		Instance: api.RequestID(r.Context()),
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
