package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func (s *Service) loadTypeRegistrationsForTerminal(ctx context.Context, tx pgx.Tx, taxpayer string) ([]TypeRegistration, error) {
	rows, err := tx.Query(ctx,
		typeRegistrationSelect+` WHERE r.taxpayer = $1
		 ORDER BY r.requested_at, r.reference FOR UPDATE OF r`, taxpayer,
	)
	if err != nil {
		return nil, fmt.Errorf("load type registrations for closure: %w", err)
	}
	defer rows.Close()
	out := make([]TypeRegistration, 0)
	for rows.Next() {
		reg, scanErr := scanTypeRegistration(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan type registration for closure: %w", scanErr)
		}
		out = append(out, reg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate type registrations for closure: %w", err)
	}
	return out, nil
}

type terminalTypeInput struct {
	reg       TypeRegistration
	actor     domain.PrincipalID
	office    string
	reason    string
	now       time.Time
	today     string
	requestID string
}

type terminalTypesInput struct {
	taxpayerRef   string
	actor         domain.PrincipalID
	office        string
	closeReason   string
	cancelReason  string
	now           time.Time
	today         string
	requestID     string
	cancelPending bool
}

type terminalApplicationInput struct {
	app       Application
	actor     domain.PrincipalID
	office    string
	reason    string
	now       time.Time
	requestID string
}

type terminalApplicationsInput struct {
	partyRef  string
	actor     domain.PrincipalID
	office    string
	reason    string
	now       time.Time
	requestID string
}

func (s *Service) cancelPendingTypeStatusRequestsForType(ctx context.Context, tx pgx.Tx, in terminalTypeInput) error {
	refs, err := loadPendingTypeStatusRefs(ctx, tx, in.reg.Reference)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if err := s.cancelTypeStatusRequestTx(ctx, tx, in, ref); err != nil {
			return err
		}
	}
	return nil
}

