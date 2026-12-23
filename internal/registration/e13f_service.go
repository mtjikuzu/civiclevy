package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// WithdrawLegalReferral closes only the referring supervisor's open question.
func (s *Service) WithdrawLegalReferral(ctx context.Context, actor auth.Principal, requestID, reference string, req ReasonRequest) (Application, error) {
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		app, err := s.loadWithdrawalTarget(ctx, tx, actor, reference)
		if err != nil {
			return result{}, err
		}
		reason, err := parseReasonAtRevision(req, app.Revision)
		if err != nil {
			return result{}, refuse(app.Reference, app.Office, err)
		}
		now := s.clock.Now().UTC()
		if err := withdrawReferral(ctx, tx, reference, reason, now); err != nil {
			return result{}, err
		}
		previous := app.State
		if err := releaseReferralHold(ctx, tx, &app, now); err != nil {
			return result{}, err
		}
		if err := s.checkDigitalDeadline(ctx, tx, app, string(actor.ID), requestID, now); err != nil {
			return result{}, err
		}
		changed := []string{fieldLegalReferral, fieldHolds}
		if previous != app.State {
			changed = append(changed, fieldState)
		}
		err = s.writeHistoryMetadata(ctx, tx, historyInput{
			target: app.Reference, revision: app.Revision, action: ActionLegalReferralWithdrawn,
			actor: actor.ID, office: app.Office, previous: previous, next: app.State,
			changed: changed, reason: reason, purpose: purposeDecision, channel: channelStaff,
			requestID: requestID, metadata: map[string]any{fieldLegalReferral: reference},
		})
		return result{app: app}, err
	})
}

func (s *Service) loadWithdrawalTarget(ctx context.Context, tx pgx.Tx, actor auth.Principal, reference string) (Application, error) {
	if err := s.requireReferralRole(actor); err != nil {
		return Application{}, refuse(reference, "", err)
	}
	r, app, err := s.loadOpenReferralTarget(ctx, tx, actor, reference)
	if err != nil {
		if isRefusal(err) {
			return Application{}, refuse(reference, "", err)
		}
		return Application{}, err
	}
	if r.Registration != "" {
		return Application{}, refuse(reference, r.Office, domain.NewConflict(domain.ReasonLegalReferralConflict, pointerLegalReferral, "legal referral applies to a registration instead of an application"))
	}
	if r.ReferredBy != string(actor.ID) {
		return Application{}, refuse(app.Reference, app.Office, domain.ErrForbidden)
	}
	return app, nil
}

func releaseReferralHold(ctx context.Context, tx pgx.Tx, app *Application, now time.Time) error {
	previous := app.State
	app.Holds = removeHold(app.Holds, HoldLegalAdvice)
	if len(app.Holds) == 0 && previous == StateHeld {
		app.State = StateSubmitted
	}
	app.UpdatedAt = now
	updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision, fromState: previous, toState: app.State, holds: app.Holds, now: now})
	if err != nil {
		return err
	}
	if !updated {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged)
	}
	return clearProcessingPause(ctx, tx, app.Reference, HoldLegalAdvice, now)
}

// A tier-two checker can approve some held applications. Recheck the
// revision's evidence independently of the displayed hold list.
func (s *Service) checkLegalApproval(ctx context.Context, tx pgx.Tx, app Application, route TierRouting) error {
	if containsHold(app.Holds, HoldLegalAdvice) {
		return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonLegalAdviceRequired, pointerLegalReferral, "application is still held for legal advice"))
	}
	if !s.pack.RequiresLegalReferral(route.FieldTiers) {
		return nil
	}
	answered, err := hasRevisionOpinion(ctx, tx, app)
	if err != nil {
		return err
	}
	if !answered {
		return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonLegalAdviceRequired, pointerLegalReferral, "application requires an answered legal referral"))
	}
	return nil
}

func (s *Service) dossierReferrals(ctx context.Context, tx pgx.Tx, party string) ([]LegalReferral, error) {
	refs, err := listDossierReferrals(ctx, tx, party)
	if err != nil {
		return nil, err
	}
	clocks := make(map[string]*ProcessingClock)
	for i, r := range refs {
		if _, ok := clocks[r.Application]; !ok {
			clocks[r.Application], err = loadProcessingView(ctx, tx, r.Application, s.clock.Now().UTC(), s.pack.Processing.DigitalVatDeadlineHours)
			if err != nil {
				return nil, err
			}
		}
		refs[i].ProcessingClock = clocks[r.Application]
	}
	return refs, nil
}
