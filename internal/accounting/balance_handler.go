package accounting

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// AccountBalancePath serves the taxpayer's consolidated journal balance.
const AccountBalancePath = "/api/v1/taxpayers/{taxpayer_reference}/account-balance"

func (s accountReader) serveBalance(w http.ResponseWriter, r *http.Request, request AccountRead) {
	cutoff := s.clock.Now()
	if raw := r.URL.Query().Get("recorded_at"); raw != "" {
		var err error
		cutoff, err = time.Parse(time.RFC3339, raw)
		if err != nil || cutoff.IsZero() {
			api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity, Instance: request.RequestID, Detail: api.SafeDetail(http.StatusUnprocessableEntity),
				Errors: []api.FieldError{{Pointer: "/recorded_at", Reason: "invalid_format", Detail: "enter an RFC 3339 instant"}}})
			return
		}
	}
	b, err := s.consolidated(r.Context(), request, cutoff.UTC().Truncate(time.Microsecond))
	if err != nil {
		writeBalanceProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(b)
}

func writeBalanceProblem(w http.ResponseWriter, r *http.Request, err error) {
	reason := ErrBalanceUnavailable.Error()
	switch {
	case errors.Is(err, ErrBalanceIncomplete):
		reason = string(ErrBalanceIncomplete.Code())
	case errors.Is(err, domain.ErrForbidden), errors.Is(err, domain.ErrNotFound):
		api.WriteErrorProblem(w, r, err)
		return
	}
	detail := api.SafeDetail(http.StatusServiceUnavailable)
	api.WriteProblem(w, r, api.Problem{Status: http.StatusServiceUnavailable, Instance: api.RequestID(r.Context()), Detail: detail,
		Errors: []api.FieldError{{Pointer: "/", Reason: reason, Detail: detail}}})
}
