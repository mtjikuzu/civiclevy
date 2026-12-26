package accounting

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

// WaiversPath creates or replaces a waiver draft for one liability.
const WaiversPath = "/api/v1/liabilities/{liability}/waivers"

func (s *Requests) waiverHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		waiverForm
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
	c := routeChange(r, actor, waiverKind)
	c.reference, c.revision = body.Reference, body.Revision
	result, err := s.waivers.save(r.Context(), c, Draft[waiver]{Payload: waiver{Liability: c.liability, waiverForm: body.waiverForm}})
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}
