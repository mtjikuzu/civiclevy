package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const defaultSuspensionTaskSLADays = 2

// suspensionDetailPackVersion is the check detail key recording the country
// pack edition whose thresholds produced the outcome.
const suspensionDetailPackVersion = "pack_version"

func suspensionCaseReference() string {
	return "suspcase-" + strings.ToLower(rand.Text())
}

// OpenSuspensionCase is supervisor approval of a suspension request for one
// active tax type. It opens a pending case bound to that single tax type,
// which locks conflicting maintenance and transfers until the case closes.
func (s *Service) OpenSuspensionCase(ctx context.Context, actor auth.Principal, requestID, tin, reference string,
	req SuspensionCaseRequest) (SuspensionCase, error) {
	if s.store == nil {
		return SuspensionCase{}, fmt.Errorf("open suspension case: store unavailable")
	}
	now := s.clock.Now().UTC()
	startDate := suspensionToday(now)
	var out SuspensionCase
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		data, parsed, err := s.validateSuspensionCaseRequestTx(ctx, tx, actor, tin, reference, req, startDate)
		if err != nil {
			return err
		}
		c := newSuspensionCase(actor, data, parsed, startDate, now)
		if err := s.insertSuspensionCaseWithHistoryTx(ctx, tx, actor, requestID, data, parsed, c); err != nil {
			return err
		}
		out = c
		return nil
	})
	if err != nil {
		return SuspensionCase{}, unwrapRefusal(err)
	}
	return out, nil
}

// validateSuspensionCaseRequestTx loads the registration, authorizes the actor,
// parses the request and checks revision, state and pending-case guards.
func (s *Service) validateSuspensionCaseRequestTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	tin, reference string, req SuspensionCaseRequest, startDate string,
) (typeActionContext, parsedSuspensionRequest, error) {
	data, err := s.loadTypeActionContext(ctx, tx, tin, reference)
	if err != nil {
		return typeActionContext{}, parsedSuspensionRequest{}, err
	}
	if err := s.authorizeSuspensionChecker(ctx, tx, actor, data); err != nil {
		return typeActionContext{}, parsedSuspensionRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if err := s.checkTypeMove(data, TypeStatusProposalSuspended); err != nil {
		return typeActionContext{}, parsedSuspensionRequest{}, err
	}
	parsed, err := parseSuspensionCaseRequest(req, startDate, s.pack)
	if err != nil {
		return typeActionContext{}, parsedSuspensionRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if req.Revision != nil && *req.Revision != data.reg.Revision {
		return typeActionContext{}, parsedSuspensionRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
	}
	if data.reg.State != TypeRegistrationStateActive {
		return typeActionContext{}, parsedSuspensionRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
	}
	pending, err := pendingSuspensionCaseForRegistration(ctx, tx, data.reg.Reference)
	if err != nil {
		return typeActionContext{}, parsedSuspensionRequest{}, err
	}
	if pending != "" {
		return typeActionContext{}, parsedSuspensionRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office,
			&SuspensionLockedError{TaxType: data.reg.Type, CaseReference: pending, Operation: TaxTypeOperationMaintenance})
	}
	return data, parsed, nil
}

func newSuspensionCase(actor auth.Principal, data typeActionContext, parsed parsedSuspensionRequest,
	startDate string, now time.Time,
) SuspensionCase {
	return SuspensionCase{
		Reference: suspensionCaseReference(), Registration: data.reg.Reference,
		Taxpayer: data.taxpayer.Reference, TaxType: data.reg.Type,
		State: SuspensionCaseStateOpened, Revision: 1,
		Supervisor: string(actor.ID), Reason: parsed.Reason,
		ReasonCode: parsed.ReasonCode, StartDate: startDate,
		EndDate: parsed.EndDate, EvidenceReferences: parsed.EvidenceReferences,
		CreatedAt: now, UpdatedAt: now, Checks: []SuspensionCheck{},
	}
}

func (s *Service) insertSuspensionCaseWithHistoryTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, data typeActionContext, parsed parsedSuspensionRequest,
	c SuspensionCase,
) error {
	if err := insertSuspensionCase(ctx, tx, c); err != nil {
		if isUniqueViolation(err) || isSuspensionLockViolation(err) {
			return refuse(data.partyInfo.Reference, data.partyInfo.Office,
				&SuspensionLockedError{TaxType: data.reg.Type, Operation: TaxTypeOperationMaintenance})
		}
		return err
	}
	if err := Reserve(ctx, tx, Reservation{
		Taxpayer: data.taxpayer.Reference, Registration: data.reg.Reference,
		HolderKind: ReservationHolderSuspension, HolderID: c.Reference,
	}, c.CreatedAt); err != nil {
		if errors.Is(err, ErrReservationConflict) {
			return refuse(data.partyInfo.Reference, data.partyInfo.Office, reserveConflict(err))
		}
		return err
	}
	if err := s.recordOpenedCase(ctx, tx, actor, requestID, c); err != nil {
		return err
	}
	return s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: ActionSuspensionCaseOpened, actor: actor.ID, office: data.partyInfo.Office, previous: data.reg.State, next: data.reg.State, changed: []string{fieldSuspensionCase}, reason: parsed.Reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: requestID})
}

