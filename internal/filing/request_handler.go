package filing

import (
	"context"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Shared Filing request paths served by filing.NewRequestHandler.
const (
	ExtensionRequestsPath              = "/api/v1/obligations/{obligation}/extension-requests"
	FilingRequestsPath                 = "/api/v1/filing-requests/{request}"
	FilingRequestDecisionPath          = "/api/v1/filing-requests/{request}/decision"
	FilingRequestWithdrawalPath        = "/api/v1/filing-requests/{request}/withdrawal"
	FilingWorkPath                     = "/api/v1/filing-work"
	CancellationRequestsPath           = "/api/v1/returns/{return}/cancellation-requests"
	ReattributionRequestsPath          = "/api/v1/returns/{return}/reattribution-requests"
	RevisionRequestsPath               = "/api/v1/returns/{return}/revision-requests"
	WaiverRequestsPath                 = "/api/v1/obligations/{obligation}/waiver-requests"
	ElectronicFilingWaiverRequestsPath = "/api/v1/electronic-filing-waiver-requests"
	filingRequestsLocationPrefix       = "/api/v1/filing-requests/"
	filingRequestAccessOwnerMode       = "owner"
	requestAccessOwnerOrStaff          = "owner_or_staff_scoped"
)

var requestAccess = httproute.Access{
	Roles:             []string{string(auth.RoleApplicant)},
	Ownership:         filingRequestAccessOwnerMode,
	Office:            accessNoneValue,
	RequiresPrincipal: true,
	Description:       "The taxpayer applicant owner of the obligation or the principal who proposed the filing request. Another applicant receives 404; a caller without the applicant role receives 403 role_missing.",
}

var requestReadAccess = httproute.Access{
	Roles: []string{
		string(auth.RoleApplicant), string(auth.RoleMaker), string(auth.RoleChecker),
		string(auth.RoleAuditor), string(auth.RoleSupervisor),
		string(auth.RoleCommissioner), string(auth.RoleService),
	},
	Ownership:         requestAccessOwnerOrStaff,
	Office:            accessStaffScopeValue,
	RequiresPrincipal: true,
	Description:       "The taxpayer applicant owner who proposed the filing request, or staff in the subject registration's office and segment. Another applicant receives 404; an out-of-scope officer receives 404; a caller without an allowed role receives 403 role_missing; an unassigned staff office receives 403 office_scope.",
}

var extensionRequestAccess = httproute.Access{
	Roles: []string{
		string(auth.RoleApplicant), string(auth.RoleMaker), string(auth.RoleChecker),
		string(auth.RoleAuditor), string(auth.RoleSupervisor),
		string(auth.RoleCommissioner), string(auth.RoleService),
	},
	Ownership:         filingRequestAccessOwnerMode,
	Office:            accessStaffScopeValue,
	RequiresPrincipal: true,
	Description:       "The taxpayer applicant owner, or an agent whose mandate covers request_extension for the obligation's tax type and today, proposes an extension; an officer in the obligation's office and segment proposes an extension override beyond the pack limit. Another applicant without a mandate receives 404; an existing mandate missing the action or tax type receives 403 mandate_scope_missing; a caller without an allowed role receives 403 role_missing; an out-of-scope officer receives 403 office_scope.",
}

var requestDecisionAccess = httproute.Access{
	Roles: []string{
		string(auth.RoleAuditor), "capture_officer", "capture_supervisor", string(auth.RoleChecker),
		string(auth.RoleCommissioner), string(auth.RoleEnforcementManager),
		string(auth.RoleEnforcementOfficer), "intake_officer", string(auth.RoleMaker),
		string(auth.RoleService), string(auth.RoleSupervisor),
	},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	SeparationOfDuty:  true,
	RequiresPrincipal: true,
	Description:       "An officer whose role satisfies the request's pinned approval chain and whose active office is in the request's office or segment scope. The proposer or a contributor receives 403 separation_of_duties; a caller without the required role receives 403 role_missing; an out-of-scope office receives 403 office_scope.",
}

var returnMakerRequestAccess = httproute.Access{
	Roles:             []string{string(auth.RoleMaker)},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	RequiresPrincipal: true,
	Description:       "A maker whose active office is in the return's office and segment scope. A caller without the maker role receives 403 role_missing; an out-of-scope office receives 403 office_scope.",
}

var filingWorkAccess = httproute.Access{
	Roles: []string{
		string(auth.RoleAuditor), string(auth.RoleChecker),
		string(auth.RoleCommissioner), string(auth.RoleMaker),
		string(auth.RoleService), string(auth.RoleSupervisor),
	},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "An officer with an assigned active office may list proposed filing requests in their office and segment. A caller without an officer role receives 403 role_missing. Each item says whether the caller may decide it.",
}

var waiverRequestAccess = httproute.Access{
	Roles:             []string{string(auth.RoleMaker)},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	RequiresPrincipal: true,
	Description:       "A maker whose active office is in the obligation's office and segment scope. A caller without the maker role receives 403 role_missing; an out-of-scope office receives 403 office_scope.",
}

var electronicFilingWaiverRequestAccess = httproute.Access{
	Roles:             []string{string(auth.RoleMaker)},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	RequiresPrincipal: true,
	Description:       "A maker whose active office is in the obligation's office and segment scope proposes a one-time electronic filing waiver for the taxpayer, return type and period. A caller without the maker role receives 403 role_missing; an out-of-scope office receives 403 office_scope.",
}

type requestHandler struct {
	svc *RequestService
}

// NewRequestHandler serves extension requests and the shared filing-request
// read and withdrawal paths over the Filing schema store.
func NewRequestHandler(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	opts ...RequestServiceOption,
) http.Handler {
	h := requestHandler{svc: NewRequestService(st, pack, c, opts...)}
	mux := httproute.NewMux()
	mux.Handle(ExtensionRequestsPath, h.handleCreateExtension, httproute.POST(extensionRequestAccess))
	mux.Handle(FilingRequestMembersPath, h.handleGroupExtensionMembers, httproute.GET(groupExtensionAccess))
	mux.Handle(FilingRequestsPath, h.handleGet, httproute.GET(requestReadAccess))
	mux.Handle(FilingRequestDecisionPath, h.handleDecision, httproute.POST(requestDecisionAccess))
	mux.Handle(FilingRequestWithdrawalPath, h.handleWithdrawal, httproute.POST(requestAccess))
	mux.Handle(FilingWorkPath, h.handleWork, httproute.GET(filingWorkAccess))
	mux.Handle(CancellationRequestsPath, h.handleCreateCancellation, httproute.POST(returnMakerRequestAccess))
	mux.Handle(ReattributionRequestsPath, h.handleCreateReattribution, httproute.POST(returnMakerRequestAccess))
	mux.Handle(RevisionRequestsPath, h.handleCreateRevision, httproute.POST(returnMakerRequestAccess))
	mux.Handle(GroupExtensionRequestsPath, h.handleCreateGroupExtension, httproute.POST(groupExtensionAccess))
	mux.Handle(WaiverRequestsPath, h.handleCreateWaiver, httproute.POST(waiverRequestAccess))
	mux.Handle(ElectronicFilingWaiverRequestsPath, h.handleCreateElectronicFilingWaiver,
		httproute.POST(electronicFilingWaiverRequestAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h requestHandler) handleCreateExtension(w http.ResponseWriter, r *http.Request) {
	handleRequestCreation(w, r, h.svc.CreateExtensionRequest)
}

func (h requestHandler) handleCreateWaiver(w http.ResponseWriter, r *http.Request) {
	handleRequestCreation(w, r, h.svc.CreateWaiverRequest)
}

func (h requestHandler) handleCreateElectronicFilingWaiver(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	var in ElectronicFilingWaiverRequestInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.CreateElectronicFilingWaiverRequest(r.Context(), actor, in)
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	w.Header().Set("Location", filingRequestsLocationPrefix+view.Reference)
	writeJSON(w, http.StatusCreated, view)
}

func handleRequestCreation[T any](w http.ResponseWriter, r *http.Request,
	create func(context.Context, auth.Principal, string, T) (RequestView, error),
) {
	handleSubjectRequestCreation(w, r, "obligation", create)
}

func handleSubjectRequestCreation[T any](w http.ResponseWriter, r *http.Request,
	pathParam string, create func(context.Context, auth.Principal, string, T) (RequestView, error),
) {
	if !requireRequestMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	var in T
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := create(r.Context(), actor, r.PathValue(pathParam), in)
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	w.Header().Set("Location", filingRequestsLocationPrefix+view.Reference)
	writeJSON(w, http.StatusCreated, view)
}

func (h requestHandler) handleCreateCancellation(w http.ResponseWriter, r *http.Request) {
	handleSubjectRequestCreation(w, r, "return", h.svc.CreateCancellationRequest)
}

func (h requestHandler) handleCreateReattribution(w http.ResponseWriter, r *http.Request) {
	handleSubjectRequestCreation(w, r, "return", h.svc.CreateReattributionRequest)
}

func (h requestHandler) handleCreateRevision(w http.ResponseWriter, r *http.Request) {
	handleSubjectRequestCreation(w, r, "return", h.svc.CreateOfficerRevisionRequest)
}

func (h requestHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodGet) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.svc.GetRequest(r.Context(), actor, r.PathValue("request"))
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h requestHandler) handleDecision(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	if err := requireVoteActor(actor); err != nil {
		writeRequestError(w, r, err)
		return
	}
	var in RequestDecisionInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.DecideRequest(r.Context(), actor, r.PathValue("request"), in)
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h requestHandler) handleWork(w http.ResponseWriter, r *http.Request) {
	if !requireGet(w, r) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	items, err := h.svc.ListWork(r.Context(), actor, r.URL.Query().Get("kind"))
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (h requestHandler) handleWithdrawal(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	var in RequestWithdrawalInput
	if r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
		if err := api.DecodeJSON(r, &in); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
	}
	view, err := h.svc.WithdrawRequest(r.Context(), actor,
		r.PathValue("request"), in)
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func requestPrincipal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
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

func requireRequestMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusMethodNotAllowed),
		Status:   http.StatusMethodNotAllowed,
		Detail:   api.SafeDetail(http.StatusMethodNotAllowed),
		Instance: api.RequestID(r.Context()),
	})
	return false
}

func writeRequestError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *RequestValidationError
	if errors.As(err, &validation) {
		issues := make([]api.FieldError, 0, len(validation.Issues))
		for _, issue := range validation.Issues {
			issues = append(issues, api.FieldError{
				Pointer: issue.Pointer, Reason: issue.Reason, Detail: issue.Detail,
			})
		}
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnprocessableEntity),
			Status:   http.StatusUnprocessableEntity,
			Detail:   validationFailedDetail,
			Instance: api.RequestID(r.Context()),
			Errors:   issues,
		})
		return
	}
	api.WriteErrorProblem(w, r, err)
}

func (h requestHandler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   api.SafeDetail(http.StatusNotFound),
		Instance: api.RequestID(r.Context()),
	})
}
