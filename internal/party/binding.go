package party

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/external"
)

const bindingPurpose = "account_binding"

type bindingRequest struct {
	TIN       domain.TIN `json:"tin"`
	Assertion string     `json:"eid_assertion"`
	BirthDate string     `json:"birth_date"`
	Code      *string    `json:"code"`
}

type bindingResult struct {
	Bound bool `json:"bound"`
}

// SetBindingSMS configures the private delivery spool before serving requests.
func (s *Service) SetBindingSMS(sms external.LocalSMS) { s.sms = sms }

func (s *Service) bindAccount(ctx context.Context, actor auth.Principal, id string, req bindingRequest) (bindingResult, error) {
	var result bindingResult
	var refusal error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		owner := string(actor.ID)
		if err := lockBindingActor(ctx, tx, owner); err != nil {
			return err
		}
		now := s.clock.Now().UTC()
		limits := s.pack.AccountBinding
		retry, err := bindingRetry(ctx, tx, owner, now, time.Duration(limits.WindowMinutes)*time.Minute, limits.Maximum)
		if err != nil {
			return err
		}
		event := audit.Event{
			Actor: actor.ID, Office: refusalOffice(actor), Channel: channelForActor(actor),
			Purpose: bindingPurpose, Correlation: id, Target: bindingPurpose, TargetKind: bindingPurpose,
		}
		if !retry.IsZero() {
			refusal = &rateLimitError{retryAt: retry, detail: "account binding limit reached"}
			event.Reason = "binding_limited"
			return s.audit.RecordActionFailed(ctx, tx, event)
		}
		accepted, err := s.attemptBinding(ctx, tx, event, actor, req, now)
		if err != nil {
			return err
		}
		if !accepted {
			refusal = domain.ErrForbidden
			event.Reason = "binding_refused"
			return s.audit.RecordActionFailed(ctx, tx, event)
		}
		result.Bound = req.Code != nil
		return nil
	})
	if err != nil {
		return bindingResult{}, err
	}
	return result, refusal
}

func (s *Service) bindingIdentity(actor auth.Principal, req bindingRequest) (external.EIDClaims, duplicate.Key, bool) {
	if actor.ID == "" || !actor.HasRole(auth.RoleApplicant) || s.pack.Identity.EIDReference != "hmac-sha256" || req.TIN == "" || strings.ContainsRune(string(req.TIN), 0) {
		return external.EIDClaims{}, duplicate.Key{}, false
	}
	c, ok := s.eid.Verify(req.Assertion, string(actor.ID))
	if !ok || c.VitalStatus != "alive" || req.BirthDate != "" && req.BirthDate != c.BirthDate {
		return c, duplicate.Key{}, false
	}
	key, complete, err := duplicate.NormalizeKey(duplicate.Subject{Kind: kindIndividual, Issuer: c.IssuingCountry, DocumentKind: c.DocumentKind, Number: c.DocumentNumber}, s.pack)
	return c, key, complete && err == nil
}

func (s *Service) attemptBinding(ctx context.Context, tx pgx.Tx, event audit.Event, actor auth.Principal, req bindingRequest, now time.Time) (bool, error) {
	c, key, ok := s.bindingIdentity(actor, req)
	if !ok {
		return false, nil
	}
	b, err := loadBindingTarget(ctx, tx, string(req.TIN), key, c.BirthDate)
	if err != nil || b.party == "" {
		return false, err
	}
	subject := s.ownershipKey.BlindIndex("national-eid", c.Subject)
	if b.profile.VerifiedEID() && b.profile.eidHash != subject {
		return false, nil
	}
	contact := b.profile.Contact
	if contact == nil || contact.Phone == nil || !validPhone(*contact.Phone, s.pack.Contact.Phone) {
		return false, nil
	}
	return s.applyBindingProof(ctx, tx, event, req, b, subject, now)
}

func (s *Service) applyBindingProof(ctx context.Context, tx pgx.Tx, event audit.Event, req bindingRequest, b bindingTarget, subject string, now time.Time) (bool, error) {
	phone := *b.profile.Contact.Phone
	event.Office = b.office
	event.Target = b.party
	owner := string(event.Actor)
	proof := func(code string) string {
		return s.ownershipKey.BlindIndex("binding-code", strings.Join([]string{owner, b.party, b.identity, subject, phone, code}, "\x00"))
	}
	if req.Code == nil {
		code := rand.Text()
		if !s.sms.Send(phone, code) {
			return false, nil
		}
		expiry := now.Add(time.Duration(s.pack.AccountBinding.CodeMinutes) * time.Minute)
		if err := saveBindingCode(ctx, tx, owner, b, proof(code), expiry); err != nil {
			return false, err
		}
		event.Reason = "binding_code_sent"
		return true, s.audit.RecordRead(ctx, tx, event)
	}
	claimed, err := claimBinding(ctx, tx, owner, b, proof(*req.Code), now)
	if err != nil || !claimed {
		return false, err
	}
	return true, s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: b.party, TargetKind: "party", TargetRevision: b.revision + 1, Action: "account_bound", Actor: event.Actor, Office: b.office,
		Outcome: audit.OutcomeSuccess, PreviousState: "unbound", NextState: "bound", ChangedFields: []string{"owner"}, Purpose: bindingPurpose,
		BasisReference: s.pack.Edition, Channel: event.Channel, CorrelationReference: event.Correlation,
	})
}
