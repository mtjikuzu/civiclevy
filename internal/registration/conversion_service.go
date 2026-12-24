package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	passConverted       = "converted"
	actionPassConverted = "pass_converted"
)

// ConversionRequest supplies a full profile against the current pass revision.
type ConversionRequest struct {
	party.ConversionInput
	Revision *int `json:"revision"`
}

func (app Application) acceptsSelections() bool {
	return app.Purpose == purposeFull || app.Purpose == party.PurposeConversion
}

func (app Application) targetsExistingParty() bool {
	return app.Purpose == PurposeProfileAmendment || app.Purpose == party.PurposeConversion
}

// ConvertPass submits a separate application. Only independent approval can
// replace the light profile or retire the pass.
func (s *Service) ConvertPass(ctx context.Context, actor auth.Principal, requestID, reference string, req ConversionRequest) (Application, error) {
	return s.stageEntry(ctx, actor, requestID, reference, "", func(tx pgx.Tx, drafts *party.Service, now time.Time) (party.Draft, error) {
		app, found, err := loadApplication(ctx, tx, reference, false)
		if err != nil {
			return party.Draft{}, err
		}
		if !found || app.Purpose != purposeLight || app.State != StateCompleted {
			return party.Draft{}, domain.ErrNotFound
		}
		if err := s.authorizePassAction(actor, app, actionPassConverted); err != nil {
			return party.Draft{}, err
		}
		var issues issueList
		revision := parseRevisionValue(req.Revision, &issues)
		if len(issues) > 0 {
			return party.Draft{}, validationError(issues)
		}
		p, err := lockConvertiblePass(ctx, tx, app, now, s.pack)
		if err != nil {
			return party.Draft{}, err
		}
		if revision != p.Revision {
			return party.Draft{}, ErrStaleRevision
		}
		return drafts.CreateConversionTx(ctx, tx, actor, requestID, app.Party, req.ConversionInput, now)
	})
}

func lockConvertiblePass(ctx context.Context, tx pgx.Tx, app Application, now time.Time,
	pack *countrypack.Pack) (TradingPass, error) {
	p, err := lockPass(ctx, tx, app.Party)
	if err != nil {
		return TradingPass{}, err
	}
	switch p.stateAt(now, pack) {
	case passLive, passExpired:
		return p, nil
	default:
		return TradingPass{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonTradingPermitStateRefused, "/pass", "pass is not convertible in its current state"))
	}
}

// Recheck the binding before excluding this party from duplicate screening.
func (s *Service) validateConversion(ctx context.Context, tx pgx.Tx, app Application, now time.Time) error {
	// Always lock the pass before its party, including on resubmission.
	if _, err := lockConvertiblePass(ctx, tx, app, now, s.pack); err != nil {
		return err
	}
	target, found, err := loadPartyByReference(ctx, tx, app.Party, true)
	if err != nil {
		return err
	}
	if !found || app.Owner == "" || app.Owner != target.Owner || app.Kind != target.Kind || app.Office != target.Office || app.PriorPartyRevision != target.Revision {
		return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonProfileSuperseded, "/prior_party_revision", "conversion target party changed"))
	}
	return s.validateAmendmentIdentity(ctx, tx, app, app.Profile)
}

func advancePartyProfile(ctx context.Context, tx pgx.Tx, app Application, now time.Time) error {
	next := app.PriorPartyRevision + 1
	if err := insertPartyProfile(ctx, tx, app.Party, next, app.Profile, now); err != nil {
		return err
	}
	// Later amendments must check the permanent onboarding selections, not
	// the empty selections from the light application.
	onboarding := ""
	if app.Purpose == party.PurposeConversion {
		onboarding = app.Reference
	}
	updated, err := updatePartyProfileRevision(ctx, tx, partyProfileRevisionInput{reference: app.Party, expectedRevision: app.PriorPartyRevision, nextRevision: next, display: displayName(app.Kind, app.Profile), onboarding: onboarding, now: now})
	if err != nil {
		return err
	}
	if !updated {
		return ErrProfileSuperseded
	}
	return nil
}

func (s *Service) convertIdentity(ctx context.Context, tx pgx.Tx, in identityCreateInput) (TINRecord, error) {
	app, actor, reason, effectiveDate, now, requestID :=
		*in.app, in.actor, in.reason, in.effectiveDate, in.now, in.requestID
	p, err := lockConvertiblePass(ctx, tx, app, now, s.pack)
	if err != nil {
		return TINRecord{}, err
	}
	taxpayer, err := s.reservePermanentTIN(ctx, tx, app, actor, requestID)
	if err != nil {
		return TINRecord{}, err
	}
	if err := advancePartyProfile(ctx, tx, app, now); err != nil {
		return TINRecord{}, err
	}
	if err := s.recordProfileEffectiveRevision(ctx, tx, profileIntervalRecordInput{
		Party: app.Party, Revision: app.PriorPartyRevision + 1, Application: app.Reference,
		EffectiveDate: effectiveDate, RecordedAt: now,
		Actor: actor, Office: app.Office, RequestID: requestID, Reason: reason,
	}); err != nil {
		return TINRecord{}, err
	}
	p.Successor = taxpayer.Reference
	if err := transitionPass(ctx, tx, p, passConverted); err != nil {
		return TINRecord{}, err
	}
	err = s.writeHistory(ctx, tx, historyInput{target: p.Identifier, revision: p.Revision + 1, action: actionPassConverted, actor: actor, office: app.Office, previous: p.stateAt(now, s.pack), next: passConverted, changed: []string{fieldState, "successor"}, reason: app.Reference, purpose: purposePass, channel: channelService, requestID: requestID})
	return taxpayer, err
}
