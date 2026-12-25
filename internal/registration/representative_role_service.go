package registration

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// roleChangeScope names the taxpayer and role a role-change request addresses.
type roleChangeScope struct {
	partyInfo partyRecord
	taxpayer  TaxpayerSummary
}

type roleProposalInput struct {
	actor                 auth.Principal
	requestID, tin, agent string
	req                   RepresentativeRoleChangeRequest
	now                   time.Time
}

type roleDecisionInput struct {
	actor     auth.Principal
	requestID string
	tin       string
	agent     string
	request   string
	req       RepresentativeRoleDecisionRequest
	approve   bool
	now       time.Time
}

// ProposeRepresentativeRoleChange lets a maker propose suspending, reinstating
// or withdrawing a representative role. Nothing changes until an independent
// checker approves the request.
func (s *Service) ProposeRepresentativeRoleChange(ctx context.Context, actor auth.Principal, requestID, tin, agent string,
	req RepresentativeRoleChangeRequest) (RepresentativeRoleChange, error) {
	now := s.clock.Now().UTC()
	return s.runRoleRequest(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (RepresentativeRoleChange, error) {
		return s.proposeRoleChangeCore(ctx, tx, roleProposalInput{
			actor: actor, requestID: requestID, tin: tin, agent: agent, req: req, now: now,
		})
	})
}

// ApproveRepresentativeRoleChange lets an independent checker apply a pending
// role change. A withdrawal ends every open mandate of the role in the same
// transaction.
func (s *Service) ApproveRepresentativeRoleChange(ctx context.Context, actor auth.Principal, requestID, tin, agent, request string,
	req RepresentativeRoleDecisionRequest) (RepresentativeRoleChange, error) {
	return s.decideRoleChange(ctx, roleDecisionInput{actor: actor, requestID: requestID, tin: tin, agent: agent,
		request: request, req: req, approve: true, now: s.clock.Now().UTC()})
}

// RejectRepresentativeRoleChange lets an independent checker refuse a pending
// role change with a reason, leaving the role as it was.
func (s *Service) RejectRepresentativeRoleChange(ctx context.Context, actor auth.Principal, requestID, tin, agent, request string,
	req RepresentativeRoleDecisionRequest) (RepresentativeRoleChange, error) {
	return s.decideRoleChange(ctx, roleDecisionInput{actor: actor, requestID: requestID, tin: tin, agent: agent,
		request: request, req: req, approve: false, now: s.clock.Now().UTC()})
}

func (s *Service) decideRoleChange(ctx context.Context, in roleDecisionInput) (RepresentativeRoleChange, error) {
	return s.runRoleRequest(ctx, in.actor, in.requestID, func(ctx context.Context, tx pgx.Tx) (RepresentativeRoleChange, error) {
		return s.decideRoleChangeCore(ctx, tx, in)
	})
}

