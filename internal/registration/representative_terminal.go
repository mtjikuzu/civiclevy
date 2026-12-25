package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type endMandateInput struct {
	m         RepresentativeMandate
	actor     domain.PrincipalID
	office    string
	reason    string
	requestID string
	channel   string
	now       time.Time
}

// endMandateTx moves one open mandate to ended with an explicit reason and
// records the history entry in the caller's transaction. The caller holds the
// mandate's row lock, so a lost update means the state changed underneath it.
func (s *Service) endMandateTx(ctx context.Context, tx pgx.Tx, in endMandateInput) error {
	m := in.m
	event, ok := MandateTransition(m.State, MandateStateEnded)
	if !ok {
		return domain.NewConflict(domain.ReasonMandateStateRefused, pointerMandate, "mandate cannot be ended in its current state")
	}
	previous := m.State
	m.State = MandateStateEnded
	m.EndedBy = string(in.actor)
	m.EndedAt = &in.now
	m.EndReason = in.reason
	updated, err := updateMandateState(ctx, tx, m, m.Revision, previous, in.now)
	if err != nil {
		return err
	}
	if !updated {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "mandate state changed concurrently")
	}
	facts, err := mandateFactsFor(ctx, tx, m, MandateStateEnded)
	if err != nil {
		return err
	}
	return s.writeHistory(ctx, tx, historyInput{target: m.Reference, previousRevision: m.Revision, revision: m.Revision + 1, action: event.Action, actor: in.actor, office: in.office, previous: previous, next: MandateStateEnded, changed: event.ChangedFields, reason: in.reason, purpose: mandatePurpose, channel: in.channel, requestID: in.requestID, mandateEventFacts: facts})
}

type terminalRepresentativeInput struct {
	taxpayerRef             string
	representativePrincipal string
	actor                   domain.PrincipalID
	office                  string
	requestID               string
	now                     time.Time
}

// endRepresentativeRolesForTerminal runs in the closure transaction when a
// taxpayer reaches a terminal status. It withdraws the taxpayer's own roles, so
// their practice numbers are free again, and ends every open mandate in which
// the taxpayer is the client or the representative, with the terminal-party
// reason. Roles are locked before mandates, matching the role-change flow.
func (s *Service) endRepresentativeRolesForTerminal(ctx context.Context, tx pgx.Tx, in terminalRepresentativeInput) error {
	roles, err := loadActiveAgentsForTaxpayer(ctx, tx, in.taxpayerRef)
	if err != nil {
		return err
	}
	for _, role := range roles {
		updated, err := updateAgentState(ctx, tx, role, RepresentativeStateWithdrawn)
		if err != nil {
			return err
		}
		if !updated {
			return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "representative role state changed concurrently")
		}
		if err := s.writeHistory(ctx, tx, historyInput{target: role.Reference, previousRevision: role.Revision, revision: role.Revision + 1, action: ActionRoleClosed, actor: in.actor, office: in.office, previous: role.State, next: RepresentativeStateWithdrawn, changed: []string{fieldState}, reason: roleClosedReasonTerminal, purpose: roleRequestPurpose, channel: channelService, requestID: in.requestID, mandateEventFacts: mandateEventFacts{representativeReference: role.Taxpayer, representativePrincipal: in.representativePrincipal, state: RepresentativeStateWithdrawn}}); err != nil {
			return err
		}
	}
	open, err := loadOpenMandatesForTaxpayer(ctx, tx, in.taxpayerRef)
	if err != nil {
		return err
	}
	for i := range open {
		if err := s.endMandateTx(ctx, tx, endMandateInput{m: open[i], actor: in.actor, office: in.office,
			reason: mandateEndedReason, requestID: in.requestID, channel: channelService, now: in.now}); err != nil {
			return err
		}
	}
	return nil
}
