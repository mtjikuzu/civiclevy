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
	return s.stageEntry(ctx, actor, requestID, "light-entry", req.PassReason, func(tx pgx.Tx, drafts *party.Service, now time.Time) (party.Draft, error) {
		if len(req.Selections) > 0 {
			return party.Draft{}, validationError(issueList{{Pointer: selectionPointer, Reason: domesticSelection, Detail: "a pass cannot include domestic selections"}})
		}
		return drafts.CreateLightTx(ctx, tx, actor, requestID, req.LightDraftInput, now)
	})
}

func (s *Service) stageEntry(ctx context.Context, actor auth.Principal, requestID, target, passReason string, create func(pgx.Tx, *party.Service, time.Time) (party.Draft, error)) (Application, error) {
	now := s.clock.Now().UTC()
	purpose := purposePass
	if target == "light-entry" {
		purpose = purposeLight
	}
	return s.execute(ctx, actor, requestID, purpose, func(ctx context.Context, tx pgx.Tx) (result, error) {
		var out result
		// execute commits refusals to preserve their audit. Roll back the staged
		// draft and any reservation first, including on an exact-key race.
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			drafts := party.NewService(s.store, s.pack, s.audit, s.clock)
			drafts.SetOwnershipKey(s.protectedKey)
			draft, err := create(inner, drafts, now)
			if err != nil {
				return err
			}
			out, err = s.submitCore(ctx, inner, actor, requestID, draft.Reference, SubmitRequest{Revision: &draft.Revision, PassReason: passReason}, now)
			return err
		})
		var ref refusal
		if errors.As(err, &ref) {
			return result{}, refuse(target, ref.office, ref.cause)
		}
		if isRefusal(err) {
			return result{}, refuse(target, refusalOffice(actor), err)
		}
		return out, err
	})
}

func (s *Service) checkLightIdentity(ctx context.Context, tx pgx.Tx, app Application, subject duplicate.Subject) error {
	key, _, err := duplicate.NormalizeKey(subject, s.pack)
	if err != nil {
		return err
	}
	full, issued, err := lightIdentityStatus(ctx, tx, key)
	if err != nil {
		return err
	}
	if full {
		return refuse(app.Reference, app.Office, validationError(issueList{{Pointer: profilePointer, Reason: knownFullParty, Detail: "use regular customs registration"}}))
	}
	// A new light entry cannot renew or restore an issued pass.
	if issued {
		return refuse(app.Reference, app.Office, duplicate.ErrDuplicateIdentity)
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
	starts := localDay(s.pack, now)
	ends, err := addCalendarDays(starts, s.pack.Pass.ValidDays)
	if err != nil {
		return err
	}
	pass := TradingPass{Party: app.Party, Identifier: identifier, Reason: app.PassReason, Starts: starts, Ends: ends, State: passLive, Revision: 1}
	if err := insertPass(ctx, tx, pass, actor, now); err != nil {
		return err
	}
	return s.writeHistory(ctx, tx, historyInput{target: identifier, revision: 1, action: "pass_issued", actor: actor, office: app.Office, previous: "", next: passLive, changed: []string{"party", "identifier", "reason", "starts", "ends", fieldState}, reason: app.PassReason, purpose: purposeCompletion, channel: channelService, requestID: requestID})
}
