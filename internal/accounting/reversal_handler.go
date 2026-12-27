package accounting

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

// ReversalsPath saves a maker's draft to reverse one entry of a journal.
const ReversalsPath = "/api/v1/journals/{journal_reference}/reversals"

func (s *Requests) reversalHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BusinessReference string `json:"business_reference"`
		Reference         string `json:"request_reference"`
		Revision          int    `json:"revision"`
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
	c := routeChange(r, actor, reversalKind)
	c.reference, c.revision = body.Reference, body.Revision
	payload := reversal{Journal: c.journal, Business: body.BusinessReference}
	result, err := s.reversals.save(r.Context(), c, Draft[reversal]{Payload: payload})
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}
