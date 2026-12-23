package party

import (
	"context"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

// IdentityCheckRequest carries the identity key an applicant or maker has
// entered so far. Organisations leave document_kind empty and give the
// incorporation country as the issuing country.
type IdentityCheckRequest struct {
	Kind           string `json:"kind"`
	IssuingCountry string `json:"issuing_country"`
	DocumentKind   string `json:"document_kind"`
	DocumentNumber string `json:"document_number"`
}

// IdentityCheckResult reports a key that is free or not yet complete. A taken
// key is refused with a conflict that names no holder.
type IdentityCheckResult struct {
	Complete bool   `json:"complete"`
	Warning  string `json:"warning,omitempty"`
}

// CheckIdentityEntry compares an entered identity key with every pending,
// active and archived record in any office (R5a). It is advisory feedback at
// entry: it saves nothing and reserves nothing, and a draft with the same key
// still saves. The binding check runs at submission, where an exact collision
// is reserved against and routed to review.
func (s *Service) CheckIdentityEntry(ctx context.Context, actor auth.Principal, requestID string,
	req IdentityCheckRequest) (IdentityCheckResult, error) {
	if actor.ID == "" || !actor.HasAnyRole(auth.RoleApplicant, auth.RoleMaker) {
		return IdentityCheckResult{}, domain.ErrForbidden
	}
	if strings.TrimSpace(req.Kind) == "" {
		return IdentityCheckResult{}, domain.ErrInvalid
	}
	res, err := s.duplicate.CheckEntry(ctx, duplicate.EntryCommand{
		Subject: duplicate.Subject{
			Kind: req.Kind, Issuer: req.IssuingCountry,
			DocumentKind: req.DocumentKind, Number: req.DocumentNumber,
		},
		Actor:     actor.ID,
		Office:    string(actor.Office),
		RequestID: requestID,
	})
	if err != nil {
		return IdentityCheckResult{}, err
	}
	return IdentityCheckResult{Complete: res.Complete, Warning: res.Warning}, nil
}
