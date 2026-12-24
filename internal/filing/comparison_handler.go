package filing

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// DerivationComparisonsPath lists where Filing and registry instructions
// disagree.
const DerivationComparisonsPath = "/api/v1/filing-derivation-comparisons"

const (
	accessNoneValue       = "none"
	accessStaffScopeValue = "staff_scope"
)

var comparisonAccess = httproute.Access{
	Roles:             []string{"auditor", "checker", "commissioner", "maker", "supervisor"},
	Ownership:         accessNoneValue,
	Office:            accessNoneValue,
	RequiresPrincipal: true,
	Description:       "Officers with an assigned active office (maker, checker, supervisor, commissioner or auditor) may list derivation comparisons; no office or ownership match runs in the handler.",
}

type comparisonQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type comparisonHandler struct {
	store comparisonQueryer
}

// NewComparisonHandler serves recorded instruction comparisons to officers.
func NewComparisonHandler(st comparisonQueryer) http.Handler {
	h := comparisonHandler{store: st}
	mux := httproute.NewMux()
	mux.Handle(DerivationComparisonsPath, h.handleList, httproute.GET(comparisonAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h comparisonHandler) handleList(w http.ResponseWriter, r *http.Request) {
	if !requireGet(w, r) {
		return
	}
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeComparisonProblem(w, r, http.StatusUnauthorized)
		return
	}
	if !comparisonOfficer(principal) {
		writeComparisonProblem(w, r, http.StatusForbidden)
		return
	}
	result, kind, ok := comparisonQuery(w, r)
	if !ok {
		return
	}
	comparisons, err := h.list(r.Context(), result, kind)
	if err != nil {
		writeComparisonProblem(w, r, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, comparisons)
}

func comparisonOfficer(principal auth.Principal) bool {
	return principal.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleSupervisor, auth.RoleCommissioner, auth.RoleAuditor)
}

func comparisonQuery(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	query := r.URL.Query()
	result := query.Get("result")
	if result != "" && result != ComparisonAgree && result != ComparisonDiffer {
		writeComparisonValidation(w, r, "/result", "result must be agree or differ")
		return "", "", false
	}
	kind := query.Get("kind")
	if kind != "" && !knownInstructionKind(kind) {
		writeComparisonValidation(w, r, "/kind", "kind is not a known Filing instruction")
		return "", "", false
	}
	return result, kind, true
}

func writeComparisonValidation(w http.ResponseWriter, r *http.Request, pointer, detail string) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusUnprocessableEntity),
		Status:   http.StatusUnprocessableEntity,
		Detail:   api.SafeDetail(http.StatusUnprocessableEntity),
		Instance: api.RequestID(r.Context()),
		Errors: []api.FieldError{{
			Pointer: pointer,
			Reason:  "not_a_choice",
			Detail:  detail,
		}},
	})
}

func writeComparisonProblem(w http.ResponseWriter, r *http.Request, status int) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(status),
		Status:   status,
		Detail:   api.SafeDetail(status),
		Instance: api.RequestID(r.Context()),
	})
}

func (h comparisonHandler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	writeComparisonProblem(w, r, http.StatusNotFound)
}

func (h comparisonHandler) list(ctx context.Context, result, kind string) ([]DerivationComparison, error) {
	if h.store == nil {
		return nil, pgx.ErrNoRows
	}
	rows, err := h.store.Query(ctx,
		`SELECT instruction_kind, instruction_reference, registration_reference,
		        instruction_periods, derived_periods, result, recorded_at
		 FROM filing.derivation_comparison
		 WHERE ($1 = '' OR result = $1) AND ($2 = '' OR instruction_kind = $2)
		 ORDER BY recorded_at DESC, id DESC`, result, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	comparisons := make([]DerivationComparison, 0)
	for rows.Next() {
		comparison, scanErr := scanDerivationComparison(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		comparisons = append(comparisons, comparison)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return comparisons, nil
}

func scanDerivationComparison(row pgx.Row) (DerivationComparison, error) {
	var comparison DerivationComparison
	var instructionJSON, derivedJSON []byte
	var recordedAt time.Time
	if err := row.Scan(&comparison.Kind, &comparison.Reference,
		&comparison.RegistrationReference, &instructionJSON, &derivedJSON,
		&comparison.Result, &recordedAt); err != nil {
		return DerivationComparison{}, err
	}
	if err := json.Unmarshal(instructionJSON, &comparison.InstructionPeriods); err != nil {
		return DerivationComparison{}, err
	}
	if err := json.Unmarshal(derivedJSON, &comparison.DerivedPeriods); err != nil {
		return DerivationComparison{}, err
	}
	comparison.RecordedAt = recordedAt.UTC()
	return comparison, nil
}