// EvaluateSuspensionCaseChecks queries all three local adapters, records each
// outcome and timestamp on the case, routes balances, escalates overdue
// unposted returns and sets the case cleared or blocked.
func (s *Service) EvaluateSuspensionCaseChecks(ctx context.Context, actor auth.Principal, requestID,
	reference string) (SuspensionCase, error) {
	if s.store == nil {
		return SuspensionCase{}, fmt.Errorf("evaluate suspension checks: store unavailable")
	}
	now := s.clock.Now().UTC()
	var out SuspensionCase
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		c, found, err := loadSuspensionCase(ctx, tx, reference, true)
		if err != nil {
			return err
		}
		if !found {
			return &SuspensionCaseNotFoundError{Reference: reference}
		}
		if IsTerminalSuspensionCaseState(c.State) {
			return &SuspensionCaseClosedError{Reference: c.Reference, State: c.State}
		}
		data, err := loadSuspensionContext(ctx, tx, c, false)
		if err != nil {
			return err
		}
		if err := s.authorizeSuspensionEvaluator(actor, data.partyInfo); err != nil {
			return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
		}
		evaluated, err := s.applySuspensionCaseEvaluationTx(ctx, tx, actor, requestID, c, data, now)
		if err != nil {
			return err
		}
		out = evaluated
		return nil
	})
	if err != nil {
		return SuspensionCase{}, unwrapRefusal(err)
	}
	return out, nil
}

func (s *Service) applySuspensionCaseEvaluationTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, c SuspensionCase, data typeActionContext,
	now time.Time) (SuspensionCase, error) {
	checks, err := s.evaluateSuspensionChecksTx(ctx, tx, actor, requestID, &c, data, now)
	if err != nil {
		return SuspensionCase{}, err
	}
	c.Checks = checks
	if err := s.advanceChecks(ctx, tx, actor, requestID, &c, now); err != nil {
		return SuspensionCase{}, err
	}
	return c, nil
}

func (s *Service) evaluateSuspensionChecksTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, c *SuspensionCase, data typeActionContext, now time.Time) ([]SuspensionCheck, error) {
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID)
	openCheck, err := s.evaluateOpenCasesCheck(ctx, c, data)
	if err != nil {
		return nil, err
	}
	unpostedCheck, err := s.evaluateUnpostedReturnsCheck(ctx, tx, actor, requestID, c, data, now)
	if err != nil {
		return nil, err
	}
	balanceCheck, err := s.evaluateBalancesCheckFor(ctx, tx, actor, requestID, c, data, now)
	if err != nil {
		return nil, err
	}
	checks := []SuspensionCheck{openCheck, unpostedCheck, balanceCheck}
	evaluatedAt := now
	for i := range checks {
		checks[i].EvaluatedAt = &evaluatedAt
		if err := upsertSuspensionCheck(ctx, tx, c.Reference, checks[i], now); err != nil {
			return nil, err
		}
	}
	return checks, nil
}

func (s *Service) evaluateOpenCasesCheck(ctx context.Context, c *SuspensionCase,
	data typeActionContext) (SuspensionCheck, error) {
	if s.openCases == nil {
		return SuspensionCheck{}, fmt.Errorf("open cases adapter unavailable")
	}
	items, err := s.openCases.OpenCases(ctx, OpenCasesQuery{
		Taxpayer: data.taxpayer.Reference, TIN: data.taxpayer.TIN, TaxType: c.TaxType,
	})
	if err != nil {
		return SuspensionCheck{}, err
	}
	refs := make([]string, 0, len(items))
	for _, item := range items {
		if item.State == TypeRegistrationStateClosed {
			continue
		}
		refs = append(refs, item.Reference)
	}
	sort.Strings(refs)
	outcome := SuspensionCheckPassed
	if len(refs) > 0 {
		outcome = SuspensionCheckFailed
	}
	return SuspensionCheck{
		Kind: SuspensionCheckOpenCases, Outcome: outcome,
		Detail: map[string]any{"references": refs},
	}, nil
}

func (s *Service) evaluateUnpostedReturnsCheck(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, c *SuspensionCase, data typeActionContext, now time.Time) (SuspensionCheck, error) {
	if s.unpostedReturns == nil {
		return SuspensionCheck{}, fmt.Errorf("unposted returns adapter unavailable")
	}
	items, err := s.unpostedReturns.UnpostedReturns(ctx, UnpostedReturnsQuery{
		Taxpayer: data.taxpayer.Reference, TIN: data.taxpayer.TIN, TaxType: c.TaxType,
	})
	if err != nil {
		return SuspensionCheck{}, err
	}
	escalationDays, err := s.unpostedReturnEscalationDays()
	if err != nil {
		return SuspensionCheck{}, err
	}
	obligations := make([]string, 0, len(items))
	escalated := make([]string, 0)
	for i, item := range items {
		if item.Processed {
			continue
		}
		obligation := item.Obligation
		if obligation == "" {
			obligation = fmt.Sprintf("unposted-%d", i)
		}
		obligations = append(obligations, obligation)
		cmd := suspensionNoticeCommand{
			Actor: actor, RequestID: requestID, Case: c, Data: data,
			Obligation: obligation, Now: now,
		}
		if err := s.recordReturnOfficerNotification(ctx, tx, cmd); err != nil {
			return SuspensionCheck{}, err
		}
		if !ExceedsBusinessDays(item.UnpostedAt, now, escalationDays, s.holidays) {
			continue
		}
		escalated = append(escalated, obligation)
		if err := s.appendReturnEscalationNotice(ctx, tx, cmd); err != nil {
			return SuspensionCheck{}, err
		}
	}
	sort.Strings(obligations)
	sort.Strings(escalated)
	outcome := SuspensionCheckPassed
	switch {
	case len(escalated) > 0:
		outcome = SuspensionCheckEscalated
	case len(obligations) > 0:
		outcome = SuspensionCheckFailed
	}
	return SuspensionCheck{
		Kind: SuspensionCheckUnpostedReturns, Outcome: outcome,
		Detail: map[string]any{
			"obligations":               obligations,
			"escalated":                 escalated,
			"escalation_business_days":  escalationDays,
			suspensionDetailPackVersion: s.pack.Edition,
		},
	}, nil
}

