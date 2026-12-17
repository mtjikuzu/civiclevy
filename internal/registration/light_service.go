package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// ErrPassRange refuses allocation outside the dedicated customs range.
var ErrPassRange = domain.NewError(domain.CodeUnavailable, "trading pass range unavailable")

// ApplyLight creates and submits a customs-only application atomically.
func (s *Service) ApplyLight(ctx context.Context, actor auth.Principal, requestID string, req LightRequest) (Application, error) {
	now := s.clock.Now().UTC()
	return s.execute(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (result, error) {
		var out result
		// execute commits refusals to preserve their audit. Roll back the staged
		// draft and any reservation first, including on an exact-key race.
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			if len(req.Selections) > 0 {
				return validationError(issueList{{Pointer: selectionPointer, Reason: domesticSelection, Detail: "a pass cannot include domestic selections"}})
			}
			drafts := party.NewService(s.store, s.pack, s.audit, s.clock)
			draft, err := drafts.CreateLightTx(ctx, inner, actor, requestID, req.LightDraftInput, now)
			if err != nil {
				return err
			}
			out, err = s.submitCore(ctx, inner, actor, requestID, draft.Reference, SubmitRequest{Revision: &draft.Revision, PassReason: req.PassReason}, now, now.Format(time.DateOnly))
			return err
		})
		var ref refusal
		if errors.As(err, &ref) {
			return result{}, refuse("light-entry", ref.office, ref.cause)
		}
		if isRefusal(err) {
			return result{}, refuse("light-entry", refusalOffice(actor), err)
		}
		return out, err
	})
}

func (s *Service) checkLightIdentity(ctx context.Context, tx pgx.Tx, app Application, subject duplicate.Subject) error {
	key, _, err := duplicate.NormalizeKey(subject, s.pack)
	if err != nil {
		return err
	}
	full, err := fullIdentityExists(ctx, tx, key)
	if err != nil {
		return err
	}
	if full {
		return refuse(app.Reference, app.Office, validationError(issueList{{Pointer: profilePointer, Reason: knownFullParty, Detail: "use regular customs registration"}}))
	}
	return nil
}

func (s *Service) recheckLight(app Application, now time.Time) error {
	if app.Purpose != purposeLight {
		return nil
	}
	today := now.Format(time.DateOnly)
	if err := lightEligibility(app, s.pack, today); err != nil {
		return refuse(app.Reference, app.Office, err)
	}
	if blocked, cause := submissionComplete(app, s.pack, today); blocked {
		return refuse(app.Reference, app.Office, cause)
	}
	return nil
}

func (s *Service) issuePass(ctx context.Context, tx pgx.Tx, app Application, actor domain.PrincipalID, now time.Time, requestID string) error {
	serial, err := nextPassSerial(ctx, tx)
	if err != nil {
		return err
	}
	identifier, err := passIdentifier(s.pack, serial)
	if err != nil {
		return err
	}
	pass := TradingPass{Party: app.Party, Identifier: identifier, Reason: app.PassReason, Starts: now.Format(time.DateOnly), Ends: now.AddDate(0, 0, s.pack.Pass.ValidDays).Format(time.DateOnly), State: passLive, Revision: 1}
	if err := insertPass(ctx, tx, pass, actor, now); err != nil {
		return err
	}
	return s.writeHistory(ctx, tx, identifier, 1, "pass_issued", actor, app.Office, "", passLive, []string{"party", "identifier", "reason", "starts", "ends", fieldState}, app.PassReason, purposeCompletion, channelService, requestID)
}
