package paper

import (
	"context"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

var paperBatchAssemblyAccess = httproute.Access{
	Roles:             []string{RoleDispatchOfficer},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "A dispatch officer whose active office is assigned and in scope may assemble paper batches for that office. A caller without the dispatch_officer role receives 403 role_missing; an unassigned office or a requested office outside the caller's active office receives 403 office_scope.",
}

var paperBatchReadAccess = httproute.Access{
	Roles:             paperStaffRoles,
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "An officer or in-scope staff in the paper batch's office may read it with its documents. A caller without an allowed role receives 403 role_missing; an unassigned or out-of-scope office receives 403 office_scope; a missing batch receives 404.",
}

var paperBatchConfirmationAccess = httproute.Access{
	Roles:             []string{RoleDispatchOfficer},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "A dispatch officer whose active office matches the paper batch office may confirm its contents. A caller without the dispatch_officer role receives 403 role_missing; an unassigned or out-of-scope office receives 403 office_scope; a missing batch receives 404; a batch not in created answers 409 invalid_state.",
}

var paperBatchDispatchAccess = httproute.Access{
	Roles:             []string{RoleDispatchOfficer},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "A dispatch officer whose active office matches the paper batch office may record its dispatch with a physical count equal to the system count. A caller without the dispatch_officer role receives 403 role_missing; an unassigned or out-of-scope office receives 403 office_scope; a missing batch receives 404; a batch not in prepared answers 409 invalid_state; an absent count answers 422 count_required; a count that differs from the system count answers 409 count_mismatch.",
}

var paperBatchReceiptAccess = httproute.Access{
	Roles:             []string{RoleDispatchOfficer},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  true,
	RequiresPrincipal: true,
	Description:       "A dispatch officer whose active office matches the paper batch office may record its receipt with a physical count equal to the system count, or lower when missing_documents names the absent documents. The officer who dispatched the batch receives 403 separation_of_duties. A caller without the dispatch_officer role receives 403 role_missing; an unassigned or out-of-scope office receives 403 office_scope; a missing batch receives 404; a batch not in sent answers 409 invalid_state; an absent count answers 422 count_required; a count above the system count or a lower count without missing documents answers 409 count_mismatch; missing_documents that do not reconcile the shortfall answer 422 mismatch.",
}

var paperBatchAllocationRejectionAccess = httproute.Access{
	Roles:             []string{RoleCaptureOfficer},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "The capture officer holding the allocation rejects the paper batch with a reason, moving it to pending_reallocation and writing a permanent exclusion row for that officer and batch. A caller without the capture_officer role receives 403 role_missing; an unassigned or out-of-scope office receives 403 office_scope; a missing batch receives 404; a batch not in allocated or held by another officer answers 409 invalid_state; a missing reason answers 422 reason_required and a reason above 500 characters answers 422 too_long.",
}

func (h handler) handleAssembleBatches(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	in, ok := decodeBatchAssemblyInput(w, r)
	if !ok {
		return
	}
	view, err := h.service.Assemble(r.Context(), actor, in)
	writePaperResult(w, r, http.StatusCreated, view, err)
}

func decodeBatchAssemblyInput(w http.ResponseWriter, r *http.Request) (BatchAssemblyInput, bool) {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return BatchAssemblyInput{}, true
	}
	var in BatchAssemblyInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return BatchAssemblyInput{}, false
	}
	return in, true
}

func (h handler) handleGetBatch(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.service.GetBatch(r.Context(), actor, r.PathValue("batch"))
	writePaperResult(w, r, http.StatusOK, view, err)
}

func (h handler) handleConfirmBatch(w http.ResponseWriter, r *http.Request) {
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
	view, err := h.service.PrepareBatch(r.Context(), actor, r.PathValue("batch"))
	writePaperResult(w, r, http.StatusOK, view, err)
}

func (h handler) handleDispatchBatch(w http.ResponseWriter, r *http.Request) {
	handleBatchMove(w, r, decodeBatchMoveInput[BatchCountInput], h.service.DispatchBatch)
}

func (h handler) handleReceiptBatch(w http.ResponseWriter, r *http.Request) {
	handleBatchMove(w, r, decodeBatchMoveInput[BatchReceiptInput], h.service.ReceiptBatch)
}

func (h handler) handleAllocationRejection(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	in, ok := decodeAllocationRejectionInput(w, r)
	if !ok {
		return
	}
	view, err := h.service.RejectAllocation(r.Context(), actor, r.PathValue("batch"), in)
	writePaperResult(w, r, http.StatusOK, view, err)
}

func decodeAllocationRejectionInput(w http.ResponseWriter, r *http.Request) (AllocationRejectionInput, bool) {
	var in AllocationRejectionInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return AllocationRejectionInput{}, false
	}
	return in, true
}

func handleBatchMove[T any](w http.ResponseWriter, r *http.Request,
	decode func(http.ResponseWriter, *http.Request) (T, bool),
	move func(context.Context, auth.Principal, string, T) (BatchView, error),
) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	in, ok := decode(w, r)
	if !ok {
		return
	}
	view, err := move(r.Context(), actor, r.PathValue("batch"), in)
	writePaperResult(w, r, http.StatusOK, view, err)
}

func decodeBatchMoveInput[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	var in T
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return in, true
	}
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return in, false
	}
	return in, true
}