type suspensionNoticeCommand struct {
	Actor      auth.Principal
	RequestID  string
	Case       *SuspensionCase
	Data       typeActionContext
	Obligation string
	Now        time.Time
}

func (s *Service) recordReturnOfficerNotification(ctx context.Context, tx pgx.Tx,
	cmd suspensionNoticeCommand) error {
	c := cmd.Case
	if err := s.recordSuspensionTask(ctx, tx, suspensionTaskRoute{
		ClearanceReference: "sc-return-" + c.Reference + "-" + cmd.Obligation,
		CaseReference:      c.Reference,
		RetryKey:           "suspension_return_officer:" + cmd.Obligation,
		Destination:        SuspensionTaskDestinationReturnOfficer,
		Action:             SuspensionTaskActionPostReturn,
		Deadline:           cmd.Now.Add(time.Duration(s.suspensionTaskSLADays()) * 24 * time.Hour),
		Now:                cmd.Now,
	}); err != nil {
		return err
	}
	_, err := outbox.AppendSuspensionNotice(ctx, tx, outbox.SuspensionNotice{
		CaseReference: c.Reference,
		Registration:  c.Registration,
		TaxType:       c.TaxType,
		Recipient:     SuspensionRecipientReturnOfficer,
		Kind:          outbox.ActionSuspensionReturnOfficer,
		Reference:     cmd.Obligation,
		Reason:        "unposted_return_first_detection",
		Actor:         string(cmd.Actor.ID),
		Office:        officeOr(cmd.Data.partyInfo.Office, fallbackOffice),
		RequestID:     cmd.RequestID,
		Time:          cmd.Now,
	})
	return err
}

func (s *Service) appendReturnEscalationNotice(ctx context.Context, tx pgx.Tx,
	cmd suspensionNoticeCommand) error {
	c := cmd.Case
	if err := s.recordSuspensionTask(ctx, tx, suspensionTaskRoute{
		ClearanceReference: "sc-escalate-" + c.Reference + "-" + cmd.Obligation,
		CaseReference:      c.Reference,
		RetryKey:           "suspension_return_escalation:" + cmd.Obligation,
		Destination:        SuspensionTaskDestinationManager,
		Action:             SuspensionTaskActionReturnEscalation,
		Deadline:           cmd.Now.Add(time.Duration(s.suspensionTaskSLADays()) * 24 * time.Hour),
		Now:                cmd.Now,
	}); err != nil {
		return err
	}
	_, err := outbox.AppendSuspensionNotice(ctx, tx, outbox.SuspensionNotice{
		CaseReference: c.Reference,
		Registration:  c.Registration,
		TaxType:       c.TaxType,
		Recipient:     SuspensionRecipientProcessingManager,
		Kind:          outbox.ActionSuspensionReturnEscalated,
		Reference:     cmd.Obligation,
		Reason:        "unposted_return_over_2_business_days",
		Actor:         string(cmd.Actor.ID),
		Office:        cmd.Data.partyInfo.Office,
		RequestID:     cmd.RequestID,
		Time:          cmd.Now,
	})
	return err
}

func (s *Service) evaluateBalancesCheck(ctx context.Context, tx pgx.Tx, c *SuspensionCase,
	data typeActionContext, now time.Time) (SuspensionCheck, error) {
	return s.evaluateBalancesCheckFor(ctx, tx, auth.Principal{}, "", c, data, now)
}

