package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// Refund verification API paths.
const (
	RefundVerificationPath         = "/api/v1/refund-verifications/{verification}"
	RefundVerificationDecisionPath = RefundVerificationPath + "/decision"
)

var verificationAccess = httproute.Access{
	Roles: []string{RoleRefundOfficer}, Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
	Description: "A refund officer may read the credit verification.",
}

func (s refundClaims) verificationRoutes(mux *httproute.Mux) {
	access := verificationAccess
	if s.pack != nil {
		access.Roles = s.pack.Permissions[PermissionMakeRefundDecision]
	}
	mux.Handle(RefundVerificationPath, s.guard(http.MethodGet, access, s.verification), httproute.GET(access))
	access.SeparationOfDuty = true
	access.Description = "One refund officer records the outcome and another approves it."
	mux.Handle(RefundVerificationDecisionPath, s.guard(http.MethodPost, access, s.verification), httproute.POST(access))
}

func (s refundClaims) verification(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	read := r.Method == http.MethodGet
	ref := r.PathValue("verification")
	fail := func(w http.ResponseWriter, err error) {
		event := refundEvent(r.Context(), actor)
		event.TargetKind, event.Target = verificationKind, ref
		writePayoutError(w, r, s.refuseEvent(r.Context(), event, read, err))
	}
	if !s.officer(actor) {
		fail(w, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", verificationAccess.Description))
		return
	}
	idempotency.New(s.db).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req *verificationDecision
		if !read {
			req = &verificationDecision{}
			if err := api.DecodeJSON(r, req); err != nil {
				api.WriteErrorProblem(w, r, err)
				return
			}
		}
		result, err := s.review(r.Context(), actor, ref, req)
		if err != nil {
			fail(w, err)
			return
		}
		writePayoutJSON(w, http.StatusOK, result)
	})).ServeHTTP(w, r)
}
