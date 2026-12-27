package accounting

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// CreditReallocationsPath creates or replaces a credit reallocation draft.
const CreditReallocationsPath = "/api/v1/taxpayer-accounts/{account}/credit-reallocations" //nolint:gosec // route name, not a credential

func (s *Requests) creditReallocationHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		creditReallocationForm
		Reference string `json:"request_reference"`
		Revision  int    `json:"revision"`
	}
	if err := api.DecodeJSON(r, &body); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if (body.Reference == "" && body.Revision != 0) || (body.Reference != "" && body.Revision < 1) {
		invalidRequestNumber(w, r, "/revision")
		return
	}
	actor, _ := auth.PrincipalFrom(r.Context())
	c := routeChange(r, actor, creditReallocationKind)
	c.reference, c.revision = body.Reference, body.Revision
	payload := creditReallocation{Account: c.account, creditReallocationForm: body.creditReallocationForm}
	_, minor, err := domain.ParseMoneyInput(body.Amount, s.pack.FractionalDigits)
	if err != nil || minor <= 0 {
		minor = 0
	}
	result, err := s.reallocations.save(r.Context(), c, Draft[creditReallocation]{AmountMinor: minor, Payload: payload})
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}