func (s *Service) evaluateBalancesCheckFor(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, c *SuspensionCase, data typeActionContext, now time.Time) (SuspensionCheck, error) {
	q := s.balanceQuery(c.Registration, c.TaxType, now)
	balance, err := s.readBalance(ctx, tx, q)
	if err != nil {
		detail, _ := q.failure(err)
		return SuspensionCheck{Kind: SuspensionCheckBalances, Outcome: SuspensionCheckFailed, Detail: detail}, nil
	}
	decision, enforcementDays, err := s.decideSuspensionBalanceRoute(balance, now)
	if err != nil {
		return SuspensionCheck{}, err
	}
	detail := BalanceSummary(balance)
	outcome := SuspensionCheckPassed
	if decision.Route != "" {
		if err := s.recordBalanceRouteTask(ctx, tx, c, decision, now); err != nil {
			return SuspensionCheck{}, err
		}
		detail["route"] = decision.Route
		detail["destination"] = decision.Destination
		detail["action"] = decision.Action
		if balance.Kind == BalanceKindDebit && balance.Unpaid {
			if err := s.appendSuspensionDebitOwnerNotice(ctx, tx, actor, requestID, c, data, now); err != nil {
				return SuspensionCheck{}, err
			}
		}
	}
	if decision.Escalated {
		if err := s.recordUnpaidDebitEnforcementTask(ctx, tx, c, now); err != nil {
			return SuspensionCheck{}, err
		}
		s.recordEnforcementProvenance(detail, enforcementDays)
		outcome = SuspensionCheckEscalated
	}
	return SuspensionCheck{
		Kind: SuspensionCheckBalances, Outcome: outcome, Detail: detail,
	}, nil
}

// decideSuspensionBalanceRoute routes a balance using the pack enforcement
// threshold and returns that threshold for provenance.
func (s *Service) decideSuspensionBalanceRoute(balance TaxTypeBalance, now time.Time) (BalanceRouteDecision, int, error) {
	days, err := s.debitEnforcementDays()
	if err != nil {
		return BalanceRouteDecision{}, 0, err
	}
	decision, err := DecideBalanceRoute(balance, now.Format("2006-01-02"), days)
	return decision, days, err
}

// recordEnforcementProvenance stamps the check detail with the threshold and
// pack edition that routed enforcement, so later pack edits do not rewrite
// why the task exists.
func (s *Service) recordEnforcementProvenance(detail map[string]any, enforcementDays int) {
	detail["enforcement"] = true
	detail["enforcement_days"] = enforcementDays
	detail[suspensionDetailPackVersion] = s.pack.Edition
	detail["enforcement_route"] = SuspensionRouteEnforcement
}

func (s *Service) appendSuspensionDebitOwnerNotice(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, c *SuspensionCase, data typeActionContext, now time.Time) error {
	recipient := strings.TrimSpace(data.partyInfo.Owner)
	if recipient == "" {
		recipient = c.Taxpayer
	}
	if recipient == "" {
		return fmt.Errorf("suspension debit owner unavailable for case %s", c.Reference)
	}
	_, err := outbox.AppendSuspensionNotice(ctx, tx, outbox.SuspensionNotice{
		CaseReference: c.Reference,
		Registration:  c.Registration,
		TaxType:       c.TaxType,
		Recipient:     recipient,
		Kind:          outbox.ActionSuspensionPaymentNotice,
		Reference:     c.TaxType,
		Reason:        "unpaid_debit",
		Actor:         string(actor.ID),
		Office:        officeOr(data.partyInfo.Office, fallbackOffice),
		RequestID:     requestID,
		Time:          now,
	})
	return err
}

func (s *Service) recordBalanceRouteTask(ctx context.Context, tx pgx.Tx, c *SuspensionCase,
	decision BalanceRouteDecision, now time.Time) error {
	return s.recordSuspensionTask(ctx, tx, suspensionTaskRoute{
		ClearanceReference: "sc-route-" + c.Reference + "-" + decision.Route,
		CaseReference:      c.Reference,
		RetryKey:           "suspension-route:" + c.Reference + ":" + decision.Route,
		Destination:        decision.Destination,
		Action:             decision.Action,
		Deadline:           now.Add(time.Duration(s.suspensionTaskSLADays()) * 24 * time.Hour),
		Now:                now,
	})
}

func (s *Service) recordUnpaidDebitEnforcementTask(ctx context.Context, tx pgx.Tx, c *SuspensionCase,
	now time.Time) error {
	return s.recordSuspensionTask(ctx, tx, suspensionTaskRoute{
		ClearanceReference: "sc-enforce-" + c.Reference,
		CaseReference:      c.Reference,
		RetryKey:           "unpaid-debit-30d",
		Destination:        SuspensionTaskDestinationEnforcement,
		Action:             SuspensionTaskActionEnforcement,
		Deadline:           now.Add(time.Duration(s.suspensionTaskSLADays()) * 24 * time.Hour),
		Now:                now,
	})
}

// unpostedReturnEscalationDays returns the pack business-day window after
// which an unposted return escalates. The pack validates it at load, so a
// missing value is a wiring fault rather than a default.
func (s *Service) unpostedReturnEscalationDays() (int, error) {
	if s.pack == nil || s.pack.Scheduling.UnpostedReturnEscalationDays <= 0 {
		return 0, fmt.Errorf("country pack scheduling.unpostedReturnEscalationDays unavailable")
	}
	return s.pack.Scheduling.UnpostedReturnEscalationDays, nil
}

// debitEnforcementDays returns the pack calendar-day window after which an
// unpaid debit requires enforcement.
func (s *Service) debitEnforcementDays() (int, error) {
	if s.pack == nil || s.pack.Scheduling.DebitBalanceEnforcementDays <= 0 {
		return 0, fmt.Errorf("country pack scheduling.debitBalanceEnforcementDays unavailable")
	}
	return s.pack.Scheduling.DebitBalanceEnforcementDays, nil
}

