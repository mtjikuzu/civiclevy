package accounting

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	extensionKind     = "payment_extension"
	extensionHoldKind = "extension"
)

// ExtensionAuthority resolves applicant ownership and delegation in the registry.
type ExtensionAuthority interface {
	AuthorizePaymentExtension(context.Context, domain.PrincipalID, string, string) error
}

// SetExtensionAuthority enables self-service once the registry is wired.
func (s *Requests) SetExtensionAuthority(authority ExtensionAuthority) {
	s.extensionAuthority = authority
}

type extensionForm struct {
	Sequence int    `json:"sequence"`
	Reason   string `json:"reason"`
}

type paymentExtension struct {
	extensionForm
	Liability string `json:"liability_reference"`
	Account   string `json:"account_reference"`
	Previous  string `json:"previous_due_on"`
	Due       string `json:"due_on"`
	Percent   int    `json:"multiplier_percent"`
}

// Calendar periods retain their cadence even when the original period was
// February. Clamp at month end, then round any fractional day up. A short
// period with no whole-month cadence uses its actual number of days.
func extensionDate(start, end, due time.Time, percent int) time.Time {
	months := (end.Year()-start.Year())*12 + int(end.Month()-start.Month())
	if months > 0 && addClampedMonths(start, months).Equal(end) {
		scaled := months * percent
		anchor := addClampedMonths(due, scaled/100)
		next := addClampedMonths(due, scaled/100+1)
		return addDayFraction(anchor, next, anchor, scaled%100)
	}
	return addDayFraction(start, end, due, percent)
}

func addClampedMonths(date time.Time, months int) time.Time {
	last := time.Date(date.Year(), date.Month()+time.Month(months)+1, 0, 0, 0, 0, 0, time.UTC)
	return last.AddDate(0, 0, min(date.Day()-last.Day(), 0))
}

func addDayFraction(start, end, due time.Time, percent int) time.Time {
	days := (end.Unix() - start.Unix()) / 86400
	return due.AddDate(0, 0, int((days*int64(percent)+99)/100))
}

func (state extensionState) check(policy countrypack.ExtensionPolicy, sequence int) error {
	const liabilityPointer = "/liability"
	switch {
	case !state.payable:
		return domain.NewConflict(domain.ReasonLiabilitySettled, liabilityPointer, "There is no outstanding amount to extend.")
	case state.open:
		return domain.NewConflict(domain.ReasonExtensionAlreadyOpen, liabilityPointer, "A payment extension is already open.")
	case state.grants >= policy.MaxPerLiability:
		return domain.NewConflict(domain.ReasonExtensionLimitReached, liabilityPointer, "No further payment extensions are available.")
	case sequence != state.grants+1:
		return requestIssues{{Pointer: "/sequence", Reason: "invalid", Detail: "Supply the next payment extension sequence."}}
	}
	return nil
}

func (s *Requests) extensionAccess(ctx context.Context, tx pgx.Tx, c requestChange) (extensionTarget, error) {
	t, err := lockExtensionTarget(ctx, tx, c.liability)
	if err != nil {
		return t, err
	}
	if c.actor.HasRole(auth.RoleApplicant) {
		if s.extensionAuthority == nil {
			return t, domain.ErrUnavailable
		}
		return t, s.extensionAuthority.AuthorizePaymentExtension(ctx, c.actor.ID, t.taxpayer, t.taxType)
	}
	if err := s.authorize(c.actor, makeRequest); err != nil {
		return t, err
	}
	if !c.actor.InOffice(t.office) {
		return t, domain.ErrNotFound
	}
	return t, nil
}

func (s *Requests) requestExtension(ctx context.Context, c requestChange, form extensionForm) (Request, error) {
	var result Request
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = s.submitExtension(ctx, tx, c, form)
		return err
	})
	if err != nil {
		err = s.refuse(ctx, c, err)
	}
	return result, err
}

