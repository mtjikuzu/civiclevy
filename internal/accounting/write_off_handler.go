package accounting

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

// WriteOffsPath creates or replaces a write-off draft for one liability.
const WriteOffsPath = "/api/v1/liabilities/{liability}/write-offs"

func (s *Requests) writeOffHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		writeOffForm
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
	c := routeChange(r, actor, writeOffKind)
	c.reference, c.revision = body.Reference, body.Revision
	result, err := s.writeOffs.save(r.Context(), c, Draft[writeOff]{Payload: writeOff{Liability: c.liability, writeOffForm: body.writeOffForm}})
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}
