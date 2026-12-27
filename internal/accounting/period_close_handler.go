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

func (s *Requests) mountPeriodCloses(mux *httproute.Mux) error {
	_, err := RegisterRequestKind(s, RequestKind[periodClose]{
		Name: periodCloseKind, Permission: closePeriod, Validate: s.validateClose,
		Submit: s.beginClose, Release: s.releaseClose, Post: s.completeClose,
	})
	if err != nil {
		return err
	}
	submit := idempotency.New(s.store).WithReplayRefresh(s.replayMakerRequest(closePeriod)).Handler(http.HandlerFunc(s.submitCloseHTTP))
	mux.Handle(PeriodClosesPath, s.protect(http.MethodPost, "", submit), httproute.POST(httproute.Access{
		Roles: s.pack.Permissions[closePeriod], Ownership: makerScope, Office: staffScope, RequiresPrincipal: true,
		Description: "Accounting supervisors submit ended months for independent approval in their office.",
	}))
	return nil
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
	result, err := s.submitClose(ctx, actor, api.RequestID(ctx), periodClose{Period: r.PathValue("period"), Revision: body.Revision})
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}