func (s *Service) suspensionTaskSLADays() int {
	if s.pack != nil && s.pack.Scheduling.TaskNoticeSLADays > 0 {
		return s.pack.Scheduling.TaskNoticeSLADays
	}
	return defaultSuspensionTaskSLADays
}

// ApproveSuspensionCase schedules a future start or executes a same-day suspension.
func (s *Service) ApproveSuspensionCase(ctx context.Context, actor auth.Principal, requestID, reference string,
	req SuspensionCaseDecisionRequest) (SuspensionCase, error) {
	if s.store == nil {
		return SuspensionCase{}, fmt.Errorf("approve suspension case: store unavailable")
	}
	now := s.clock.Now().UTC()
	var out SuspensionCase
	var denied error
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		c, checks, data, err := s.lockSuspensionApproval(ctx, tx, actor, reference, now)
		if err != nil {
			return err
		}
		if req.Revision != nil && *req.Revision != c.Revision {
			return ErrStaleRevision
		}
		reason, err := parseSuspensionReason(req.Reason, false)
		if err != nil {
			return err
		}
		today := suspensionToday(now)
		if c.FinalChecker != "" || c.StartDate < today {
			denied = ErrStateConflict
			return s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: data.partyInfo.Office, requestID: requestID, purpose: taxTypeRegistrationPurpose, target: data.reg.Reference, reason: refusalReason(denied)})
		}
		in := suspensionExecuteInput{actor: actor, requestID: requestID, c: c, data: data, checks: checks, reason: reason, now: now}
		out, err = s.finalizeSuspensionTx(ctx, tx, in)
		return err
	})
	if err != nil {
		return SuspensionCase{}, unwrapRefusal(err)
	}
	return out, denied
}

func (s *Service) finalizeSuspensionTx(ctx context.Context, tx pgx.Tx, in suspensionExecuteInput) (SuspensionCase, error) {
	if err := s.refreshSuspensionBalance(ctx, tx, in); err != nil {
		return SuspensionCase{}, err
	}
	if in.c.StartDate > suspensionToday(in.now) {
		return s.scheduleSuspensionTx(ctx, tx, in)
	}
	return s.executeSuspensionTx(ctx, tx, in)
}

func (s *Service) refreshSuspensionBalance(ctx context.Context, tx pgx.Tx, in suspensionExecuteInput) error {
	fresh, err := s.evaluateBalancesCheckFor(ctx, tx, in.actor, in.requestID, &in.c, in.data, in.now)
	if err != nil {
		return err
	}
	if fresh.Outcome != SuspensionCheckPassed {
		return &SuspensionBlockedError{Blocking: blockingCheckNames([]SuspensionCheck{fresh})}
	}
	fresh.EvaluatedAt = &in.now
	if err := upsertSuspensionCheck(ctx, tx, in.c.Reference, fresh, in.now); err != nil {
		return err
	}
	for i := range in.checks {
		if in.checks[i].Kind == SuspensionCheckBalances {
			in.checks[i] = fresh
		}
	}
	return nil
}

func (s *Service) scheduleSuspensionTx(ctx context.Context, tx pgx.Tx, in suspensionExecuteInput) (SuspensionCase, error) {
	c, data := in.c, in.data
	if err := s.checkTypeMove(data, TypeStatusProposalSuspended); err != nil {
		return SuspensionCase{}, err
	}
	c.FinalChecker = string(in.actor.ID)
	if in.reason != "" {
		c.Reason = in.reason
	}
	if err := saveSuspensionApproval(ctx, tx, c, in.now); err != nil {
		return SuspensionCase{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: ActionSuspensionScheduled,
		actor: in.actor.ID, office: data.partyInfo.Office, previous: data.reg.State, next: data.reg.State, changed: []string{fieldSuspensionCase},
		reason: c.Reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: in.requestID}); err != nil {
		return SuspensionCase{}, err
	}
	c.Revision++
	c.UpdatedAt = in.now
	c.Checks = in.checks
	return c, nil
}

