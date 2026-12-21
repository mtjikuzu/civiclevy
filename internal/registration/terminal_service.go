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

func (s *Service) cancelPendingTypeStatusRequestsForType(ctx context.Context, tx pgx.Tx, reg TypeRegistration,
	actor domain.PrincipalID, office, reason string, now time.Time, requestID string) error {
	refs, err := loadPendingTypeStatusRefs(ctx, tx, reg.Reference)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if err := s.cancelTypeStatusRequestTx(ctx, tx, reg, ref, actor, office, reason, now, requestID); err != nil {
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

func (s *Service) cancelTypeStatusRequestTx(ctx context.Context, tx pgx.Tx, reg TypeRegistration,
	ref string, actor domain.PrincipalID, office, reason string, now time.Time, requestID string) error {
	updated, err := updateTypeStatusRequestDecision(ctx, tx, ref, TypeStatusRequestCancelled,
		string(actor), reason, now)
	if err != nil {
		return err
	}
	if !updated {
		return nil
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: reg.Reference, revision: reg.Revision, action: ActionTypeStatusCancelled, actor: actor, office: office, previous: reg.State, next: reg.State, changed: []string{}, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelService, requestID: requestID}); err != nil {
		return err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: reg, office: office, action: DecisionStatusCancelled, actor: actor, reason: reason, now: now}); err != nil {
		return err
	}
	statusReq, found, err := loadTypeStatusRequest(ctx, tx, ref, false)
	if err != nil {
		return err
	}
	if found && statusReq.ProposedState == TypeStatusProposalClose {
		return updateTypeClosureCaseDecision(ctx, tx, statusReq.Reference,
			TypeStatusRequestCancelled, string(actor), reason, now)
	}
	return nil
}

func (s *Service) closeActiveTypeForTerminal(ctx context.Context, tx pgx.Tx, reg TypeRegistration,
	actor domain.PrincipalID, office, reason string, now time.Time, today, requestID string) error {
	if reg.EffectiveStart == "" || today < reg.EffectiveStart {
		return domain.NewError(domain.CodeConflict, "type registration effective start prevents closure")
	}
	event, ok := TypeRegistrationTransition(reg.State, TypeRegistrationStateClosed)
	if !ok {
		return ErrStateConflict
	}
	updated, err := transitionTypeRegistrationWithEnd(ctx, tx, reg.Reference, reg.Revision,
		reg.State, TypeRegistrationStateClosed, today, now)
	if err != nil {
		return err
	}
	if !updated {
		return ErrStateConflict
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: reg.Reference, revision: reg.Revision, action: event.Action, actor: actor, office: office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelService, requestID: requestID}); err != nil {
		return err
	}
	return s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: reg, office: office, action: DecisionClosed, actor: actor, reason: reason, now: now})
}

func (s *Service) cancelPendingTypeForTerminal(ctx context.Context, tx pgx.Tx, reg TypeRegistration,
	actor domain.PrincipalID, office, reason string, now time.Time, requestID string) error {
	event, ok := TypeRegistrationTransition(reg.State, TypeRegistrationStateCancelled)
	if !ok {
		return ErrStateConflict
	}
	updated, err := transitionTypeRegistrationState(ctx, tx, reg.Reference, reg.Revision,
		reg.State, TypeRegistrationStateCancelled, now)
	if err != nil {
		return err
	}
	if !updated {
		return ErrStateConflict
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: reg.Reference, revision: reg.Revision, action: event.Action, actor: actor, office: office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelService, requestID: requestID}); err != nil {
		return err
	}
	return s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: reg, office: office, action: DecisionWithdrawn, actor: actor, reason: reason, now: now})
}

// closeTypesForTerminal applies the terminal parent effect to every type the
// taxpayer holds. Active and suspended types close with today's exclusive end.
// For death, unresolved pending and approved type requests are cancelled too.
func (s *Service) closeTypesForTerminal(ctx context.Context, tx pgx.Tx, taxpayerRef string,
	actor domain.PrincipalID, office, closeReason, cancelReason string,
	now time.Time, today, requestID string, cancelPending bool) error {
	registrations, err := s.loadTypeRegistrationsForTerminal(ctx, tx, taxpayerRef)
	if err != nil {
		return err
	}
	for _, reg := range registrations {
		if err := s.applyTerminalEffectToType(ctx, tx, reg, actor, office, closeReason,
			cancelReason, now, today, requestID, cancelPending); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) applyTerminalEffectToType(ctx context.Context, tx pgx.Tx, reg TypeRegistration,
	actor domain.PrincipalID, office, closeReason, cancelReason string,
	now time.Time, today, requestID string, cancelPending bool,
) error {
	if err := s.cancelPendingTypeStatusRequestsForType(ctx, tx, reg, actor, office,
		cancelReason, now, requestID); err != nil {
		return err
	}
	if reg.State == TypeRegistrationStateActive || reg.State == TypeRegistrationStateSuspended {
		return s.closeActiveTypeForTerminal(ctx, tx, reg, actor, office,
			closeReason, now, today, requestID)
	}
	if cancelPending && (reg.State == TypeRegistrationStatePending || reg.State == TypeRegistrationStateApproved) {
		return s.cancelPendingTypeForTerminal(ctx, tx, reg, actor, office,
			cancelReason, now, requestID)
	}
	return nil
}

func (s *Service) cancelTerminalApplication(ctx context.Context, tx pgx.Tx, app Application,
	actor domain.PrincipalID, office, reason string, now time.Time, requestID string) error {
	if s.duplicate != nil {
		if _, err := s.duplicate.ReleaseApplicationTx(ctx, tx, duplicate.TransitionCommand{
			Application: app.Reference, Revision: app.Revision, Reason: reason,
			Actor: actor, Office: office, RequestID: requestID,
		}); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
	}
	updated, err := updateApplicationState(ctx, tx, app.Reference, app.Revision, app.State,
		StateCancelled, nil, now)
	if err != nil {
		return err
	}
	if !updated {
		return ErrStateConflict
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
func (s *Service) cancelPendingApplicationsForTerminal(ctx context.Context, tx pgx.Tx, partyRef string,
	actor domain.PrincipalID, office, reason string, now time.Time, requestID string) error {
	rows, err := tx.Query(ctx,
		`SELECT reference FROM party_application
		 WHERE party_ref = $1
		   AND state IN ('draft', 'submitted', 'held', 'returned', 'approved')
		 ORDER BY created_at, reference FOR UPDATE`, partyRef,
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
		if err := s.cancelTerminalApplication(ctx, tx, app, actor, office, reason, now, requestID); err != nil {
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
