package registration

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const supervisorRequired = "supervisor_role_required"

var errSupervisorRequired = fmt.Errorf("checker and supervisor roles required: %w", domain.ErrForbidden)

// ApprovalPolicy describes personal eligibility separately from outstanding evidence.
type ApprovalPolicy struct {
	Tier         string   `json:"tier"`
	Requirements []string `json:"requirements"`
	Barred       bool     `json:"barred"`
}

func hasReviewRoles(actor auth.Principal) bool {
	return actor.HasRole(auth.RoleChecker) && actor.HasRole(auth.RoleSupervisor)
}

func (s *Service) requireHighApproval(ctx context.Context, tx pgx.Tx, actor auth.Principal, app Application) error {
	if !hasReviewRoles(actor) {
		return refuse(app.Reference, app.Office, errSupervisorRequired)
	}
	if err := s.requireIndependentApproval(ctx, tx, app, actor.ID); err != nil {
		return err
	}
	items, err := party.ReadEvidence(ctx, tx, app.Reference, app.Revision, s.protectedKey, s.pack.Evidence, s.clock.Now())
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(items, verifiedVisit) {
		return refuse(app.Reference, app.Office, validationError(issueList{{Pointer: evidencePointer, Reason: "site_visit_required", Detail: "Verify the SITEVISIT report for this revision before approval."}}))
	}
	return nil
}

func verifiedVisit(item party.Attachment) bool {
	return item.Reference == party.SiteVisitProof && item.Verified && item.ReviewState == party.ReviewVerified
}

func (s *Service) approvalPolicy(ctx context.Context, actor auth.Principal, requestID, reference string) (ApprovalPolicy, error) {
	var out ApprovalPolicy
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		read := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetApplication}
		app, found, err := loadApplication(ctx, tx, reference, false)
		if err != nil {
			return err
		}
		out, err = s.policyForRevision(ctx, tx, actor, app, found)
		if errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrForbidden) {
			denied = err
			read.reason = refusalReason(err)
			return s.recordReadDenied(ctx, tx, actor, read)
		}
		if err != nil {
			return err
		}
		read.target, read.office, read.reason = app.Reference, app.Office, "approval_policy"
		return s.recordRead(ctx, tx, actor, read)
	})
	if err != nil {
		return ApprovalPolicy{}, err
	}
	return out, denied
}

func (s *Service) policyForRevision(ctx context.Context, tx pgx.Tx, actor auth.Principal, app Application, found bool) (ApprovalPolicy, error) {
	if !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker) {
		return ApprovalPolicy{}, domain.ErrForbidden
	}
	if !found || !s.assignmentMatches(actor, app.Office, app.segment) {
		return ApprovalPolicy{}, domain.ErrNotFound
	}
	if app.State != StateSubmitted && app.State != StateHeld {
		return ApprovalPolicy{}, domain.ErrNotFound
	}
	score, err := s.entryScore(ctx, tx, app, s.clock.Now())
	if err != nil {
		return ApprovalPolicy{}, err
	}
	if score == nil {
		return ApprovalPolicy{}, domain.ErrNotFound
	}
	contributors, err := loadContributors(ctx, tx, app.Reference)
	if err != nil {
		return ApprovalPolicy{}, err
	}
	barred := s.authorizeChecker(actor, app, contributors) != nil || string(actor.ID) == app.Owner || string(actor.ID) == app.Maker || (app.Claimant != "" && app.Claimant != string(actor.ID))
	out := ApprovalPolicy{Tier: score.Tier, Requirements: []string{"independent checker"}, Barred: barred}
	if s.highEntryRisk(score) {
		out.Requirements = append(out.Requirements, "supervisor role", "verified site visit")
		out.Barred = barred || !hasReviewRoles(actor)
	}
	return out, nil
}