func (s *Service) lockSuspensionApproval(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	reference string, now time.Time) (SuspensionCase, []SuspensionCheck, typeActionContext, error) {
	c, found, err := loadSuspensionCase(ctx, tx, reference, true)
	if err != nil {
		return SuspensionCase{}, nil, typeActionContext{}, err
	}
	if !found {
		return SuspensionCase{}, nil, typeActionContext{}, &SuspensionCaseNotFoundError{Reference: reference}
	}
	if IsTerminalSuspensionCaseState(c.State) {
		return SuspensionCase{}, nil, typeActionContext{}, &SuspensionCaseClosedError{Reference: c.Reference, State: c.State}
	}
	if string(actor.ID) == c.Supervisor {
		return SuspensionCase{}, nil, typeActionContext{}, &SuspensionSameActorError{Actor: string(actor.ID)}
	}
	data, err := loadSuspensionContext(ctx, tx, c, true)
	if err != nil {
		return SuspensionCase{}, nil, typeActionContext{}, err
	}
	if err := s.authorizeSuspensionChecker(ctx, tx, actor, data); err != nil {
		return SuspensionCase{}, nil, typeActionContext{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	checks, err := loadSuspensionChecks(ctx, tx, c.Reference)
	if err != nil {
		return SuspensionCase{}, nil, typeActionContext{}, err
	}
	if err := ValidateSuspensionChecks(checks, now, defaultSuspensionCheckMaxAge); err != nil {
		return SuspensionCase{}, nil, typeActionContext{}, err
	}
	if c.State != SuspensionCaseStateCleared {
		return SuspensionCase{}, nil, typeActionContext{}, &SuspensionBlockedError{Blocking: blockingCheckNames(checks)}
	}
	return c, checks, data, nil
}

type suspensionExecuteInput struct {
	actor     auth.Principal
	requestID string
	c         SuspensionCase
	data      typeActionContext
	checks    []SuspensionCheck
	reason    string
	now       time.Time
}

func (s *Service) executeSuspensionTx(ctx context.Context, tx pgx.Tx, in suspensionExecuteInput) (SuspensionCase, error) {
	actor, requestID, c := in.actor, in.requestID, in.c
	data, checks, reason, now := in.data, in.checks, in.reason, in.now
	if err := s.checkTypeMove(data, TypeStatusProposalSuspended); err != nil {
		return SuspensionCase{}, err
	}
	event, ok := TypeRegistrationTransition(data.reg.State, TypeRegistrationStateSuspended)
	if !ok {
		return SuspensionCase{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
	}
	channel := channelStaff
	if c.FinalChecker == "" {
		c.FinalChecker = string(actor.ID)
	} else {
		channel = channelService
	}
	c.Checks = checks
	if err := s.commitSuspensionClearance(ctx, tx, c, in); err != nil {
		return SuspensionCase{}, err
	}
	moved, err := transitionTypeRegistrationToSuspended(ctx, tx, data.reg.Reference, data.reg.Revision,
		data.reg.State, now)
	if err != nil {
		return SuspensionCase{}, err
	}
	if !moved {
		return SuspensionCase{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
	}
	decisionReason := reason
	if decisionReason == "" {
		decisionReason = c.Reason
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: event.Action, actor: actor.ID, office: data.partyInfo.Office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: decisionReason, purpose: taxTypeRegistrationPurpose, channel: channel, requestID: requestID}); err != nil {
		return SuspensionCase{}, err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: data.reg, office: data.partyInfo.Office, action: DecisionSuspended, actor: actor.ID, reason: decisionReason, now: now}); err != nil {
		return SuspensionCase{}, err
	}
	if _, err := outbox.AppendSuspensionNotice(ctx, tx, outbox.SuspensionNotice{
		CaseReference: c.Reference,
		Registration:  data.reg.Reference,
		TaxType:       c.TaxType,
		Recipient:     data.partyInfo.Owner,
		Kind:          outbox.ActionSuspensionExecuted,
		Reason:        decisionReason,
		Actor:         string(actor.ID),
		Office:        data.partyInfo.Office,
		RequestID:     requestID,
		Time:          now,
	}); err != nil {
		return SuspensionCase{}, err
	}
	if s.filingInstructions == nil {
		return SuspensionCase{}, fmt.Errorf("filing instruction adapter unavailable")
	}
	if err := s.filingInstructions.PauseTaxType(ctx, tx, FilingPauseInstruction{
		PayloadSchema: domain.VersionOne(pauseSchema),
		Reference:     c.Reference + "-filing-pause",
		CaseReference: c.Reference,
		Registration:  data.reg.Reference,
		Taxpayer:      data.taxpayer.Reference,
		TaxType:       c.TaxType,
		Instruction:   "pause",
		CreatedAt:     now,
	}); err != nil {
		return SuspensionCase{}, err
	}
	if err := releaseReservationByHolder(ctx, tx, c.Reference); err != nil {
		return SuspensionCase{}, err
	}
	c.State = SuspensionCaseStateExecuted
	c.Revision++
	c.ExecutedAt = &now
	c.UpdatedAt = now
	c.Checks = checks
	return c, nil
}

// RejectSuspensionCase closes a pending case without suspending the tax type
// and records no notifications or instructions.
func (s *Service) RejectSuspensionCase(ctx context.Context, actor auth.Principal, requestID, reference string,
	req SuspensionCaseDecisionRequest) (SuspensionCase, error) {
	return s.closeSuspensionCase(ctx, actor, requestID, reference, req,
		SuspensionCaseStateRejected, ActionSuspensionCaseRejected)
}

// WithdrawSuspensionCase closes a pending case at the supervisor's request
// without suspending the tax type and with no notifications or instructions.
func (s *Service) WithdrawSuspensionCase(ctx context.Context, actor auth.Principal, requestID, reference string,
	req SuspensionCaseDecisionRequest) (SuspensionCase, error) {
	return s.closeSuspensionCase(ctx, actor, requestID, reference, req,
		SuspensionCaseStateWithdrawn, ActionSuspensionCaseWithdrawn)
}

func (s *Service) closeSuspensionCase(ctx context.Context, actor auth.Principal, requestID, reference string,
	req SuspensionCaseDecisionRequest, toState, historyAction string) (SuspensionCase, error) {
	if s.store == nil {
		return SuspensionCase{}, fmt.Errorf("close suspension case: store unavailable")
	}
	now := s.clock.Now().UTC()
	reason, err := parseSuspensionReason(req.Reason, true)
	if err != nil {
		return SuspensionCase{}, err
	}
	var out SuspensionCase
	err = s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		c, data, err := s.loadClosableSuspensionCaseTx(ctx, tx, actor, reference, req)
		if err != nil {
			return err
		}
		updated, err := s.applySuspensionCaseClosureTx(ctx, tx, suspensionCaseClosureInput{
			actor: actor, requestID: requestID, data: data, c: c,
			toState: toState, historyAction: historyAction, reason: reason, now: now,
		})
		if err != nil {
			return err
		}
		out = updated
		return nil
	})
	if err != nil {
		return SuspensionCase{}, unwrapRefusal(err)
	}
	return out, nil
}

func (s *Service) loadClosableSuspensionCaseTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	reference string, req SuspensionCaseDecisionRequest,
) (SuspensionCase, typeActionContext, error) {
	c, found, err := loadSuspensionCase(ctx, tx, reference, true)
	if err != nil {
		return SuspensionCase{}, typeActionContext{}, err
	}
	if !found {
		return SuspensionCase{}, typeActionContext{}, &SuspensionCaseNotFoundError{Reference: reference}
	}
	if IsTerminalSuspensionCaseState(c.State) {
		return SuspensionCase{}, typeActionContext{}, &SuspensionCaseClosedError{Reference: c.Reference, State: c.State}
	}
	if req.Revision != nil && *req.Revision != c.Revision {
		return SuspensionCase{}, typeActionContext{}, ErrStaleRevision
	}
	data, err := loadSuspensionContext(ctx, tx, c, false)
	if err != nil {
		return SuspensionCase{}, typeActionContext{}, err
	}
	if err := s.authorizeSuspensionChecker(ctx, tx, actor, data); err != nil {
		return SuspensionCase{}, typeActionContext{},
			refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	return c, data, nil
}

type suspensionCaseClosureInput struct {
	actor         auth.Principal
	requestID     string
	data          typeActionContext
	c             SuspensionCase
	toState       string
	historyAction string
	reason        string
	now           time.Time
}

func (s *Service) applySuspensionCaseClosureTx(ctx context.Context, tx pgx.Tx, in suspensionCaseClosureInput) (SuspensionCase, error) {
	actor, requestID, data := in.actor, in.requestID, in.data
	c, toState, historyAction, reason, now := in.c, in.toState, in.historyAction, in.reason, in.now
	clearance, err := c.transition(toState)
	if err != nil {
		return SuspensionCase{}, err
	}
	fromState := c.State
	updated, err := closeSuspensionCase(ctx, tx, suspensionCaseCloseInput{
		reference: c.Reference, revision: c.Revision, fromState: fromState, toState: toState,
		finalChecker: string(actor.ID), reason: reason, now: now,
	})
	if err != nil {
		return SuspensionCase{}, err
	}
	if !updated {
		return SuspensionCase{}, &SuspensionCaseClosedError{Reference: c.Reference, State: fromState}
	}
	if err := s.writeClearance(ctx, tx, actor, requestID, clearance); err != nil {
		return SuspensionCase{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: historyAction, actor: actor.ID, office: data.partyInfo.Office, previous: data.reg.State, next: data.reg.State, changed: []string{fieldSuspensionCase}, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: requestID}); err != nil {
		return SuspensionCase{}, err
	}
	if err := releaseReservationByHolder(ctx, tx, c.Reference); err != nil {
		return SuspensionCase{}, err
	}
	c.State = toState
	c.Revision++
	c.FinalChecker = string(actor.ID)
	c.ClosedAt = &now
	c.UpdatedAt = now
	return c, nil
}

// GetSuspensionCase reads one case with its recorded checks.
func (s *Service) GetSuspensionCase(ctx context.Context, reference string) (SuspensionCase, error) {
	if s.store == nil {
		return SuspensionCase{}, fmt.Errorf("get suspension case: store unavailable")
	}
	c, found, err := loadSuspensionCase(ctx, s.store, reference, false)
	if err != nil {
		return SuspensionCase{}, err
	}
	if !found {
		return SuspensionCase{}, &SuspensionCaseNotFoundError{Reference: reference}
	}
	checks, err := loadSuspensionChecks(ctx, s.store, reference)
	if err != nil {
		return SuspensionCase{}, err
	}
	c.Checks = checks
	if err := hydrateSuspensionReview(ctx, s.store, &c); err != nil {
		return SuspensionCase{}, err
	}
	return c, nil
}

// AuthorizeTaxTypeOperation is the domain guard for conflicting maintenance
// and transfers on one account registration. Corrections and payments always
// proceed; other accounts and whole-taxpayer reservations follow the shared
// reservation scope rather than a shared tax code.
func (s *Service) AuthorizeTaxTypeOperation(ctx context.Context, registration string, operation TaxTypeOperation) error {
	if !operation.Valid() {
		return domain.NewError(domain.CodeInvalid, "unknown tax type operation")
	}
	if !operation.ConflictsWithSuspension() {
		return nil
	}
	if s.store == nil {
		return fmt.Errorf("authorize tax type operation: store unavailable")
	}
	reg, found, err := loadTypeRegistrationByReference(ctx, s.store, registration, false)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	active, held, err := ActiveReservation(ctx, s.store, reg.Taxpayer, reg.Reference)
	if err != nil {
		return err
	}
	if held {
		return &SuspensionLockedError{
			TaxType: reg.Type, CaseReference: active.HolderID, Operation: operation,
		}
	}
	return nil
}

func (s *Service) assertNoPendingSuspensionCaseTx(ctx context.Context, tx pgx.Tx,
	registration, taxType string) error {
	if registration == "" {
		return nil
	}
	reference, err := pendingSuspensionCaseForRegistration(ctx, tx, registration)
	if err != nil {
		return err
	}
	if reference == "" {
		reference, err = pendingDeregistrationCaseForRegistration(ctx, tx, registration)
		if err != nil {
			return err
		}
	}
	if reference != "" {
		return &SuspensionLockedError{
			TaxType: taxType, CaseReference: reference, Operation: TaxTypeOperationMaintenance,
		}
	}
	return nil
}

func loadSuspensionContext(ctx context.Context, db store.DBTX, c SuspensionCase,
	forUpdate bool) (typeActionContext, error) {
	reg, found, err := loadTypeRegistrationByReference(ctx, db, c.Registration, forUpdate)
	if err != nil {
		return typeActionContext{}, err
	}
	if !found {
		return typeActionContext{}, refuse(refusalTargetTypeRegistration, "", domain.ErrNotFound)
	}
	taxpayer, found, err := loadTaxpayerByReference(ctx, db, reg.Taxpayer)
	if err != nil {
		return typeActionContext{}, err
	}
	if !found {
		return typeActionContext{}, refuse(refusalTargetTypeRegistration, "", domain.ErrNotFound)
	}
	partyInfo, found, err := loadPartyByReference(ctx, db, taxpayer.Party, false)
	if err != nil {
		return typeActionContext{}, err
	}
	if !found {
		return typeActionContext{}, refuse(refusalTargetTypeRegistration, "", domain.ErrNotFound)
	}
	return typeActionContext{partyInfo: partyInfo, taxpayer: taxpayer, reg: reg}, nil
}

func (s *Service) authorizeSuspensionEvaluator(actor auth.Principal, partyInfo partyRecord) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if actor.HasRole(auth.RoleService) {
		if actor.Office != "" && !actor.OfficeScoped(actor.Office) {
			return domain.ErrForbidden
		}
		return nil
	}
	if !actor.HasRole(auth.RoleChecker) {
		return domain.ErrForbidden
	}
	if actor.Office == "" || !actor.OfficeScoped(actor.Office) {
		return domain.ErrForbidden
	}
	if !s.assignmentMatches(actor, partyInfo.Office, partyInfo.segment) {
		return domain.ErrNotFound
	}
	return nil
}

