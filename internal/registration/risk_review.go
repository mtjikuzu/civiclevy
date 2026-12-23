package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Each stage has its own immutable score, even on the same revision.
type riskReview struct {
	Application   string                     `json:"application"`
	Revision      int                        `json:"application_revision"`
	Stage         string                     `json:"stage"`
	AssessedAt    time.Time                  `json:"assessed_at"`
	PackVersion   string                     `json:"pack_version"`
	RuleID        string                     `json:"rule_id"`
	Tier          string                     `json:"tier"`
	Total         int                        `json:"total"`
	Contributions []countrypack.Contribution `json:"contributions"`
}

func (s *Service) reviewRisk(ctx context.Context, actor auth.Principal, ref, requestID string) ([]riskReview, error) {
	var reviews []riskReview
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		in := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: "risk_assessment"}
		if !actor.HasRole(auth.RoleSupervisor) || !s.validStaffOffice(actor) {
			denied = domain.ErrForbidden
			in.reason = refusalReasonForbidden
			return s.recordReadDenied(ctx, tx, actor, in)
		}
		rows, office, segment, err := loadRiskReviews(ctx, tx, ref)
		if err != nil {
			return err
		}
		if len(rows) == 0 || !s.assignmentMatches(actor, office, segment) {
			denied = domain.ErrNotFound
			in.reason = refusalReasonNotFound
			return s.recordReadDenied(ctx, tx, actor, in)
		}
		reviews = rows
		in.target = ref
		in.reason = "risk_review"
		return s.recordRead(ctx, tx, actor, in)
	})
	if err != nil {
		return nil, err
	}
	return reviews, denied
}
