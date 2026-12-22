package registration

import (
	"net/http"
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

func (h handler) noticeRoutes(mux *httproute.Mux) {
	const path = "/api/v1/owner-notices"
	operator := httproute.Access{Roles: []string{accessRoleSupervisor}, Ownership: accessOwnershipStaffSameOffice, Office: accessOfficeOwn, RequiresPrincipal: true, Description: "Supervisors can inspect and retry notices in their active office."}
	service := httproute.Access{Roles: []string{accessRoleService}, Ownership: accessNone, Office: accessNone, RequiresPrincipal: true, Description: "Only a service principal can report simulated delivery outcomes."}
	mux.Handle(path, h.noticeList, httproute.GET(operator))
	mux.Handle(path+"/{id}/retry", h.noticeRetry, httproute.POST(operator))
	mux.Handle(path+"/{id}/callback", h.noticeCallback, httproute.POST(service))
}

func (h handler) noticeList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	rows, err := h.svc.listNotices(r.Context(), actor, api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, rows)
}

func (h handler) noticeRetry(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[struct {
		Revision int `json:"expected_revision"`
	}](w, r)
	if ok {
		h.noticeWrite(w, r, noticeCommand{actor: actor, source: noticeRetry, revision: req.Revision})
	}
}

func (h handler) noticeCallback(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[struct {
		State   string `json:"state"`
		Attempt int32  `json:"attempt"`
	}](w, r)
	if ok {
		h.noticeWrite(w, r, noticeCommand{actor: actor, source: noticeCallback, state: req.State, attempt: req.Attempt})
	}
}

func (h handler) noticeWrite(w http.ResponseWriter, r *http.Request, c noticeCommand) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		c.id = id
	}
	c.requestID = api.RequestID(r.Context())
	row, err := h.svc.changeNotice(r.Context(), c)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, row)
}