// runRoleRequest runs one role-change use case in a transaction. A refusal is
// audited and returned as the outcome without rolling back the audit record.
func (s *Service) runRoleRequest(ctx context.Context, actor auth.Principal, requestID string,
	fn func(context.Context, pgx.Tx) (RepresentativeRoleChange, error)) (RepresentativeRoleChange, error) {
	var out RepresentativeRoleChange
	var outcomeErr error
	err := s.store.WithTx(api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID), func(ctx context.Context, tx pgx.Tx) error {
		change, err := fn(ctx, tx)
		if err == nil {
			out = change
			return nil
		}
		var ref refusal
		if !errors.As(err, &ref) {
			return err
		}
		if !ref.skipAudit {
			office := ref.office
			if office == "" {
				office = refusalOffice(actor)
			}
			if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: roleRequestPurpose, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	if outcomeErr != nil {
		return RepresentativeRoleChange{}, outcomeErr
	}
	return out, nil
}

func (s *Service) loadRoleChangeScope(ctx context.Context, tx pgx.Tx, actor auth.Principal, tin string) (roleChangeScope, error) {
	if actor.ID == "" {
		return roleChangeScope{}, refuse(refusalTargetRoleRequest, "", domain.ErrForbidden)
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return roleChangeScope{}, err
	}
	if !found {
		return roleChangeScope{}, refuse(refusalTargetRoleRequest, refusalOffice(actor), domain.ErrNotFound)
	}
	return roleChangeScope{partyInfo: partyInfo, taxpayer: taxpayer}, nil
}

// lockRoleOfTaxpayer locks the named role and requires that the taxpayer holds it.
func lockRoleOfTaxpayer(ctx context.Context, tx pgx.Tx, scope roleChangeScope, agentRef string) (RepresentativeAgent, error) {
	agent, found, err := loadAgentForUpdate(ctx, tx, agentRef)
	if err != nil {
		return RepresentativeAgent{}, err
	}
	if !found || agent.Taxpayer != scope.taxpayer.Reference {
		return RepresentativeAgent{}, refuse(scope.partyInfo.Reference, scope.partyInfo.Office, domain.ErrNotFound)
	}
	return agent, nil
}

func parseRoleChangeRequest(req RepresentativeRoleChangeRequest) (string, string, error) {
	issues := issueList{}
	proposed := strings.TrimSpace(req.ProposedState)
	switch proposed {
	case RepresentativeStateVerified, RepresentativeStateSuspended, RepresentativeStateWithdrawn:
	case "":
		issues.add(pointerProposedState, reasonMissing, "proposed_state is required")
	default:
		issues.add(pointerProposedState, reasonRoleStateInvalid,
			"proposed_state must be verified (reinstate), suspended or withdrawn")
	}
	reason := strings.TrimSpace(parseRequiredReason(req.Reason, &issues))
	if len(issues) > 0 {
		return "", "", validationError(issues)
	}
	return proposed, reason, nil
}

func (s *Service) proposeRoleChangeCore(ctx context.Context, tx pgx.Tx, in roleProposalInput) (RepresentativeRoleChange, error) {
	scope, err := s.loadRoleChangeScope(ctx, tx, in.actor, in.tin)
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	partyInfo := scope.partyInfo
	if err := s.authorizeTypeStatusMaker(in.actor, partyInfo); err != nil {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, err)
	}
	agent, err := lockRoleOfTaxpayer(ctx, tx, scope, strings.TrimSpace(in.agent))
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	proposed, reason, err := parseRoleChangeRequest(in.req)
	if err != nil {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, err)
	}
	if _, ok := RoleTransition(agent.State, proposed); !ok {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, domain.NewConflict(domain.ReasonRoleChangeRefused, "/proposed_state", "representative role cannot make this transition"))
	}
	if pending, err := loadRolePendingRequest(ctx, tx, agent.Reference); err != nil {
		return RepresentativeRoleChange{}, err
	} else if pending {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonRoleChangePending, "/role_change", "a role change request is already pending"))
	}
	change := RepresentativeRoleChange{
		Reference: roleRequestReference(), Agent: agent.Reference, Taxpayer: scope.taxpayer.Reference,
		TIN: scope.taxpayer.TIN, Kind: agent.Kind, PreviousState: agent.State, ProposedState: proposed,
		AgentState: agent.State, Reason: reason, ProposedBy: string(in.actor.ID), ProposedAt: in.now,
		DecisionState: RoleRequestPending, Revision: 1, CreatedAt: in.now,
	}
	if err := insertRoleRequest(ctx, tx, change); err != nil {
		return RepresentativeRoleChange{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: agent.Reference, revision: agent.Revision, action: ActionRoleChangeProposed, actor: in.actor.ID, office: partyInfo.Office, previous: agent.State, next: agent.State, changed: []string{}, reason: reason, purpose: roleRequestPurpose, channel: channelForActor(in.actor), requestID: in.requestID}); err != nil {
		return RepresentativeRoleChange{}, err
	}
	return change, nil
}

func (s *Service) decideRoleChangeCore(ctx context.Context, tx pgx.Tx, in roleDecisionInput) (RepresentativeRoleChange, error) {
	actor := in.actor
	scope, err := s.loadRoleChangeScope(ctx, tx, actor, in.tin)
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	partyInfo := scope.partyInfo
	change, found, err := loadRoleRequest(ctx, tx, strings.TrimSpace(in.request), true)
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	if !found || change.Taxpayer != scope.taxpayer.Reference || change.Agent != strings.TrimSpace(in.agent) {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, domain.ErrNotFound)
	}
	if err := s.authorizeChecker(actor, Application{Office: partyInfo.Office, segment: partyInfo.segment},
		[]domain.PrincipalID{domain.PrincipalID(change.ProposedBy)}); err != nil {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, err)
	}
	if change.DecisionState != RoleRequestPending {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, domain.NewConflict(domain.ReasonRoleChangeRefused, "/role_change", "role change request is no longer pending"))
	}
	issues := issueList{}
	var reason string
	if in.approve {
		reason = strings.TrimSpace(parseOptionalReason(in.req.Reason, &issues))
	} else {
		reason = strings.TrimSpace(parseRequiredReason(in.req.Reason, &issues))
	}
	if len(issues) > 0 {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, validationError(issues))
	}
	agent, err := lockRoleOfTaxpayer(ctx, tx, scope, change.Agent)
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	if !in.approve {
		return s.rejectRoleChange(ctx, tx, in, change, agent, reason)
	}
	return s.approveRoleChange(ctx, tx, in, change, agent, scope, reason)
}

