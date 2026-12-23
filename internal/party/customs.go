package party

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// CustomsAmendment binds the proposed profile to the party revision it was based on.
type CustomsAmendment struct {
	Party    string
	Revision int
	Profile  Profile
}

// CreateCustomsAmendmentTx stages a registry-projected profile for the owner.
// The submitting service is a contributor and acquires no owner permissions.
func (s *Service) CreateCustomsAmendmentTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, in CustomsAmendment, now time.Time) (string, error) {
	if actor.ID == "" || !actor.HasRole(auth.RoleService) {
		return "", domain.ErrForbidden
	}
	target, found, err := loadAmendmentTargetByReference(ctx, tx, in.Party)
	if err != nil {
		return "", err
	}
	if !found {
		return "", domain.ErrNotFound
	}
	if issues := ValidateProfile(target.Kind, PurposeProfileAmendment, &in.Profile, s.pack, now.Format(time.DateOnly)); len(issues) > 0 {
		return "", &ValidationError{Issues: issues}
	}
	d := Draft{Reference: newDraftReference(), Kind: target.Kind, Purpose: PurposeProfileAmendment, State: string(StateDraft), Revision: 1,
		Owner: target.Owner, Source: sourceSelfService, Maker: string(actor.ID), PackVersion: s.pack.Edition, Profile: in.Profile, CreatedAt: now}
	if err := s.prepareTargetDraft(ctx, tx, target, createRequest{PriorPartyRevision: &in.Revision}, &d, now, true); err != nil {
		return "", err
	}
	return d.Reference, s.saveDraft(ctx, tx, actor, requestID, &d)
}
