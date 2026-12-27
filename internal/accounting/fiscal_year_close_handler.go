package accounting

import (
	"net/http"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Fiscal year routes identify the year by its ending year.
const (
	FiscalYearPath       = "/api/v1/fiscal-years/{year}"
	FiscalYearClosesPath = FiscalYearPath + "/closes"
)

func (s *Requests) mountYearCloses(mux *httproute.Mux) error {
	_, err := RegisterRequestKind(s, RequestKind[yearClose]{
		Name: yearCloseKind, Permission: closePeriod, Validate: s.validateYear, Submit: s.beginYear,
		Post: s.movements.postClosing, Release: refuseYearCompletion,
	})
	if err != nil {
		return err
	}
	s.mountClose(mux, FiscalYearClosesPath, s.yearCloseHTTP, "Accounting supervisors start and advance their fiscal year close in their office.")
	return nil
}

func (s *Requests) yearCloseHTTP(w http.ResponseWriter, r *http.Request) {
	var command yearStage
	if err := api.DecodeJSON(r, &command); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	year, err := time.Parse("2006", r.PathValue("year"))
	if err != nil || year.Year() < 1 {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	switch command.Stage {
	case preCloseStage:
		if command.Revision != 0 {
			api.WriteErrorProblem(w, r, revisionConflict())
			return
		}
	case adjustingStage, adjustedStage:
		if command.Revision < 1 {
			invalidRequestNumber(w, r, "/revision")
			return
		}
	default:
		writeRequestResult(w, r, nil, requestIssues{{Pointer: "/stage", Reason: string(domain.CodeInvalid), Detail: "Choose pre_close, adjusting or adjusted."}})
		return
	}
	ctx := r.Context()
	actor, _ := auth.PrincipalFrom(ctx)
	result, err := s.changeYear(ctx, actor, api.RequestID(ctx), year.Year(), command)
	writeRequestResult(w, r, result, err)
}
