package accounting

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

// PenaltiesPath accepts a liability reference or the account itself.
const PenaltiesPath = "/api/v1/liabilities/{liability}/penalties"

func (s *Requests) penaltyHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		penaltyForm
		Reference string `json:"request_reference"`
		Revision  int    `json:"revision"`
	}
	if err := api.DecodeJSON(r, &body); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if body.Revision < 0 || (body.Reference == "") != (body.Revision == 0) {
		invalidRequestNumber(w, r, "/revision")
		return
	}
	actor, _ := auth.PrincipalFrom(r.Context())
	c := routeChange(r, actor, penaltyKind)
	c.reference, c.revision = body.Reference, body.Revision
	minor, _ := s.pack.MoneyMinor(body.Amount) // Incomplete drafts are validated at submission.
	result, err := s.penalties.save(r.Context(), c, Draft[penaltyImposition]{AmountMinor: minor, Payload: penaltyImposition{penaltyForm: body.penaltyForm}})
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}
