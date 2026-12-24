package registration

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// HoldSeniorReview reserves a decision for independent senior approvers.
	HoldSeniorReview = "senior_review"
	actionEscalated  = "application_escalated"
	actionPartial    = "senior_partial_approval"
)

func escalationReason(app Application, req ReasonRequest, rules countrypack.SeniorReviewRules) (string, error) {
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	var reason string
	if req.Reason != nil {
		reason = strings.TrimSpace(*req.Reason)
	}
	if size := utf8.RuneCountInString(reason); size < rules.Minimum || size > rules.Maximum {
		issues.add(reasonPointer, reasonInvalidValue, "justification length is outside the configured range")
	}
	if len(issues) > 0 {
		return "", validationError(issues)
	}
	if revision != app.Revision {
		return "", ErrStaleRevision
	}
	if !app.inReviewQueue() || app.escalatedBy != "" {
		return "", domain.NewConflict(domain.ReasonInvalidState, pointerState, "application is not available for senior review")
	}
	return reason, nil
}

// Escalate routes a submitted or held revision to its office for senior review.
func (s *Service) Escalate(ctx context.Context, actor auth.Principal, requestID, reference string, req ReasonRequest) (Application, error) {
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		app, found, err := loadApplication(ctx, tx, reference, true)
		if err != nil {
			return result{}, err
		}
		if !found {
			return result{}, refuse(refusalTargetApplication, "", domain.ErrNotFound)
		}
		contributors, err := loadContributors(ctx, tx, reference)
		if err != nil {
			return result{}, err
		}
		if err := s.authorizeCompulsoryReviewer(actor, app, contributors); err != nil {
			return result{}, refuse(app.Reference, app.Office, err)
		}
		reason, err := escalationReason(app, req, s.pack.SeniorReview)
		if err != nil {
			return result{}, refuse(app.Reference, app.Office, err)
		}
		previous := app.State
		app.State = StateHeld
		app.Holds = addHold(app.Holds, HoldSeniorReview)
		app.Claimant = ""
		app.escalatedBy = string(actor.ID)
		app.UpdatedAt = s.clock.Now().UTC()
		if err := saveSeniorReview(ctx, tx, app); err != nil {
			return result{}, err
		}
		return result{app: app}, s.writeHistory(ctx, tx, historyInput{
			target: reference, revision: app.Revision,
			action: actionEscalated, actor: actor.ID, office: app.Office,
			previous: previous, next: StateHeld,
			changed: []string{fieldState, fieldHolds, fieldClaimant, "escalated_by"},
			reason:  reason,
			purpose: purposeDecision, channel: channelStaff, requestID: requestID,
		})
	})
}

// SeniorQueue lists escalated applications in the active office.
func (s *Service) SeniorQueue(ctx context.Context, actor auth.Principal, requestID string) ([]Application, error) {
	return s.applicationQueue(ctx, actor, requestID, auth.RoleSeniorApprover, "senior-queue", listSeniorQueue)
}

func (s *Service) authorizeSenior(actor auth.Principal, app Application, contributors []domain.PrincipalID) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleSeniorApprover) || !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if !s.assignmentMatches(actor, app.Office, app.segment) {
		return domain.ErrNotFound
	}
	if err := auth.CheckSeparation(actor.ID, contributors); err != nil {
		return err
	}
	return auth.CheckSeparation(actor.ID, []domain.PrincipalID{domain.PrincipalID(app.Owner), domain.PrincipalID(app.Maker), domain.PrincipalID(app.escalatedBy), domain.PrincipalID(app.partialApprover)})
}

func (s *Service) partialApproval(ctx context.Context, tx pgx.Tx, app Application, actor domain.PrincipalID, requestID, reason string) (result, error) {
	app.partialApprover = string(actor)
	app.UpdatedAt = s.clock.Now().UTC()
	if err := saveSeniorReview(ctx, tx, app); err != nil {
		return result{}, err
	}
	return result{app: app}, s.writeHistory(ctx, tx, historyInput{
		target: app.Reference, revision: app.Revision,
		action: actionPartial, actor: actor, office: app.Office,
		previous: StateHeld, next: StateHeld,
		changed: []string{"partial_approver"},
		reason:  reason,
		purpose: purposeDecision, channel: channelStaff, requestID: requestID,
	})
}
