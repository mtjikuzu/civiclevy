package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleProgrammeSubmit(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := decodeAction[programmeSubmission](w, r)
	if ok {
		h.runProgramme(w, r, programmeCommand{actor: actor, submit: &p})
	}
}

func (h handler) handleProgrammeReview(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := decodeAction[programmeReview](w, r)
	if ok {
		h.runProgramme(w, r, programmeCommand{actor: actor, review: &p})
	}
}

func (h handler) handleProgrammeApproval(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := decodeAction[accreditationDecision](w, r)
	if ok {
		h.runProgramme(w, r, programmeCommand{actor: actor, approve: &p})
	}
}

func (h handler) runProgramme(w http.ResponseWriter, r *http.Request, c programmeCommand) {
	c.requestID = api.RequestID(r.Context())
	c.reference = r.PathValue("reference")
	a, err := h.svc.decideProgramme(r.Context(), c)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, a)
}

func (h handler) handleProgrammeQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	out, err := h.svc.programmeQueue(r.Context(), actor, api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, out)
}