func (s *Service) rejectRoleChange(ctx context.Context, tx pgx.Tx, in roleDecisionInput,
	change RepresentativeRoleChange, agent RepresentativeAgent, reason string) (RepresentativeRoleChange, error) {
	partyInfo, err := s.rolePartyForHistory(ctx, tx, change)
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	decided, err := decideRoleRequest(ctx, tx, roleRequestDecision{reference: change.Reference, revision: change.Revision,
		decisionState: RoleRequestRejected, decidedBy: string(in.actor.ID), reason: reason, now: in.now})
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	if !decided {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "role change request changed concurrently"))
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: agent.Reference, revision: agent.Revision, action: ActionRoleChangeRejected, actor: in.actor.ID, office: partyInfo.Office, previous: agent.State, next: agent.State, changed: []string{}, reason: reason, purpose: roleRequestPurpose, channel: channelForActor(in.actor), requestID: in.requestID}); err != nil {
		return RepresentativeRoleChange{}, err
	}
	return s.reloadRoleChange(ctx, tx, change.Reference)
}

func (s *Service) approveRoleChange(ctx context.Context, tx pgx.Tx, in roleDecisionInput,
	change RepresentativeRoleChange, agent RepresentativeAgent, scope roleChangeScope, reason string) (RepresentativeRoleChange, error) {
	partyInfo := scope.partyInfo
	action, ok := RoleTransition(agent.State, change.ProposedState)
	if !ok || agent.State != change.PreviousState {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "representative role or role change state changed"))
	}
	if change.ProposedState == RepresentativeStateVerified && scope.taxpayer.Status != TaxpayerStatusActive {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonTaxpayerNotActive, "/taxpayer", "taxpayer is not active"))
	}
	updated, err := updateAgentState(ctx, tx, agent, change.ProposedState)
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	if !updated {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "representative role state changed concurrently"))
	}
	ended := 0
	if change.ProposedState == RepresentativeStateWithdrawn {
		ended, err = s.endMandatesOfRole(ctx, tx, agent, in, partyInfo.Office)
		if err != nil {
			return RepresentativeRoleChange{}, err
		}
	}
	decided, err := decideRoleRequest(ctx, tx, roleRequestDecision{reference: change.Reference, revision: change.Revision,
		decisionState: RoleRequestApproved, decidedBy: string(in.actor.ID), reason: reason, endedMandates: ended, now: in.now})
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	if !decided {
		return RepresentativeRoleChange{}, refuse(partyInfo.Reference, partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "role change request changed concurrently"))
	}
	historyReason := change.Reason
	if reason != "" {
		historyReason = change.Reason + ": " + reason
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: agent.Reference, previousRevision: agent.Revision, revision: agent.Revision + 1, action: action, actor: in.actor.ID, office: partyInfo.Office, previous: agent.State, next: change.ProposedState, changed: []string{fieldState}, reason: historyReason, purpose: roleRequestPurpose, channel: channelForActor(in.actor), requestID: in.requestID, mandateEventFacts: mandateEventFacts{representativeReference: agent.Taxpayer, representativePrincipal: partyInfo.Owner, state: change.ProposedState}}); err != nil {
		return RepresentativeRoleChange{}, err
	}
	return s.reloadRoleChange(ctx, tx, change.Reference)
}

func (s *Service) rolePartyForHistory(ctx context.Context, tx pgx.Tx, change RepresentativeRoleChange) (partyRecord, error) {
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, change.Taxpayer)
	if err != nil {
		return partyRecord{}, err
	}
	if !found {
		return partyRecord{}, refuse(refusalTargetRoleRequest, "", domain.ErrNotFound)
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, taxpayer.Party, false)
	if err != nil {
		return partyRecord{}, err
	}
	if !found {
		return partyRecord{}, refuse(refusalTargetRoleRequest, "", domain.ErrNotFound)
	}
	return partyInfo, nil
}

func (s *Service) reloadRoleChange(ctx context.Context, tx pgx.Tx, reference string) (RepresentativeRoleChange, error) {
	change, found, err := loadRoleRequest(ctx, tx, reference, false)
	if err != nil {
		return RepresentativeRoleChange{}, err
	}
	if !found {
		return RepresentativeRoleChange{}, refuse(refusalTargetRoleRequest, "", domain.ErrNotFound)
	}
	return change, nil
}

// endMandatesOfRole ends every offered or accepted mandate that names the role
// and returns how many it ended. The caller holds the role's row lock.
func (s *Service) endMandatesOfRole(ctx context.Context, tx pgx.Tx, agent RepresentativeAgent,
	in roleDecisionInput, office string) (int, error) {
	open, err := loadOpenMandatesForAgent(ctx, tx, agent.Reference)
	if err != nil {
		return 0, err
	}
	for i := range open {
		if err := s.endMandateTx(ctx, tx, endMandateInput{m: open[i], actor: in.actor.ID, office: office,
			reason: mandateRoleWithdrawnReason, requestID: in.requestID, channel: channelForActor(in.actor), now: in.now}); err != nil {
			return 0, err
		}
	}
	return len(open), nil
}
