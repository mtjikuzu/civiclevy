package registration

import (
	"context"
	"crypto/rand"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

type accreditationCommand struct {
	actor                         auth.Principal
	requestID, reference, request string
	proposal                      accreditationProposal
}

func (s *Service) changeAccreditation(ctx context.Context, c accreditationCommand) (accreditationChange, error) {
	var out accreditationChange
	var outcome error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			var err error
			out, err = s.changeAccreditationTx(ctx, inner, c)
			return err
		})
		if !isRefusal(err) {
			return err
		}
		return s.handleExecuteRefusal(ctx, tx, c.actor, c.requestID, purposeAccreditation, refuse(c.reference, refusalOffice(c.actor), err), &outcome)
	})
	if err != nil {
		return accreditationChange{}, err
	}
	return out, outcome
}

func (s *Service) prepareAccreditationChange(ctx context.Context, tx pgx.Tx, c accreditationCommand, a accreditationSnapshot) (accreditationChange, error) {
	if c.request == "" {
		if err := s.authorizeTypeStatusMaker(c.actor, partyRecord{Office: a.office, segment: a.segment}); err != nil {
			return accreditationChange{}, err
		}
		c.proposal.Reason = strings.TrimSpace(c.proposal.Reason)
		return accreditationChange{accreditationProposal: c.proposal, maker: c.actor.ID, Reference: "acc-change-" + strings.ToLower(rand.Text())}, nil
	}
	change, err := pendingAccreditationChange(ctx, tx, a.Reference, c.request)
	if err != nil {
		return change, err
	}
	if err := s.authorizeChecker(c.actor, Application{Office: a.office, segment: a.segment}, []domain.PrincipalID{change.maker}); err != nil {
		return change, err
	}
	issues := issueList{}
	revision := parseRevisionValue(c.proposal.Revision, &issues)
	if len(issues) > 0 {
		return change, validationError(issues)
	}
	if revision != a.Revision {
		return change, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "accreditation revision does not match")
	}
	change.Approved = true
	return change, nil
}

func (s *Service) changeAccreditationTx(ctx context.Context, tx pgx.Tx, c accreditationCommand) (accreditationChange, error) {
	a, err := lockAccreditation(ctx, tx, c.reference)
	if err != nil {
		return accreditationChange{}, err
	}
	change, err := s.prepareAccreditationChange(ctx, tx, c, a)
	if err != nil {
		return accreditationChange{}, err
	}
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	a.lastState, a.lastDate, err = latestAccreditationChange(ctx, tx, a.Reference, today)
	if err != nil {
		return accreditationChange{}, err
	}
	if err := a.validateChange(change.accreditationProposal, today); err != nil {
		return accreditationChange{}, err
	}
	if change.Action != "" {
		change.State = accreditationStateActive
	}
	if change.Approved {
		err = s.applyAccreditationChange(ctx, tx, a, change, c.actor.ID, now)
	} else {
		err = insertAccreditationChange(ctx, tx, a, change, now)
	}
	if err != nil {
		return accreditationChange{}, err
	}
	return change, s.writeHistory(ctx, tx, s.accreditationHistory(a, change, c))
}

func (s *Service) accreditationHistory(a accreditationSnapshot, change accreditationChange, c accreditationCommand) historyInput {
	action := change.Action
	if action == "" {
		action = "status"
	}
	event := historyInput{
		target: a.party, revision: a.Revision, action: "accreditation_" + action + "_proposed",
		actor: c.actor.ID, office: a.office,
		taxpayerReference: a.taxpayer, taxType: s.accreditationTaxType(a.Subtype),
		effectiveDate: change.EffectiveDate,
		previous:      a.State, next: a.State, reason: change.Reason, purpose: purposeAccreditation, channel: channelForActor(c.actor), requestID: c.requestID,
		metadata: map[string]any{
			"accreditation": a.Reference, "request": change.Reference, fieldEffectiveDate: change.EffectiveDate,
			"proposed_state": change.State, "maker": change.maker, "pack_version": s.pack.Edition,
		},
	}
	if change.Approved {
		event.action = "accreditation_" + action + "_approved"
		event.next = change.State
		event.revision++
		event.changed = []string{fieldState, "filing_signal"}
	}
	if change.Action != "" {
		event.metadata["old_end_date"] = a.ValidEnd
		event.metadata["new_end_date"] = change.NewEnd
		if change.Approved {
			event.changed = append(event.changed, "valid_end")
		}
	}
	return event
}