func loadPendingTypeStatusRefs(ctx context.Context, tx pgx.Tx, registration string) ([]string, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference FROM type_registration_status_request
		 WHERE registration = $1 AND decision_state = 'pending'
		 ORDER BY created_at, reference FOR UPDATE`, registration,
	)
	if err != nil {
		return nil, fmt.Errorf("load pending type status requests: %w", err)
	}
	defer rows.Close()
	refs := make([]string, 0)
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, fmt.Errorf("scan pending type status request: %w", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pending type status requests: %w", err)
	}
	return refs, nil
}

func (s *Service) cancelTypeStatusRequestTx(ctx context.Context, tx pgx.Tx, in terminalTypeInput, ref string) error {
	reg, actor, office, reason, now, requestID := in.reg, in.actor, in.office, in.reason, in.now, in.requestID
	updated, err := updateTypeStatusRequestDecision(ctx, tx, ref, TypeStatusRequestCancelled,
		string(actor), reason, now)
	if err != nil {
		return err
	}
	if !updated {
		return nil
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: reg.Reference, revision: reg.Revision, action: ActionTypeStatusCancelled, actor: actor, office: office, previous: reg.State, next: reg.State, changed: []string{}, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelService, requestID: requestID, registrationReference: reg.Reference, taxpayerReference: reg.Taxpayer, effectiveDate: in.today}); err != nil {
		return err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: reg, office: office, action: DecisionStatusCancelled, actor: actor, reason: reason, now: now}); err != nil {
		return err
	}
	statusReq, found, err := loadTypeStatusRequest(ctx, tx, ref, false, s.pack)
	if err != nil {
		return err
	}
	if found && statusReq.ProposedState == TypeStatusProposalClose {
		return updateTypeClosureCaseDecision(ctx, tx, statusReq.Reference,
			TypeStatusRequestCancelled, string(actor), reason, now)
	}
	return nil
}

func (s *Service) closeActiveTypeForTerminal(ctx context.Context, tx pgx.Tx, in terminalTypeInput) error {
	reg, actor, office, reason, now, today, requestID := in.reg, in.actor, in.office, in.reason, in.now, in.today, in.requestID
	if reg.EffectiveStart == "" || today < reg.EffectiveStart {
		return domain.NewConflict(domain.ReasonTypeStartPreventsClosure, "/effective_start", "type registration effective start prevents closure")
	}
	event, ok := TypeRegistrationTransition(reg.State, TypeRegistrationStateClosed)
	if !ok {
		return domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "type registration cannot be closed in its current state")
	}
	updated, err := transitionTypeRegistrationWithEnd(ctx, tx, typeRegistrationEndInput{
		reference: reg.Reference, revision: reg.Revision, fromState: reg.State,
		toState: TypeRegistrationStateClosed, effectiveEnd: today, now: now,
	})
	if err != nil {
		return err
	}
	if !updated {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeRegistrationStateChanged)
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: reg.Reference, revision: reg.Revision, action: event.Action, actor: actor, office: office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelService, requestID: requestID, registrationReference: reg.Reference, taxpayerReference: reg.Taxpayer, effectiveDate: today}); err != nil {
		return err
	}
	return s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: reg, office: office, action: DecisionClosed, actor: actor, reason: reason, now: now})
}

func (s *Service) cancelPendingTypeForTerminal(ctx context.Context, tx pgx.Tx, in terminalTypeInput) error {
	reg, actor, office, reason, now, requestID := in.reg, in.actor, in.office, in.reason, in.now, in.requestID
	event, ok := TypeRegistrationTransition(reg.State, TypeRegistrationStateCancelled)
	if !ok {
		return domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "pending type registration cannot be cancelled in its current state")
	}
	updated, err := transitionTypeRegistrationState(ctx, tx, reg.Reference, reg.Revision,
		reg.State, TypeRegistrationStateCancelled, now)
	if err != nil {
		return err
	}
	if !updated {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeRegistrationStateChanged)
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: reg.Reference, revision: reg.Revision, action: event.Action, actor: actor, office: office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelService, requestID: requestID}); err != nil {
		return err
	}
	return s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: reg, office: office, action: DecisionWithdrawn, actor: actor, reason: reason, now: now})
}

// closeTypesForTerminal applies the terminal parent effect to every type the
// taxpayer holds. Active and suspended types close with today's exclusive end.
// For death, unresolved pending and approved type requests are cancelled too.
func (s *Service) closeTypesForTerminal(ctx context.Context, tx pgx.Tx, in terminalTypesInput) error {
	registrations, err := s.loadTypeRegistrationsForTerminal(ctx, tx, in.taxpayerRef)
	if err != nil {
		return err
	}
	for _, reg := range registrations {
		if err := s.applyTerminalEffectToType(ctx, tx, reg, in); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) applyTerminalEffectToType(ctx context.Context, tx pgx.Tx, reg TypeRegistration,
	in terminalTypesInput) error {
	if err := s.cancelPendingTypeStatusRequestsForType(ctx, tx, terminalTypeInput{reg: reg, actor: in.actor, office: in.office,
		reason: in.cancelReason, now: in.now, today: in.today, requestID: in.requestID}); err != nil {
		return err
	}
	if reg.State == TypeRegistrationStateActive || reg.State == TypeRegistrationStateSuspended {
		return s.closeActiveTypeForTerminal(ctx, tx, terminalTypeInput{reg: reg, actor: in.actor, office: in.office,
			reason: in.closeReason, now: in.now, today: in.today, requestID: in.requestID})
	}
	if in.cancelPending && (reg.State == TypeRegistrationStatePending || reg.State == TypeRegistrationStateApproved) {
		return s.cancelPendingTypeForTerminal(ctx, tx, terminalTypeInput{reg: reg, actor: in.actor, office: in.office,
			reason: in.cancelReason, now: in.now, requestID: in.requestID})
	}
	return nil
}

func (s *Service) cancelTerminalApplication(ctx context.Context, tx pgx.Tx, in terminalApplicationInput) error {
	app, actor, office, reason, now, requestID := in.app, in.actor, in.office, in.reason, in.now, in.requestID
	if s.duplicate != nil {
		if _, err := s.duplicate.ReleaseApplicationTx(ctx, tx, duplicate.TransitionCommand{
			Application: app.Reference, Revision: app.Revision, Reason: reason,
			Actor: actor, Office: office, RequestID: requestID,
		}); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
	}
	updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision,
		fromState: app.State, toState: StateCancelled, holds: nil, now: now})
	if err != nil {
		return err
	}
	if !updated {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged)
	}
	action := ActionWithdrawn
	if event, ok := Transition(app.State, StateCancelled); ok {
		action = event.Action
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: action, actor: actor, office: app.Office, previous: app.State, next: StateCancelled, changed: []string{fieldState}, reason: reason, purpose: purposeDecision, channel: channelService, requestID: requestID}); err != nil {
		return err
	}
	return s.recordDecision(ctx, tx, decisionInput{app: app, action: DecisionWithdrawn, actor: actor, reason: reason, packVersion: app.PackVersion, now: now})
}

// cancelPendingApplicationsForTerminal cancels unfinished local applications
// and amendments on confirmed death while retaining their records and history.
func (s *Service) cancelPendingApplicationsForTerminal(ctx context.Context, tx pgx.Tx, in terminalApplicationsInput) error {
	rows, err := tx.Query(ctx,
		`SELECT reference FROM party_application
		 WHERE party_ref = $1
		   AND state IN ('draft', 'submitted', 'held', 'returned', 'approved')
		 ORDER BY created_at, reference FOR UPDATE`, in.partyRef,
	)
	if err != nil {
		return fmt.Errorf("load pending applications for closure: %w", err)
	}
	refs := make([]string, 0)
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			rows.Close()
			return fmt.Errorf("scan pending application for closure: %w", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate pending applications for closure: %w", err)
	}
	rows.Close()
	for _, ref := range refs {
		app, found, err := loadApplication(ctx, tx, ref, true)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		if err := s.cancelTerminalApplication(ctx, tx, terminalApplicationInput{app: app, actor: in.actor, office: in.office, reason: in.reason, now: in.now, requestID: in.requestID}); err != nil {
			return err
		}
	}
	return nil
}

// archivePartyIdentityForTerminal marks the active identity historical while
// retaining it for exact collision screening and identifier retention.
func (s *Service) archivePartyIdentityForTerminal(ctx context.Context, tx pgx.Tx, partyRef string,
	actor domain.PrincipalID, office, reason, requestID string) error {
	if s.duplicate == nil {
		return nil
	}
	_, err := s.duplicate.ArchivePartyTx(ctx, tx, duplicate.TransitionCommand{
		Party: partyRef, Reason: reason, Actor: actor, Office: office, RequestID: requestID,
	})
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	return nil
}

func terminalClosureReasons(statusReq TaxpayerStatusRequest, status string) (closeReason, cancelReason, archiveReason string) {
	reason := strings.TrimSpace(statusReq.Reason)
	if reason == "" {
		reason = "terminal closure"
	}
	switch status {
	case TaxpayerStatusDeceased:
		closeReason = reason
		cancelReason = "cancelled on confirmed death: " + reason
		archiveReason = "confirmed death: " + reason
	default:
		closeReason = reason
		cancelReason = "cancelled on deregistration: " + reason
		archiveReason = "deregistered: " + reason
	}
	return closeReason, cancelReason, archiveReason
}
