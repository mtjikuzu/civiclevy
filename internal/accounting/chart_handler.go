package accounting

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const noRouteScope = "none"

// Chart routes expose only the pack-defined ledger accounts.
const (
	LedgerAccountsPath = "/api/v1/ledger-accounts"
	LedgerAccountPath  = LedgerAccountsPath + "/{code}"
)

// NewChartHandler serves the chart for officers with account read permission.
func NewChartHandler(st *Store, pack *countrypack.Pack, writer *audit.Writer) http.Handler {
	reader := chartReader{store: st, roles: pack.Permissions[readAccount], writer: writer}
	access := httproute.GET(httproute.Access{
		Roles: reader.roles, Ownership: noRouteScope, Office: "assigned", RequiresPrincipal: true,
		Description: "Officers with read_account permission and an assigned office can read the shared chart.",
	})
	mux := httproute.NewMux()
	mux.Handle(LedgerAccountsPath, reader.serve, access)
	mux.Handle(LedgerAccountPath, reader.serve, access)
	return mux
}

func (s chartReader) serve(w http.ResponseWriter, r *http.Request) {
	id := api.RequestID(r.Context())
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: id})
		return
	}
	actor, _ := auth.PrincipalFrom(r.Context())
	code := r.PathValue("code")
	params := r.URL.Query()
	result, err := s.read(r.Context(), chartRequest{
		actor: actor, requestID: id, code: code, query: params.Get("q"), search: code == "" && params.Has("q"),
	})
	switch {
	case errors.Is(err, errShortQuery):
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusUnprocessableEntity, Instance: id, Detail: api.SafeDetail(http.StatusUnprocessableEntity),
			Errors: []api.FieldError{{Pointer: "/q", Reason: errShortQuery.Error(), Detail: "enter at least two characters"}},
		})
	case err != nil:
		api.WriteErrorProblem(w, r, err)
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	}
}
