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
	"github.com/mtjikuzu/civiclevy/internal/store"
)

var suspensionGateKinds = []string{
	SuspensionCheckOpenCases,
	SuspensionCheckUnpostedReturns,
	SuspensionCheckBalances,
}

func suspensionGateKindValid(kind string) bool {
	for _, candidate := range suspensionGateKinds {
		if kind == candidate {
			return true
		}
	}
	return false
}

func allSuspensionGateKinds() []string {
	return append([]string(nil), suspensionGateKinds...)
}

func suspensionCaseReferenceForRequest(statusReference string) string {
	return "suspcase-" + strings.ToLower(strings.TrimSpace(statusReference))
}

// initiateSuspensionClearance is the only route from a status approval into a
// suspension. Missing prerequisites leave the request waiting; a ready request
// opens or advances exactly one pending case and never suspends directly.
type suspensionClearanceInput struct {
	actor     auth.Principal
	requestID string
	data      typeActionContext
	statusReq TypeStatusRequest
	reason    string
	now       time.Time
	today     string
}

func (s *Service) initiateSuspensionClearance(ctx context.Context, tx pgx.Tx, in suspensionClearanceInput) (TypeRegistration, error) {
	actor, data, statusReq, today := in.actor, in.data, in.statusReq, in.today
	proposedDate := statusReq.EventDate
	if !validDay(proposedDate) {
		proposedDate = today
		in.statusReq.EventDate = today
	}
	current, err := s.loadOutstandingReturns(ctx, data.taxpayer.Reference, data.taxpayer.TIN,
		data.reg.Type, proposedDate)
	if err != nil {
		return TypeRegistration{}, err
	}
	remaining := unfiledPrerequisites(statusReq.OutstandingReturns, current)
	if len(remaining) > 0 {
		data.reg.Suspension = &SuspensionClearanceView{
			Status:                   SuspensionClearanceStatusWaiting,
			GatesOutstanding:         allSuspensionGateKinds(),
			OutstandingPrerequisites: remaining,
		}
		return data.reg, nil
	}
	if proposedDate < today {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonSuspensionStateRefused, pointerEffectiveDate, "suspension effective date is in the past"))
	}
	c, err := s.openOrAdvanceSuspensionCaseTx(ctx, tx, in)
	if err != nil {
		return TypeRegistration{}, err
	}
	view, err := s.suspensionClearanceView(ctx, tx, c, actor, data)
	if err != nil {
		return TypeRegistration{}, err
	}
	data.reg.Suspension = view
	return data.reg, nil
}

func (s *Service) openOrAdvanceSuspensionCaseTx(ctx context.Context, tx pgx.Tx, in suspensionClearanceInput) (SuspensionCase, error) {
	actor, requestID, data := in.actor, in.requestID, in.data
	statusReq, reason, now := in.statusReq, in.reason, in.now
	c, created, err := s.resolveOrCreateSuspensionCaseTx(ctx, tx, in)
	if err != nil {
		return SuspensionCase{}, err
	}
	updated, err := updateTypeStatusRequestDecision(ctx, tx, statusReq.Reference,
		TypeStatusRequestApproved, string(actor.ID), reason, now)
	if err != nil {
		return SuspensionCase{}, err
	}
	if !updated {
		return SuspensionCase{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeStatusRequestDecided))
	}
	if created {
		if err := s.recordOpenedCase(ctx, tx, actor, requestID, c); err != nil {
			return SuspensionCase{}, err
		}
		if err := s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: ActionSuspensionCaseOpened, actor: actor.ID, office: data.partyInfo.Office, previous: data.reg.State, next: data.reg.State, changed: []string{fieldSuspensionCase}, reason: c.Reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: requestID}); err != nil {
			return SuspensionCase{}, err
		}
	}
	return c, nil
}

