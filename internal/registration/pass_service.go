package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	passRevoked         = "revoked"
	actionPassUsed      = "pass_used"
	actionPassRequested = "pass_revocation_requested"
	actionPassRevoked   = "pass_revoked"
	actionPassExpired   = "pass_expired"
	purposePass         = "trading_pass"
)

func (s *Service) expirePasses(ctx context.Context, tx pgx.Tx, actor domain.PrincipalID, requestID string, now time.Time, out *DueWorkResult) error {
	// A future due-work date must not retire a still-usable pass early.
	due, err := duePasses(ctx, tx, min(out.Day, localDay(s.pack, now)))
	if err != nil {
		return err
	}
	for _, candidate := range due {
		p, err := lockPass(ctx, tx, candidate.Party)
		if err != nil {
			return err
		}
		if p.State != passLive || p.stateAt(now, s.pack) != passExpired {
			continue
		}
		if err := transitionPass(ctx, tx, p, passExpired); err != nil {
			return err
		}
		if err := s.writeHistory(ctx, tx, historyInput{target: p.Identifier, revision: p.Revision + 1, action: actionPassExpired, actor: actor, office: candidate.Office, previous: p.State, next: passExpired, changed: []string{fieldState}, reason: p.Ends, purpose: purposePass, channel: channelService, requestID: requestID}); err != nil {
			return err
		}
		out.ExpiredPassCount++
		out.Order = append(out.Order, DailyWorkStep{Stage: "expire_passes", Kind: actionPassExpired, Target: p.Identifier})
	}
	return nil
}

func (s *Service) authorizePassAction(actor auth.Principal, app Application, action string) error {
	if err := s.authorizeRead(actor, app); err != nil {
		return err
	}
	switch action {
	case actionPassUsed, actionPassConverted:
		if app.Owner != "" && app.Owner == string(actor.ID) {
			return nil
		}
	case actionPassRequested:
		if actor.HasRole(auth.RoleMaker) && s.assignmentMatches(actor, app.Office, app.segment) {
			return nil
		}
	case actionPassRevoked:
		return s.authorizeChecker(actor, app, []domain.PrincipalID{domain.PrincipalID(app.Owner)})
	}
	return domain.ErrForbidden
}

func (s *Service) passAction(ctx context.Context, actor auth.Principal, requestID, reference, action string, req ReasonRequest) (Application, error) {
	return s.execute(ctx, actor, requestID, purposePass, func(ctx context.Context, tx pgx.Tx) (result, error) {
		app, found, err := loadApplication(ctx, tx, reference, false)
		if err != nil {
			return result{}, err
		}
		if !found || app.Purpose != purposeLight || app.State != StateCompleted {
			return result{}, refuse(refusalTargetApplication, refusalOffice(actor), domain.ErrNotFound)
		}
		if err := s.authorizePassAction(actor, app, action); err != nil {
			return result{}, refuse(reference, app.Office, err)
		}
		p, err := lockPass(ctx, tx, app.Party)
		if err != nil {
			return result{}, err
		}
		now := s.clock.Now()
		var issues issueList
		rev := parseRevisionValue(req.Revision, &issues)
		reason := parseRequiredReason(req.Reason, &issues)
		if len(issues) > 0 {
			return result{}, refuse(p.Identifier, app.Office, validationError(issues))
		}
		if rev != p.Revision {
			return result{}, refuse(p.Identifier, app.Office, ErrStaleRevision)
		}
		if !p.liveAt(now, s.pack) {
			return result{}, refuse(p.Identifier, app.Office, domain.NewConflict(domain.ReasonTradingPermitStateRefused, "/pass", "pass is not live"))
		}
		err = s.recordPassAction(ctx, tx, p, passEvent{
			actor: actor.ID, office: app.Office, action: action, reason: reason,
			requestID: requestID, at: now,
		})
		return result{app: app}, err
	})
}

type passEvent struct {
	actor                             domain.PrincipalID
	office, action, reason, requestID string
	at                                time.Time
}

func (s *Service) recordPassAction(ctx context.Context, tx pgx.Tx, p TradingPass, event passEvent) error {
	next, channel := p.State, channelStaff
	var changed []string
	switch event.action {
	case actionPassUsed:
		channel = "self_service"
	case actionPassRequested:
		err := requestRevocation(ctx, tx, p, event.actor, event.reason, event.at)
		if errors.Is(err, ErrStateConflict) {
			return refuse(p.Identifier, event.office, err)
		}
		if err != nil {
			return err
		}
	case actionPassRevoked:
		maker, err := revocationMaker(ctx, tx, p)
		if errors.Is(err, pgx.ErrNoRows) {
			return refuse(p.Identifier, event.office, domain.NewConflict(domain.ReasonTradingPermitStateRefused, "/pass", "pass revocation request was not found"))
		}
		if err != nil {
			return err
		}
		if err := auth.CheckSeparation(event.actor, []domain.PrincipalID{maker}); err != nil {
			return refuse(p.Identifier, event.office, err)
		}
		if err := recordRevocation(ctx, tx, p, maker, event.actor, event.reason, event.at); err != nil {
			return err
		}
		if err := transitionPass(ctx, tx, p, passRevoked); err != nil {
			return err
		}
		next, changed = passRevoked, []string{fieldState}
		p.Revision++
	}
	return s.writeHistory(ctx, tx, historyInput{target: p.Identifier, revision: p.Revision, action: event.action, actor: event.actor, office: event.office, previous: p.State, next: next, changed: changed, reason: event.reason, purpose: purposePass, channel: channel, requestID: event.requestID})
}
