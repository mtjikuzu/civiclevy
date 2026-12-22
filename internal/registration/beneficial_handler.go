package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (h handler) handleEffectiveOwnership(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	if !principal.HasAnyRole(auth.RoleChecker, auth.RoleAuditor, auth.RoleFinancialIntelligence) {
		writeError(w, r, domain.ErrForbidden)
		return
	}
	ownership, err := h.svc.EffectiveOwnershipAsOf(r.Context(), principal,
		api.RequestID(r.Context()), r.PathValue("tin"), membershipDate(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, ownership)
}