func (s *Service) resolveOrCreateSuspensionCaseTx(ctx context.Context, tx pgx.Tx, in suspensionClearanceInput) (SuspensionCase, bool, error) {
	actor, data, statusReq := in.actor, in.data, in.statusReq
	reason, now := in.reason, in.now
	pendingRef, err := pendingSuspensionCaseForRegistration(ctx, tx, data.reg.Reference)
	if err != nil {
		return SuspensionCase{}, false, err
	}
	if pendingRef != "" {
		c, found, err := loadSuspensionCase(ctx, tx, pendingRef, true)
		if err != nil {
			return SuspensionCase{}, false, err
		}
		if found {
			return c, false, nil
		}
	}
	reference := suspensionCaseReferenceForRequest(statusReq.Reference)
	existing, found, err := loadSuspensionCase(ctx, tx, reference, true)
	if err != nil {
		return SuspensionCase{}, false, err
	}
	if found {
		return existing, false, nil
	}
	caseReason := statusReq.Reason
	if strings.TrimSpace(caseReason) == "" {
		caseReason = reason
	}
	c := SuspensionCase{
		Reference: reference, Registration: data.reg.Reference,
		Taxpayer: data.taxpayer.Reference, TaxType: data.reg.Type,
		State: SuspensionCaseStateOpened, Revision: 1,
		Supervisor: string(actor.ID), Reason: caseReason, StartDate: statusReq.EventDate,
		CreatedAt: now, UpdatedAt: now, Checks: []SuspensionCheck{},
		ReasonCode: statusReq.ReasonCode, EndDate: statusReq.EndDate, EvidenceReferences: statusReq.EvidenceReferences,
	}
	if err := insertSuspensionCase(ctx, tx, c); err != nil {
		if isUniqueViolation(err) || isSuspensionLockViolation(err) {
			return SuspensionCase{}, false, refuse(data.partyInfo.Reference, data.partyInfo.Office,
				&SuspensionLockedError{TaxType: data.reg.Type, Operation: TaxTypeOperationMaintenance})
		}
		return SuspensionCase{}, false, err
	}
	if err := Reserve(ctx, tx, Reservation{
		Taxpayer: data.taxpayer.Reference, Registration: data.reg.Reference,
		HolderKind: ReservationHolderSuspension, HolderID: c.Reference,
	}, now); err != nil {
		return SuspensionCase{}, false, err
	}
	return c, true, nil
}

func (s *Service) findSuspensionCaseForStatusRequest(ctx context.Context, db store.DBTX,
	statusReq TypeStatusRequest, registration string) (SuspensionCase, bool, error) {
	reference := suspensionCaseReferenceForRequest(statusReq.Reference)
	c, found, err := loadSuspensionCase(ctx, db, reference, false)
	if err != nil || found {
		return c, found, err
	}
	pendingRef, err := pendingSuspensionCaseForRegistration(ctx, db, registration)
	if err != nil {
		return SuspensionCase{}, false, err
	}
	if pendingRef != "" {
		return loadSuspensionCase(ctx, db, pendingRef, false)
	}
	c, found, err = loadLatestSuspensionCaseForRegistration(ctx, db, registration)
	if err != nil || found {
		return c, found, err
	}
	return SuspensionCase{}, false, nil
}

func (s *Service) suspensionClearanceView(ctx context.Context, db store.DBTX, c SuspensionCase,
	actor auth.Principal, data typeActionContext) (*SuspensionClearanceView, error) {
	checks, err := loadSuspensionChecks(ctx, db, c.Reference)
	if err != nil {
		return nil, err
	}
	_, passed, outstanding := suspensionGateOutcomes(checks)
	status := SuspensionClearanceStatusPendingCase
	if c.State == SuspensionCaseStateExecuted {
		status = SuspensionClearanceStatusSuspended
	}
	return &SuspensionClearanceView{
		Status:              status,
		CaseReference:       c.Reference,
		CaseState:           c.State,
		GatesPassed:         passed,
		GatesOutstanding:    outstanding,
		SuspensionPermitted: s.suspensionPermittedFor(ctx, db, actor, c, data, len(outstanding) == 0),
	}, nil
}

func (s *Service) suspensionPermittedFor(ctx context.Context, db store.DBTX, actor auth.Principal,
	c SuspensionCase, data typeActionContext, gatesPassed bool) bool {
	if !gatesPassed || c.State != SuspensionCaseStateCleared || c.FinalChecker != "" || c.StartDate < suspensionToday(s.clock.Now(), s.pack) {
		return false
	}
	if string(actor.ID) == c.Supervisor || !actor.HasRole(auth.RoleChecker) {
		return false
	}
	return s.authorizeSuspensionChecker(ctx, db, actor, data) == nil
}

