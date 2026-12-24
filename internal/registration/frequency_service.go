package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type frequencyCommand struct {
	actor                auth.Principal
	requestID, reference string
	proposal             frequencyProposal
	frequencyAction
}

func (s *Service) changeFrequency(ctx context.Context, cmd frequencyCommand) (frequencyChange, error) {
	var out frequencyChange
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		c, err := s.changeFrequencyTx(ctx, tx, cmd)
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, cmd.actor, cmd.requestID, taxTypeRegistrationPurpose, err, &denied)
		}
		out = c
		return nil
	})
	if err != nil {
		return frequencyChange{}, err
	}
	return out, denied
}

func (s *Service) changeFrequencyTx(ctx context.Context, tx pgx.Tx, cmd frequencyCommand) (frequencyChange, error) {
	var c frequencyChange
	var err error
	creating := cmd.reference == ""
	if creating {
		c = frequencyChange{Reference: "frequency-" + strings.ToLower(rand.Text()), Registration: cmd.proposal.Registration,
			Frequency: cmd.proposal.Frequency, Start: cmd.proposal.Start, proposer: string(cmd.actor.ID)}
		cmd.frequencyAction = frequencyAction{Action: proposeCadence, ExpectedRevision: cmd.proposal.ExpectedRevision}
	} else {
		c, err = loadFrequency(ctx, tx, cmd.reference)
		if err != nil {
			return c, err
		}
	}
	data, err := s.loadTypeActionContextByReference(ctx, tx, c.Registration)
	if err != nil {
		return c, err
	}
	now := s.clock.Now().UTC()
	if err := projectFrequency(ctx, tx, &data.reg, localDay(s.pack, now)); err != nil {
		return c, err
	}
	if data.reg.Frequency == "" {
		data.reg.Frequency = s.pack.StandardFrequency(data.reg.Type)
	}
	if creating {
		c.Previous = data.reg.Frequency
	}
	previous := c.State
	if err := s.prepareFrequency(cmd, data, &c); err != nil {
		return c, refuse(c.Registration, data.partyInfo.Office, err)
	}
	if err := s.checkAndReserveFrequency(ctx, tx, data, &c, now); err != nil {
		return c, err
	}
	if err := persistFrequency(ctx, tx, s.openedPeriods, &c, cmd.Start, data.reg.Taxpayer, now); err != nil {
		return c, err
	}
	return c, s.writeHistory(ctx, tx, historyInput{target: c.Reference, revision: c.Revision, action: "frequency_" + cmd.Action,
		actor: cmd.actor.ID, office: data.partyInfo.Office, previous: previous, next: c.State, changed: []string{fieldState, fieldFrequency},
		reason: cmd.Action, purpose: taxTypeRegistrationPurpose, channel: channelForActor(cmd.actor), requestID: cmd.requestID,
		registrationReference: c.Registration, taxpayerReference: data.reg.Taxpayer,
		effectiveDate: c.Effective, filingCadence: c.Frequency,
		metadata: map[string]any{"registration": c.Registration, "guard": c.guard, "start": c.Start, "effective_start": c.Effective}})
}

func persistFrequency(ctx context.Context, tx pgx.Tx, opened OpenedPeriodsPort,
	c *frequencyChange, start, taxpayer string, now time.Time,
) error {
	if err := saveFrequency(ctx, tx, *c, now); err != nil {
		return err
	}
	if c.State == frequencyApproved {
		if start == "" {
			start = c.Start
		}
		if err := applyFrequency(ctx, tx, opened, c, start, now); err != nil {
			return err
		}
	}
	if len(frequencyTransitions[c.State]) == 0 {
		return Release(ctx, tx, taxpayer, c.Reference)
	}
	return nil
}

func (s *Service) prepareFrequency(cmd frequencyCommand, data typeActionContext, c *frequencyChange) error {
	if err := s.authorizeFrequency(cmd.actor, cmd.Action, data.partyInfo, *c); err != nil {
		return err
	}
	revision := c.Revision
	if cmd.reference == "" {
		revision = data.reg.Revision
	}
	if cmd.ExpectedRevision != revision {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "frequency change revision does not match")
	}
	if err := c.transition(cmd.frequencyAction, string(cmd.actor.ID)); err != nil {
		return err
	}
	if err := c.evaluateFrequencyVotes(cmd.Action); err != nil {
		return err
	}
	if cmd.Action == withdrawCadence || cmd.Action == rejectCadence {
		return nil
	}
	if data.reg.State != TypeRegistrationStateActive ||
		data.taxpayer.Status != TaxpayerStatusActive || data.reg.Frequency != c.Previous {
		return domain.NewConflict(domain.ReasonFrequencyConflict, "/frequency_change", "frequency change no longer matches the registration state")
	}
	if c.Previous == c.Frequency {
		return validationError(issueList{{Pointer: frequencyPointer, Reason: sameFrequency, Detail: "frequency is already in effect"}})
	}
	if cmd.Action == approveCadence && cmd.Start != "" {
		return validateFrequencyStart(cmd.Start)
	}
	return validateFrequencyStart(c.Start)
}

