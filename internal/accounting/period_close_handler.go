package accounting

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// PeriodClosesPath submits a month directly for independent approval.
const PeriodClosesPath = PeriodPath + "/closes"

func (s *Requests) mountCloseRoutes(mux *httproute.Mux) error {
	_, err := RegisterRequestKind(s, RequestKind[periodClose]{
		Name: periodCloseKind, Permission: closePeriod, Validate: s.validateClose,
		Submit: s.beginClose, Release: s.releaseClose, Post: s.completeClose,
	})
	if err != nil {
		return err
	}
	s.mountClose(mux, PeriodClosesPath, s.submitCloseHTTP, "Accounting supervisors submit ended months for independent approval in their office.")
	return s.mountYearCloses(mux)
}

func (s *Requests) mountClose(mux *httproute.Mux, path string, handle http.HandlerFunc, description string) {
	submit := idempotency.New(s.store).WithReplayRefresh(s.replayMakerRequest(closePeriod)).Handler(handle)
	mux.Handle(path, s.protect(http.MethodPost, "", submit), httproute.POST(httproute.Access{
		Roles: s.pack.Permissions[closePeriod], Ownership: makerScope, Office: staffScope, RequiresPrincipal: true,
		Description: description,
	}))
}

func (s *Requests) submitCloseHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Revision int `json:"revision"`
	}
	if err := api.DecodeJSON(r, &body); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if body.Revision < 1 {
		invalidRequestNumber(w, r, "/revision")
		return
	}
	ctx := r.Context()
	actor, _ := auth.PrincipalFrom(ctx)
	result, err := s.submitClose(ctx, actor, api.RequestID(ctx), periodCloseKind, periodClose{Period: r.PathValue("period"), Revision: body.Revision})
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}