func (s *Requests) submitExtension(ctx context.Context, tx pgx.Tx, c requestChange, form extensionForm) (Request, error) {
	target, err := s.extensionAccess(ctx, tx, c)
	if err != nil {
		return Request{}, err
	}
	c.actor.Office, c.taxpayer = target.office, target.taxpayer
	current, err := s.extensionDraft(ctx, tx, c)
	if err != nil {
		return Request{}, err
	}
	state, err := target.state(ctx, tx, current.ID)
	if err != nil {
		return Request{}, err
	}
	policy := s.pack.Accounting.Extensions
	if err := state.check(policy, form.Sequence); err != nil {
		return Request{}, err
	}
	percent := policy.MultiplierPercent[form.Sequence-1]
	due := extensionDate(target.start, target.end, state.due, percent)
	c.payload, err = json.Marshal(paymentExtension{
		extensionForm: form, Liability: c.liability, Account: target.account,
		Previous: state.due.Format(time.DateOnly), Due: due.Format(time.DateOnly), Percent: percent,
	})
	if err != nil {
		return Request{}, err
	}
	c.next = draftState
	if current.ID != 0 {
		c.next = sentBackState
	}
	saved, err := s.advance(ctx, tx, current, c)
	if err != nil {
		return Request{}, err
	}
	c.next, c.revision, c.payload = pendingState, saved.Revision, nil
	return s.advance(ctx, tx, saved, c)
}

func (s *Requests) extensionDraft(ctx context.Context, tx pgx.Tx, c requestChange) (Request, error) {
	if c.reference == "" {
		return Request{}, nil
	}
	// Approval locks the request before the account. Avoid taking those locks
	// in reverse order here. The update checks state and revision atomically.
	r, err := s.getRequest(ctx, tx, c.actor, c.reference, readAccount)
	if err != nil {
		return Request{}, err
	}
	var p paymentExtension
	if r.Maker != c.actor.ID || r.Kind != extensionKind || json.Unmarshal(r.Payload, &p) != nil || p.Liability != c.liability {
		return Request{}, domain.ErrNotFound
	}
	if r.State != sentBackState {
		return Request{}, domain.NewConflict(domain.ReasonInvalidState, "/state", "Only a returned extension can be corrected.")
	}
	return r, nil
}

func validateExtension(_ context.Context, _ pgx.Tx, _ RequestAction, p paymentExtension) error {
	if strings.TrimSpace(p.Reason) == "" {
		return requestIssues{missingReason("Explain why more time is needed.")}
	}
	return nil
}

func (s *Requests) postExtension(ctx context.Context, tx pgx.Tx, a RequestAction, p paymentExtension) error {
	t, err := lockExtensionTarget(ctx, tx, p.Liability)
	if err != nil {
		return err
	}
	if t.office != a.Actor.Office || t.account != p.Account || t.taxpayer != a.Request.Taxpayer {
		return domain.ErrNotFound
	}
	state, err := t.state(ctx, tx, a.Request.ID)
	if err != nil {
		return err
	}
	if err := state.check(s.pack.Accounting.Extensions, p.Sequence); err != nil {
		return err
	}
	if state.due.Format(time.DateOnly) != p.Previous {
		return revisionConflict()
	}
	from, _, err := s.pack.LocalDayBounds(p.Previous)
	if err != nil {
		return err
	}
	until, _, err := s.pack.LocalDayBounds(p.Due)
	if err != nil {
		return err
	}
	at := s.clock.Now()
	if err := grantExtension(ctx, tx, t.id, a.Request.ID, p, state.statutory, at); err != nil {
		return err
	}
	_, err = placeHold(ctx, tx, s.pack, HoldPlacement{
		Source: accountingSource, Reference: a.Request.Reference, Kind: extensionHoldKind,
		Account: p.Account, Liability: p.Liability, EffectiveFrom: from, EffectiveTo: &until,
	}, at)
	return err
}