func (s *Service) authorizeFrequencyProposer(actor auth.Principal, p partyRecord, c frequencyChange) error {
	if string(actor.ID) != c.proposer {
		return domain.ErrNotFound
	}
	if actor.HasRole(auth.RoleApplicant) && p.Owner == c.proposer {
		return nil
	}
	if actor.HasRole(auth.RoleMaker) && s.assignmentMatches(actor, p.Office, p.segment) {
		return nil
	}
	if actor.HasAnyRole(auth.RoleApplicant, auth.RoleMaker) {
		return domain.ErrNotFound
	}
	return domain.ErrForbidden
}

func (s *Service) authorizeFrequency(actor auth.Principal, action string, p partyRecord, c frequencyChange) error {
	id := string(actor.ID)
	if id == "" {
		return domain.ErrForbidden
	}
	switch action {
	case proposeCadence, reviseCadence, withdrawCadence:
		return s.authorizeFrequencyProposer(actor, p, c)
	case returnCadence, recommendCadence:
		if !actor.HasRole(auth.RoleSupervisor) || (action == returnCadence && id == c.proposer) {
			return domain.ErrForbidden
		}
	case approveCadence, rejectCadence:
		if !actor.HasRole(auth.RoleCommissioner) {
			return domain.ErrForbidden
		}
	default:
		return validationError(issueList{{Pointer: "/action", Reason: reasonInvalidFormat, Detail: "unknown frequency action"}})
	}
	if !s.assignmentMatches(actor, p.Office, p.segment) {
		return domain.ErrNotFound
	}
	return nil
}

func (s *Service) readFrequency(ctx context.Context, actor auth.Principal, requestID, ref string) ([]frequencyChange, error) {
	var out []frequencyChange
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = s.readFrequencyTx(ctx, tx, actor, ref)
		in := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetTypeRegistration, target: ref, reason: "frequency_read"}
		if ref == "" {
			in.target = "frequency_queue"
		}
		if err == nil {
			return s.recordRead(ctx, tx, actor, in)
		}
		var refusalErr refusal
		if !errors.As(err, &refusalErr) {
			return err
		}
		denied = refusalErr.cause
		in.reason = refusalReason(denied)
		return s.recordReadDenied(ctx, tx, actor, in)
	})
	if err != nil {
		return nil, err
	}
	return out, denied
}

func (s *Service) readFrequencyTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, ref string) ([]frequencyChange, error) {
	if ref == "" {
		if !s.validStaffOffice(actor) || !actor.HasAnyRole(auth.RoleCommissioner, auth.RoleSupervisor) {
			return nil, refuse(refusalTargetTypeRegistration, "", domain.ErrForbidden)
		}
		state := frequencyPending
		if actor.HasRole(auth.RoleCommissioner) {
			state = frequencyEscalated
		}
		return frequencyQueue(ctx, tx, string(actor.Office), state)
	}
	c, err := loadFrequency(ctx, tx, ref)
	if err != nil {
		return nil, err
	}
	data, err := s.loadTypeActionContextByReference(ctx, tx, c.Registration)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeFrequencyProposer(actor, data.partyInfo, c); err != nil {
		return nil, refuse(c.Registration, data.partyInfo.Office, err)
	}
	return []frequencyChange{c}, nil
}

func (s *Service) checkAndReserveFrequency(ctx context.Context, tx pgx.Tx, data typeActionContext, c *frequencyChange, now time.Time) error {
	if c.State == frequencyWithdrawn || c.State == frequencyRejected {
		return nil
	}
	p := data.partyInfo
	last, err := lastFrequencyApproval(ctx, tx, c.Registration)
	if err != nil {
		return err
	}
	issues := last.issues(c.Frequency, now, s.pack.FrequencyIntervalDays(data.reg.Type), s.pack)
	if len(issues) > 0 {
		return refuse(c.Registration, p.Office, validationError(issues))
	}
	guard, ok := s.pack.FrequencyDecision(data.reg.Type, c.Previous, c.Frequency)
	if !ok {
		return refuse(c.Registration, p.Office, validationError(issueList{{Pointer: frequencyPointer, Reason: reasonInvalidFormat, Detail: "no frequency guard permits this change"}}))
	}
	// Recheck live eligibility, but only a submission or correction pins a route.
	if c.State == frequencyPending {
		c.guard = guard
		c.Warning = guard.Warning
	}
	profile, _, err := loadPartyProfile(ctx, tx, p.Reference, p.Revision)
	if err != nil {
		return err
	}
	if profile.AnnualTurnover == nil || !s.pack.AllowsFrequencyTurnover(c.guard.Type, c.Frequency, profile.AnnualTurnover.String()) {
		return refuse(c.Registration, p.Office, validationError(issueList{{Pointer: frequencyPointer, Reason: frequencyTurnover, Detail: "declared turnover does not qualify for this frequency"}}))
	}
	if c.Revision != 1 {
		return nil
	}
	err = Reserve(ctx, tx, Reservation{Taxpayer: data.reg.Taxpayer, Registration: c.Registration, HolderKind: ReservationHolderTypeEdit, HolderID: c.Reference}, now)
	if errors.Is(err, ErrReservationConflict) {
		return refuse(c.Registration, p.Office, err)
	}
	return err
}
