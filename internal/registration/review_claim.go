package registration

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	fieldClaimant  = "claimant"
	actionClaim    = "review_claimed"
	actionRelease  = "review_released"
	actionReassign = "review_reassigned"
)

// WithReviewers indexes trusted staff by principal ID, never by login token.
func WithReviewers(principals map[string]auth.Principal) Option {
	return func(s *Service) {
		s.reviewers = make(map[string]auth.Principal)
		for _, p := range principals {
			if p.HasRole(auth.RoleChecker) {
				s.reviewers[string(p.ID)] = p
			}
		}
	}
}

type claimRequest struct {
	Revision *int    `json:"revision"`
	Checker  string  `json:"checker"`
	Reason   *string `json:"reason"`
}

func (app Application) inReviewQueue() bool {
	return app.State == StateSubmitted || app.State == StateHeld
}

func (req claimRequest) validate(app Application, action string) (string, error) {
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	var reason string
	if action == actionReassign {
		reason = parseRequiredReason(req.Reason, &issues)
		if strings.TrimSpace(req.Checker) == "" {
			issues.add("/checker", reasonMissing, "checker is required")
		}
	} else if req.Checker != "" || req.Reason != nil {
		issues.add("", reasonInvalidValue, "only reassignment accepts checker and reason")
	}
	if len(issues) > 0 {
		return "", validationError(issues)
	}
	if revision != app.Revision {
		return "", ErrStaleRevision
	}
	if app.escalatedBy != "" || !app.inReviewQueue() {
		return "", domain.NewConflict(domain.ReasonApplicationStateRefused, pointerState, "application is not in the review queue")
	}
	if action == actionClaim && app.Claimant != "" {
		return "", domain.NewConflict(domain.ReasonReviewAlreadyClaimed, "/claim", "application is already claimed")
	}
	if action == actionRelease && app.Claimant == "" {
		return "", domain.NewConflict(domain.ReasonReviewNotClaimed, "/claim", "application is not claimed")
	}
	return reason, nil
}

func (s *Service) changeClaim(ctx context.Context, actor auth.Principal, requestID, reference, action string, req claimRequest) (Application, error) {
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		app, found, err := loadApplication(ctx, tx, reference, true)
		if err != nil {
			return result{}, err
		}
		if !found || !s.assignmentMatches(actor, app.Office, app.segment) {
			return result{}, refuse(refusalTargetApplication, "", domain.ErrNotFound)
		}
		if !canManageClaim(actor, action) {
			return result{}, refuse(app.Reference, app.Office, domain.ErrForbidden)
		}
		reason, err := req.validate(app, action)
		if err != nil {
			return result{}, refuse(app.Reference, app.Office, err)
		}
		contributors, err := loadContributors(ctx, tx, app.Reference)
		if err != nil {
			return result{}, err
		}
		next, err := s.nextClaimant(actor, app, action, req.Checker, contributors)
		if err != nil {
			return result{}, refuse(app.Reference, app.Office, err)
		}
		if err := updateClaim(ctx, tx, app, next); err != nil {
			return result{}, err
		}
		err = s.writeHistory(ctx, tx, historyInput{
			target: app.Reference, revision: app.Revision, action: action, actor: actor.ID, office: app.Office,
			previous: app.State, next: app.State, changed: []string{fieldClaimant}, reason: reason, purpose: purposeDecision,
			channel: channelStaff, requestID: requestID, metadata: map[string]any{"previous_claimant": app.Claimant, fieldClaimant: next},
		})
		app.Claimant = next
		return result{app: app}, err
	})
}

func canManageClaim(actor auth.Principal, action string) bool {
	if actor.ID == "" {
		return false
	}
	if action == actionClaim {
		return actor.HasRole(auth.RoleChecker)
	}
	return actor.HasRole(auth.RoleSupervisor)
}

func (s *Service) nextClaimant(actor auth.Principal, app Application, action, checker string, contributors []domain.PrincipalID) (string, error) {
	if action == actionRelease {
		return "", nil
	}
	if action == actionReassign {
		if checker == app.Claimant {
			return "", domain.NewConflict(domain.ReasonReviewClaimMismatch, "/checker", "checker is already the claimant")
		}
		if err := auth.CheckSeparation(domain.PrincipalID(checker), contributors); err != nil {
			return "", err
		}
		actor = s.reviewers[checker]
	}
	if err := s.authorizeChecker(actor, app, contributors); err != nil {
		return "", err
	}
	if string(actor.ID) == app.Maker || string(actor.ID) == app.Owner {
		return "", domain.ErrForbidden
	}
	return string(actor.ID), nil
}

// Keep staffing details and reassignment reasons out of applicant responses.
func (app *Application) setReviewHistory(actor auth.Principal, history []audit.HistoryEntry) {
	staff := actor.HasAnyRole(auth.RoleChecker, auth.RoleSupervisor, auth.RoleSeniorApprover, auth.RoleAuditor)
	if !app.inReviewQueue() || !staff {
		app.Claimant = ""
	}
	if !staff {
		history = slices.DeleteFunc(history, func(entry audit.HistoryEntry) bool {
			return entry.Action == actionEscalated || entry.Action == actionPartial || entry.Action == actionClaim || entry.Action == actionRelease || entry.Action == actionReassign
		})
	}
	if !staff || app.Owner == string(actor.ID) {
		history = audit.WithoutDuplicateReview(history)
	}
	app.History = history
}