func (s *Service) applyAccreditationChange(ctx context.Context, tx pgx.Tx, a accreditationSnapshot, change accreditationChange, checker domain.PrincipalID, now time.Time) error {
	if err := approveAccreditationChange(ctx, tx, a.Reference, change, checker, now); err != nil {
		return err
	}
	if change.State != accreditationStateActive {
		if err := revokeRefund(ctx, tx, a.Reference, change.EffectiveDate, now); err != nil {
			return err
		}
		return restoreFilingSignalsForExemption(ctx, tx, a.party, a.Reference, now)
	}
	if code, programme := strings.CutPrefix(a.Subtype, programmePrefix); programme {
		policy, ok := s.pack.Programmes[code]
		if !ok {
			return domain.NewConflict(domain.ReasonAccreditationProgrammeConflict, "/accreditation", "programme is not configured by the pack")
		}
		return checkProgrammeConflict(ctx, tx, a.party, code, a.Reference, localDay(s.pack, now), policy.Conflicts)
	}
	policy, ok := s.pack.FindAccreditation(a.Subtype)
	if !ok || !policy.ScopeAllowed(a.ExemptionScope) {
		return domain.NewConflict(domain.ReasonAccreditationConflict, "/accreditation", "accreditation scope is not allowed")
	}
	return suppressAccreditationSignals(ctx, tx, a.party, a.Reference, policy.ExemptTaxTypes, now)
}

func (s *Service) accreditationOn(ctx context.Context, actor auth.Principal, requestID, ref, day string) (accreditationStatus, error) {
	var out accreditationStatus
	var outcome error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		in := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: purposeAccreditation, targetKind: purposeAccreditation, target: ref, reason: day}
		a, err := lockAccreditation(ctx, tx, ref)
		switch {
		case !s.canReadAccreditations(actor):
			outcome = domain.ErrForbidden
		case err != nil:
			if !isRefusal(err) {
				return err
			}
			outcome = err
		case !s.assignmentMatches(actor, a.office, a.segment):
			outcome = domain.ErrNotFound
		case !validDay(day):
			outcome = validationError(issueList{{Pointer: "/date", Reason: reasonInvalidFormat, Detail: "expected YYYY-MM-DD"}})
		default:
			state, _, err := latestAccreditationChange(ctx, tx, ref, day)
			if err != nil {
				return err
			}
			a.ValidEnd, err = accreditationEndOn(ctx, tx, a, day)
			if err != nil {
				return err
			}
			out = accreditationStatus{State: a.effectiveState(day, state), Revision: a.Revision}
			return s.recordRead(ctx, tx, actor, in)
		}
		in.reason = refusalReason(outcome)
		return s.recordReadDenied(ctx, tx, actor, in)
	})
	if err != nil {
		return accreditationStatus{}, err
	}
	return out, outcome
}

func (s *Service) canReadAccreditations(actor auth.Principal) bool {
	return actor.ID != "" && actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) && s.assignmentMatches(actor, string(actor.Office), "")
}

func (s *Service) expiryWindow(actor auth.Principal, values []string) (int, error) {
	if !s.canReadAccreditations(actor) {
		return 0, domain.ErrForbidden
	}
	if len(values) == 0 {
		return s.pack.Scheduling.SuspensionExpiryWarningDays, nil
	}
	days, err := strconv.Atoi(values[0])
	if len(values) != 1 || err != nil || days <= 0 {
		return 0, validationError(issueList{{Pointer: "/days", Reason: reasonInvalidValue, Detail: "expected one positive number of days"}})
	}
	return days, nil
}

func (s *Service) expiringAccreditations(ctx context.Context, actor auth.Principal, requestID string, values []string) ([]expiringAccreditation, error) {
	var out []expiringAccreditation
	days, outcome := s.expiryWindow(actor, values)
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		in := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: purposeAccreditation, targetKind: "accreditation_expiry_list", target: string(actor.Office)}
		if outcome != nil {
			in.reason = refusalReason(outcome)
			return s.recordReadDenied(ctx, tx, actor, in)
		}
		today := localDay(s.pack, s.clock.Now())
		rows, err := listExpiringAccreditations(ctx, tx, in.office, today, days, s.visibleSegments(actor))
		if err != nil {
			return err
		}
		for i := range rows {
			rows[i].PartyName = protected.Name(rows[i].PartyName)
		}
		out = rows
		in.reason = "expiry_window_days=" + strconv.Itoa(days)
		return s.recordRead(ctx, tx, actor, in)
	})
	if err != nil {
		return nil, err
	}
	return out, outcome
}
