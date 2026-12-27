package accounting

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

// WriteOffsPath creates or replaces a write-off draft for one liability.
const WriteOffsPath = "/api/v1/liabilities/{liability}/write-offs"

// ReinstatementsPath creates or replaces a draft for one recorded write-off.
const ReinstatementsPath = "/api/v1/write-offs/{write_off}/reinstatements"

type writeOffRevision struct {
	Reference string `json:"request_reference"`
	Revision  int    `json:"revision"`
}

func (s *Requests) writeOffHTTP(w http.ResponseWriter, r *http.Request, kind string) {
	var body struct {
		writeOffRevision
		writeOffForm
	}
	// Only a new write-off can name a tier. A reinstatement takes it from
	// the original decision, along with the exact amount and liability.
	var input any = &body
	drafts := s.writeOffs
	if kind == reinstatementKind {
		input, drafts = &body.writeOffRevision, s.reinstatements
	}
	if err := api.DecodeJSON(r, input); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if body.Revision < 0 || (body.Reference == "") != (body.Revision == 0) {
		invalidRequestNumber(w, r, "/revision")
		return
	}
	actor, _ := auth.PrincipalFrom(r.Context())
	c := routeChange(r, actor, kind)
	c.reference, c.revision = body.Reference, body.Revision
	payload := writeOff{Liability: c.liability, Reference: c.writeOff, writeOffForm: body.writeOffForm}
	result, err := drafts.save(r.Context(), c, Draft[writeOff]{Payload: payload})
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}