func (s *Service) authorizeSuspensionChecker(ctx context.Context, db store.DBTX, actor auth.Principal,
	data typeActionContext) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleChecker) {
		return domain.ErrForbidden
	}
	if !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if !s.assignmentMatches(actor, data.partyInfo.Office, data.partyInfo.segment) {
		return domain.ErrNotFound
	}
	contributors, err := loadTypeRegistrationContributors(ctx, db, data.reg.Reference)
	if err != nil {
		return err
	}
	return s.authorizeChecker(actor, Application{Office: data.partyInfo.Office, segment: data.partyInfo.segment}, contributors)
}

func parseSuspensionReason(value *string, required bool) (string, error) {
	issues := issueList{}
	var reason string
	if required {
		reason = parseRequiredReason(value, &issues)
	} else {
		reason = parseOptionalReason(value, &issues)
	}
	if len(issues) > 0 {
		return "", validationError(issues)
	}
	return reason, nil
}

func blockingCheckNames(checks []SuspensionCheck) []string {
	blocking := make([]string, 0)
	for _, check := range checks {
		if check.Outcome == SuspensionCheckPassed {
			continue
		}
		outcome := check.Outcome
		if outcome == "" {
			outcome = SuspensionCheckPending
		}
		blocking = append(blocking, check.Kind+":"+outcome)
	}
	if len(blocking) == 0 {
		// When no records exist yet all three checks are still unrecorded.
		seen := make(map[string]bool, len(checks))
		for _, check := range checks {
			seen[check.Kind] = true
		}
		for _, kind := range []string{SuspensionCheckOpenCases, SuspensionCheckUnpostedReturns, SuspensionCheckBalances} {
			if !seen[kind] {
				blocking = append(blocking, kind+":"+SuspensionCheckPending)
			}
		}
	}
	return blocking
}

func unwrapRefusal(err error) error {
	var ref refusal
	if errors.As(err, &ref) {
		return ref.cause
	}
	return err
}

func (s *Service) commitSuspensionClearance(ctx context.Context, tx pgx.Tx, c SuspensionCase, in suspensionExecuteInput) error {
	event, err := c.transition(SuspensionCaseStateExecuted)
	if err != nil {
		return err
	}
	executed, err := markSuspensionCaseExecuted(ctx, tx, c.Reference, c.Revision, c.FinalChecker, in.reason, in.now)
	if err != nil {
		return err
	}
	if !executed {
		return &SuspensionCaseClosedError{Reference: c.Reference, State: c.State}
	}
	return s.writeClearance(ctx, tx, in.actor, in.requestID, event)
}