func suspensionGateOutcomes(checks []SuspensionCheck) ([]SuspensionGateView, []string, []string) {
	byKind := make(map[string]SuspensionCheck, len(checks))
	for _, check := range checks {
		byKind[check.Kind] = check
	}
	gates := make([]SuspensionGateView, 0, len(suspensionGateKinds))
	passed := make([]string, 0, len(suspensionGateKinds))
	outstanding := make([]string, 0, len(suspensionGateKinds))
	for _, kind := range suspensionGateKinds {
		view := SuspensionGateView{Kind: kind, Outcome: SuspensionCheckPending}
		if check, ok := byKind[kind]; ok && strings.TrimSpace(check.Outcome) != "" {
			view.Outcome = check.Outcome
			view.EvaluatedAt = check.EvaluatedAt
			view.Detail = check.Detail
		}
		gates = append(gates, view)
		if view.Outcome == SuspensionCheckPassed {
			passed = append(passed, kind)
		} else {
			outstanding = append(outstanding, kind)
		}
	}
	return gates, passed, outstanding
}

func nextSuspensionCaseState(checks []SuspensionCheck) string {
	byKind := make(map[string]SuspensionCheck, len(checks))
	for _, check := range checks {
		byKind[check.Kind] = check
	}
	recorded := 0
	allPassed := true
	for _, kind := range suspensionGateKinds {
		check, ok := byKind[kind]
		if !ok || check.Outcome == "" || check.Outcome == SuspensionCheckPending {
			allPassed = false
			continue
		}
		recorded++
		if check.Outcome != SuspensionCheckPassed {
			return SuspensionCaseStateBlocked
		}
	}
	if allPassed {
		return SuspensionCaseStateCleared
	}
	if recorded > 0 {
		return SuspensionCaseStateChecksRecorded
	}
	return SuspensionCaseStateOpened
}

func parseSuspensionGateDecision(kind string, req SuspensionGateDecisionRequest) (string, error) {
	if !suspensionGateKindValid(kind) {
		return "", domain.NewError(domain.CodeInvalid, "unknown suspension gate")
	}
	outcome := ""
	if req.Outcome != nil {
		outcome = strings.TrimSpace(*req.Outcome)
	}
	if outcome != SuspensionCheckPassed && outcome != SuspensionCheckFailed {
		return "", domain.NewError(domain.CodeInvalid, "suspension gate outcome must be passed or failed")
	}
	return outcome, nil
}

