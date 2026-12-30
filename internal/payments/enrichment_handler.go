package payments

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

var enrichmentAnswerAccess = httproute.Access{
	Roles:             []string{string(auth.RoleService)},
	Ownership:         accessNone,
	Office:            accessNone,
	RequiresPrincipal: true,
	Description:       "Only a service principal reports the enrichment provider's answer to a request.",
}

func (s refundClaims) enrichmentAnswerRoutes(mux *httproute.Mux) {
	mux.Handle(EnrichmentAnswersPath, s.guardEnrichmentAnswer(s.answerEnrichmentHTTP),
		httproute.POST(enrichmentAnswerAccess))
}

func (s refundClaims) guardEnrichmentAnswer(next refundEndpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(refundCacheControl, refundCacheControlNoStore)
		actor, _ := auth.PrincipalFrom(r.Context())
		switch {
		case r.Method != http.MethodPost:
			w.Header().Set("Allow", http.MethodPost)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		case actor.ID == "":
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		case s.db == nil || s.pack == nil || s.clock == nil || s.writer == nil:
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		default:
			if err := s.requireEnrichmentService(actor); err != nil {
				api.WriteErrorProblem(w, r, s.refuseEnrichment(r.Context(), actor,
					r.PathValue("request"), err))
				return
			}
			next(w, r, actor)
		}
	}
}

func (s refundClaims) answerEnrichmentHTTP(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	var req EnrichmentAnswerRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	reference := r.PathValue("request")
	result, err := s.answerEnrichment(r.Context(), actor, reference, req)
	if err != nil {
		writePayoutError(w, r, s.refuseEnrichment(r.Context(), actor, reference, err))
		return
	}
	writePayoutJSON(w, http.StatusOK, result)
}

func (s refundClaims) refuseEnrichment(ctx context.Context, actor auth.Principal,
	reference string, cause error,
) error {
	event := refundEvent(ctx, actor)
	event.TargetKind, event.Target = enrichmentRequestKind, reference
	reason, err := refusalReason(cause)
	if err != nil {
		return cause
	}
	event.Reason = reason
	if err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.writer.RecordActionFailed(ctx, tx, event)
	}); err != nil {
		return err
	}
	return cause
}
