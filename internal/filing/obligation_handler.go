package filing

import (
	"net/http"
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Obligation list and single read paths served by filing.NewObligationHandler.
const (
	ObligationsPath             = "/api/v1/obligations/{obligation}"
	TaxpayerObligationsPath     = "/api/v1/taxpayers/{tin}/obligations"
	RegistrationObligationsPath = "/api/v1/registrations/{registration_reference}/obligations"
)

const (
	reasonObligationInvalidFormat = "invalid_format"
	reasonObligationUnknownCode   = "unknown_code"
)

var obligationReadAccess = httproute.Access{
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

type obligationHandler struct {
	reader *ObligationReader
}

// NewObligationHandler serves Filing's obligation lists and single obligation
// reads over the Filing schema store.
func NewObligationHandler(st ObligationQueryer, pack *countrypack.Pack, c clock.Clock) http.Handler {
	h := obligationHandler{reader: NewObligationReader(st, pack, c)}
	mux := httproute.NewMux()
	mux.Handle(TaxpayerObligationsPath, h.handleListByTaxpayer, httproute.GET(obligationReadAccess))
	mux.Handle(RegistrationObligationsPath, h.handleListByRegistration, httproute.GET(obligationReadAccess))
	mux.Handle(ObligationsPath, h.handleItem, httproute.GET(obligationReadAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h obligationHandler) handleListByTaxpayer(w http.ResponseWriter, r *http.Request) {
	if !requireGet(w, r) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	filter, ok := parseObligationFilter(w, h.reader.pack, r)
	if !ok {
		return
	}
	page, err := h.reader.ListByTaxpayer(r.Context(), actor, r.PathValue("tin"), filter)
	writeObligationResult(w, r, http.StatusOK, page, err)
}

func (h obligationHandler) handleListByRegistration(w http.ResponseWriter, r *http.Request) {
	if !requireGet(w, r) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	filter, ok := parseObligationFilter(w, h.reader.pack, r)
	if !ok {
		return
	}
	page, err := h.reader.ListByRegistration(r.Context(), actor,
		r.PathValue("registration_reference"), filter)
	writeObligationResult(w, r, http.StatusOK, page, err)
}

func (h obligationHandler) handleItem(w http.ResponseWriter, r *http.Request) {
	if !requireGet(w, r) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.reader.Get(r.Context(), actor, r.PathValue("obligation"))
	writeObligationResult(w, r, http.StatusOK, view, err)
}

func obligationPrincipal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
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

func writeObligationResult(w http.ResponseWriter, r *http.Request, success int, body any, err error) {
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	writeJSON(w, success, body)
}

func parseObligationFilter(w http.ResponseWriter, pack *countrypack.Pack, r *http.Request) (ObligationFilter, bool) {
	query := r.URL.Query()
	filter := ObligationFilter{
		State:     query.Get("state"),
		TaxType:   query.Get("tax_type"),
		DueBefore: query.Get("due_before"),
		DueAfter:  query.Get("due_after"),
	}
	issues := validateObligationFilter(pack, query, &filter)
	if len(issues) > 0 {
		writeObligationValidation(w, r, issues)
		return filter, false
	}
	return filter, true
}

type obligationFilterValidator struct {
	pack   *countrypack.Pack
	query  map[string][]string
	filter *ObligationFilter
	issues []api.FieldError
}

func validateObligationFilter(pack *countrypack.Pack, query map[string][]string,
	filter *ObligationFilter,
) []api.FieldError {
	v := obligationFilterValidator{pack: pack, query: query, filter: filter}
	v.checkChoices()
	v.checkDates()
	v.checkPaging()
	return v.issues
}

func (v *obligationFilterValidator) add(pointer, reason, detail string) {
	v.issues = append(v.issues, api.FieldError{Pointer: pointer, Reason: reason, Detail: detail})
}

func (v *obligationFilterValidator) queryValue(key string) string {
	if values := v.query[key]; len(values) > 0 {
		return values[0]
	}
	return ""
}

func (v *obligationFilterValidator) checkChoices() {
	if v.filter.State != "" && !knownObligationState(v.filter.State) {
		v.add("/state", reasonObligationUnknownCode, "must be a known obligation state")
	}
	if v.filter.TaxType == "" || v.pack == nil {
		return
	}
	if _, found := v.pack.TaxDefinition(v.filter.TaxType); !found {
		v.add("/tax_type", reasonObligationUnknownCode, "must be a configured tax type")
	}
}

func (v *obligationFilterValidator) checkDates() {
	for _, bound := range []struct{ pointer, value string }{
		{"/due_before", v.filter.DueBefore},
		{"/due_after", v.filter.DueAfter},
	} {
		if bound.value == "" {
			continue
		}
		if _, err := parseStatutoryDay(bound.value); err != nil {
			v.add(bound.pointer, reasonObligationInvalidFormat, "must be a date in YYYY-MM-DD form")
		}
	}
}

func (v *obligationFilterValidator) checkPaging() {
	if raw := v.queryValue("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			v.add("/limit", reasonObligationInvalidFormat, "must be a positive integer")
		} else {
			v.filter.Limit = limit
		}
	}
	if raw := v.queryValue("cursor"); raw != "" {
		cursor, err := DecodeObligationCursor(raw)
		if err != nil {
			v.add("/cursor", reasonObligationInvalidFormat, "invalid cursor")
		} else {
			v.filter.Cursor = &cursor
		}
	}
}

func knownObligationState(state string) bool {
	switch state {
	case obligationStateScheduled, obligationStateOpen, obligationStateOverdue,
		obligationStateEscalated, obligationStateFiled, obligationStateCancelled,
		obligationStateWaived:
		return true
	default:
		return false
	}
}

func writeObligationValidation(w http.ResponseWriter, r *http.Request, issues []api.FieldError) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusUnprocessableEntity),
		Status:   http.StatusUnprocessableEntity,
		Detail:   validationFailedDetail,
		Instance: api.RequestID(r.Context()),
		Errors:   issues,
	})
}

func (h obligationHandler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   api.SafeDetail(http.StatusNotFound),
		Instance: api.RequestID(r.Context()),
	})
}