func (s *Service) authorizeGateRecording(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	reference string, revision *int) (suspensionExecuteInput, error) {
	c, found, err := loadSuspensionCase(ctx, tx, reference, true)
	if err != nil {
		return suspensionExecuteInput{}, err
	}
	if !found {
		return suspensionExecuteInput{}, &SuspensionCaseNotFoundError{Reference: reference}
	}
	if IsTerminalSuspensionCaseState(c.State) {
		return suspensionExecuteInput{}, &SuspensionCaseClosedError{Reference: c.Reference, State: c.State}
	}
	data, err := loadSuspensionContext(ctx, tx, c, false)
	if err != nil {
		return suspensionExecuteInput{}, err
	}
	if err := s.authorizeSuspensionEvaluator(actor, data.partyInfo); err != nil {
		return suspensionExecuteInput{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if revision != nil && *revision != c.Revision {
		return suspensionExecuteInput{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
	}
	return suspensionExecuteInput{actor: actor, c: c, data: data}, nil
}

// storeGateCheckTx upserts one gate check and refreshes the case's checks.
func storeGateCheckTx(ctx context.Context, tx pgx.Tx, c *SuspensionCase, check SuspensionCheck, now time.Time) error {
	if check.Detail == nil {
		check.Detail = map[string]any{}
	}
	evaluatedAt := now
	check.EvaluatedAt = &evaluatedAt
	if err := upsertSuspensionCheck(ctx, tx, c.Reference, check, now); err != nil {
		return err
	}
	checks, err := loadSuspensionChecks(ctx, tx, c.Reference)
	if err != nil {
		return err
	}
	c.Checks = checks
	return nil
}

// recordRequestedGate stores the requested gate outcome. A balances gate
// requested as passed is answered from the ledger instead, and that answer is
// stored whole, so the stored check never disagrees with the answer whose
// refund, collection or enforcement tasks were routed. A gate already recorded
// with the requested outcome is left as it is, without reading the ledger or
// routing again: the final decision reads the balance afresh before it acts.
func (s *Service) recordRequestedGate(ctx context.Context, tx pgx.Tx, in *suspensionExecuteInput, kind, outcome string, detail map[string]any) error {
	existing, err := loadSuspensionChecks(ctx, tx, in.c.Reference)
	if err != nil {
		return err
	}
	for _, check := range existing {
		if check.Kind == kind && check.Outcome == outcome {
			in.c.Checks = existing
			return nil
		}
	}
	check := SuspensionCheck{Kind: kind, Outcome: outcome, Detail: detail}
	if kind == SuspensionCheckBalances && outcome == SuspensionCheckPassed {
		if check, err = s.evaluateBalancesCheckFor(ctx, tx, in.actor, in.requestID, &in.c, in.data, in.now); err != nil {
			return err
		}
	}
	return storeGateCheckTx(ctx, tx, &in.c, check, in.now)
}

// RecordSuspensionGate records exactly one independent clearance gate outcome.
// Repeating the same outcome for the same gate is idempotent and never records
// or implies either of the other gates.
func (s *Service) RecordSuspensionGate(ctx context.Context, actor auth.Principal, requestID, reference, kind string,
	req SuspensionGateDecisionRequest) (SuspensionCase, error) {
	if s.store == nil {
		return SuspensionCase{}, errors.New("record suspension gate: store unavailable")
	}
	outcome, err := parseSuspensionGateDecision(kind, req)
	if err != nil {
		return SuspensionCase{}, err
	}
	now := s.clock.Now().UTC()
	var out SuspensionCase
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID)
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		in, err := s.authorizeGateRecording(ctx, tx, actor, reference, req.Revision)
		if err != nil {
			return err
		}
		in.requestID, in.now = requestID, now
		if err := s.recordRequestedGate(ctx, tx, &in, kind, outcome, req.Detail); err != nil {
			return err
		}
		if err := s.advanceChecks(ctx, tx, actor, requestID, &in.c, now); err != nil {
			return err
		}
		out = in.c
		return nil
	})
	if err != nil {
		return SuspensionCase{}, unwrapRefusal(err)
	}
	return out, nil
}

func (s *Service) authorizeSuspensionCaseRead(actor auth.Principal, partyInfo partyRecord) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if actor.HasRole(auth.RoleService) {
		if actor.Office != "" && !actor.OfficeScoped(actor.Office) {
			return domain.ErrForbidden
		}
		if actor.Office != "" && string(actor.Office) != partyInfo.Office {
			return domain.ErrNotFound
		}
		return nil
	}
	if !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) {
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

// GetSuspensionCaseCheck returns the scoped case state, per-gate outcomes and
// whether the caller may perform the final suspension decision.
func (s *Service) GetSuspensionCaseCheck(ctx context.Context, actor auth.Principal, _, reference string) (SuspensionCaseCheck, error) {
	if s.store == nil {
		return SuspensionCaseCheck{}, errors.New("get suspension case check: store unavailable")
	}
	c, found, err := loadSuspensionCase(ctx, s.store, reference, false)
	if err != nil {
		return SuspensionCaseCheck{}, err
	}
	if !found {
		return SuspensionCaseCheck{}, &SuspensionCaseNotFoundError{Reference: reference}
	}
	data, err := loadSuspensionContext(ctx, s.store, c, false)
	if err != nil {
		return SuspensionCaseCheck{}, unwrapRefusal(err)
	}
	if err := s.authorizeSuspensionCaseRead(actor, data.partyInfo); err != nil {
		return SuspensionCaseCheck{}, err
	}
	checks, err := loadSuspensionChecks(ctx, s.store, reference)
	if err != nil {
		return SuspensionCaseCheck{}, err
	}
	gates, passed, outstanding := suspensionGateOutcomes(checks)
	return SuspensionCaseCheck{
		Reference:           c.Reference,
		Registration:        c.Registration,
		TaxType:             c.TaxType,
		State:               c.State,
		Revision:            c.Revision,
		StartDate:           c.StartDate,
		Gates:               gates,
		GatesPassed:         passed,
		GatesOutstanding:    outstanding,
		SuspensionPermitted: s.suspensionPermittedFor(ctx, s.store, actor, c, data, len(outstanding) == 0),
	}, nil
}
