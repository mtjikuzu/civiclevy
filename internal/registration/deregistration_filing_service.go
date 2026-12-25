package registration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func (s *Service) deregistrationDueIntervalDays() int {
	if s.pack != nil {
		return s.pack.DeregistrationDueInterval()
	}
	return countrypack.DefaultFinalReturnDueDays
}

// queueDeregistrationFinalPeriodTx truncates the active period of every
// scheduled target and queues one deterministic Filing instruction for the
// deregistration case. Replays hit the reference/case-instruction key and
// leave exactly one row.
func (s *Service) queueDeregistrationFinalPeriodTx(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, now time.Time) error {
	scope, scoped, err := s.typeClosureScopeTx(ctx, tx, statusReq.Reference)
	if err != nil {
		return err
	}
	if !scoped && !isTerminalTaxpayerStatus(statusReq.ProposedState) {
		return nil
	}
	effectiveDate := statusReq.EventDate
	if !validDay(effectiveDate) {
		effectiveDate = localDay(s.pack, now)
	}
	targets, err := s.deregistrationFinalPeriodTargets(ctx, tx, statusReq, scoped, scope, effectiveDate, now)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}
	if s.deregistrationFiling == nil {
		return fmt.Errorf("deregistration filing instruction adapter unavailable")
	}
	return s.deregistrationFiling.QueueFinalPeriodInstruction(ctx, tx, FilingFinalPeriodInstruction{
		PayloadSchema:   domain.VersionOne(finalPeriodSchema),
		Reference:       filingFinalPeriodReference(statusReq.Reference),
		CaseReference:   statusReq.Reference,
		Taxpayer:        statusReq.Taxpayer,
		EffectiveDate:   effectiveDate,
		DueIntervalDays: s.deregistrationDueIntervalDays(),
		Instruction:     FilingInstructionTruncate,
		Targets:         targets,
		CreatedAt:       now.UTC(),
	})
}

func (s *Service) deregistrationFinalPeriodTargets(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, scoped bool, scope typeClosureScope, effectiveDate string,
	now time.Time,
) ([]FilingPeriodTarget, error) {
	registrations, err := s.deregistrationFilingRegistrations(ctx, tx, statusReq, scoped, scope)
	if err != nil {
		return nil, err
	}
	openingDay := deregistrationCaseOpeningDay(statusReq, now, effectiveDate, s.pack)
	tin, err := s.deregistrationFilingTaxpayerTIN(ctx, tx, statusReq.Taxpayer)
	if err != nil {
		return nil, err
	}
	dueIntervalDays := s.deregistrationDueIntervalDays()
	targets := make([]FilingPeriodTarget, 0, len(registrations))
	for _, reg := range registrations {
		if (reg.State != TypeRegistrationStateActive && reg.State != TypeRegistrationStateSuspended) || reg.Dormant || reg.Exempt || reg.EffectiveStart > effectiveDate {
			continue
		}
		if err := closureFrequency(ctx, tx, &reg, effectiveDate); err != nil {
			return nil, err
		}
		periods, err := s.closurePeriods(ctx, tx, reg, tin, effectiveDate, openingDay, dueIntervalDays)
		if err != nil {
			return nil, err
		}
		targets = append(targets, periods...)
	}
	return targets, nil
}

func closureFrequency(ctx context.Context, tx pgx.Tx, reg *TypeRegistration, day string) error {
	var frequency, start string
	err := tx.QueryRow(ctx, `SELECT frequency,effective_start::text FROM filing_frequency_instruction
 WHERE registration=$1 AND effective_start <= $2 ORDER BY effective_start DESC LIMIT 1`, reg.Reference, day).Scan(&frequency, &start)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	reg.Frequency = frequency
	reg.FirstPeriodStart = max(reg.EffectiveStart, reg.FirstPeriodStart, start)
	return nil
}

func (s *Service) closurePeriods(ctx context.Context, tx pgx.Tx, reg TypeRegistration, tin, day, opening string, days int) ([]FilingPeriodTarget, error) {
	months, known := countrypack.CadenceMonths(reg.Frequency)
	if reg.Frequency == "" || known && months == 0 {
		return s.occasionalPeriods(ctx, reg, tin, day, opening, days)
	}
	yearEnd, err := s.registrationYearEnd(ctx, tx, reg)
	if err != nil {
		return nil, err
	}
	target, err := buildFilingPeriodTarget(reg, day, yearEnd, days, opening)
	if err != nil {
		return nil, err
	}
	existing, err := s.deregistrationFilingSnapshot(ctx, reg.Taxpayer, tin, reg.Type, target.DueDate)
	if err != nil {
		return nil, err
	}
	target.MissingReturns = slices.DeleteFunc(target.MissingReturns, func(item FilingReturn) bool { return deregistrationReturnExists(item, existing) })
	return []FilingPeriodTarget{target}, nil
}

// Occasional registrations have no recurring schedule. Only actual Filing
// obligations spanning cessation can be truncated, even if due much later.
func (s *Service) occasionalPeriods(ctx context.Context, reg TypeRegistration, tin, day, opening string, days int) ([]FilingPeriodTarget, error) {
	port := s.outstandingReturnsPort()
	if port == nil {
		return nil, nil
	}
	due, err := addCalendarDays(opening, days)
	if err != nil {
		return nil, err
	}
	query := FilingQuery{Taxpayer: reg.Taxpayer, TIN: tin, TaxType: reg.Type, Through: "9999-12-31", IncludeMissing: true}
	items, err := port.OutstandingReturns(ctx, query)
	if err != nil {
		return nil, err
	}
	existing, err := s.deregistrationFilingSnapshot(ctx, reg.Taxpayer, tin, reg.Type, query.Through)
	if err != nil {
		return nil, err
	}
	var targets []FilingPeriodTarget
	for _, item := range items {
		if !validDay(item.PeriodStart) || !validDay(item.PeriodEnd) || item.PeriodStart > day || item.PeriodEnd < day {
			continue
		}
		start := max(reg.EffectiveStart, item.PeriodStart)
		target := FilingPeriodTarget{Registration: reg.Reference, TaxType: reg.Type, Frequency: countrypack.FrequencyNonRegular, Obligation: item.Obligation, FinalPeriodStart: start, FinalPeriodEnd: day, OriginalPeriodEnd: item.PeriodEnd, DueDate: due, MissingReturns: []FilingReturn{}}
		if !deregistrationReturnExists(FilingReturn(item), existing) {
			target.MissingReturns = append(target.MissingReturns, FilingReturn{item.Obligation, start, day, due})
		}
		targets = append(targets, target)
	}
	return targets, nil
}

// deregistrationFilingTaxpayerTIN resolves the TIN used by Filing queries for
// the case taxpayer. Missing taxpayer rows leave the TIN empty so the local
// Filing simulation still receives the taxpayer reference.
func (s *Service) deregistrationFilingTaxpayerTIN(ctx context.Context, tx pgx.Tx,
	taxpayerRef string) (string, error) {
	if s.filing == nil {
		return "", nil
	}
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, taxpayerRef)
	if err != nil {
		return "", err
	}
	if !found {
		return "", nil
	}
	return taxpayer.TIN, nil
}

// deregistrationFilingSnapshot reads the current unfiled returns through the
// shared deadline and, when the local simulation is in use, already-filed
// returns so an existing filing is never requested again.
func (s *Service) deregistrationFilingSnapshot(ctx context.Context,
	taxpayer, tin, taxType, through string) ([]OutstandingReturn, error) {
	if s.filing == nil {
		return nil, nil
	}
	outstanding, err := s.loadOutstandingReturns(ctx, taxpayer, tin, taxType, through)
	if err != nil {
		return nil, err
	}
	if filed, ok := s.filing.(interface {
		FiledReturns(string, string) []OutstandingReturn
	}); ok {
		outstanding = append(outstanding, filed.FiledReturns(taxpayer, taxType)...)
	}
	return outstanding, nil
}

func deregistrationReturnExists(expected FilingReturn, snapshot []OutstandingReturn) bool {
	for _, item := range snapshot {
		if expected.Obligation != "" && item.Obligation != "" {
			if expected.Obligation == item.Obligation {
				return true
			}
			continue
		}
		if expected.PeriodStart == item.PeriodStart && expected.PeriodEnd == item.PeriodEnd {
			return true
		}
	}
	return false
}

func (s *Service) deregistrationFilingRegistrations(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, scoped bool, scope typeClosureScope) ([]TypeRegistration, error) {
	if !scoped {
		return s.loadTypeRegistrationsForTerminal(ctx, tx, statusReq.Taxpayer)
	}
	if scope.Registration.Taxpayer != statusReq.Taxpayer {
		return nil, fmt.Errorf("type closure filing scope does not match taxpayer")
	}
	return []TypeRegistration{scope.Registration}, nil
}

// queueDeregistrationRestoreTx queues one deterministic restoration
// instruction for a rejected or withdrawn deregistration case. Replays leave
// exactly one row.
func (s *Service) queueDeregistrationRestoreTx(ctx context.Context, tx pgx.Tx,
	statusReq TaxpayerStatusRequest, reason string, now time.Time) error {
	// Restore the exact schedule captured at opening, even after a policy change.
	var original FilingFinalPeriodInstruction
	err := tx.QueryRow(ctx, `SELECT payload FROM deregistration_filing_instruction WHERE case_ref=$1 AND instruction='truncate'`, statusReq.Reference).Scan(&original)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := original.CheckSchema(finalPeriodSchema); err != nil {
		return err
	}
	targets := make([]FilingRestoreTarget, 0, len(original.Targets))
	for _, target := range original.Targets {
		end := target.OriginalPeriodEnd
		if end == "" { // Legacy monthly payloads only recorded the next start.
			end, err = addCalendarDays(target.CancelledFrom, -1)
			if err != nil {
				return err
			}
		}
		targets = append(targets, FilingRestoreTarget{Registration: target.Registration, TaxType: target.TaxType, Frequency: target.Frequency, PeriodStart: target.FinalPeriodStart, PeriodEnd: end, Obligation: target.Obligation})
	}
	effectiveDate := original.EffectiveDate
	if s.deregistrationFiling == nil {
		return fmt.Errorf("deregistration filing instruction adapter unavailable")
	}
	return s.deregistrationFiling.QueueRestoreInstruction(ctx, tx, FilingRestoreInstruction{
		PayloadSchema: domain.VersionOne(restoreSchema),
		Reference:     filingRestoreReference(statusReq.Reference),
		CaseReference: statusReq.Reference,
		Taxpayer:      statusReq.Taxpayer,
		EffectiveDate: effectiveDate,
		Reason:        reason,
		Instruction:   FilingInstructionRestore,
		Targets:       targets,
		CreatedAt:     now.UTC(),
	})
}

func pendingDeregistrationCaseForRegistration(ctx context.Context, db store.DBTX, registration string) (string, error) {
	var reference string
	err := db.QueryRow(ctx,
		`SELECT c.reference
		 FROM taxpayer_status_request c
		 JOIN type_registration r ON r.taxpayer = c.taxpayer
		 WHERE r.reference = $1
		   AND c.decision_state = 'pending'
		   AND c.proposed_state IN ('deregistered', 'deceased')
		   AND r.frequency IS NOT NULL AND r.frequency <> ''
		 ORDER BY c.created_at, c.reference
		 LIMIT 1`, registration,
	).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return pendingTypeClosureCaseForRegistration(ctx, db, registration)
	}
	if err != nil {
		return "", fmt.Errorf("load pending deregistration case: %w", err)
	}
	return reference, nil
}

func authorizeParentStatusWithdrawer(actor auth.Principal, data parentActionContext, statusReq TaxpayerStatusRequest) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if string(actor.ID) == statusReq.Maker {
		return nil
	}
	if data.partyInfo.Owner != "" && string(actor.ID) == data.partyInfo.Owner {
		return nil
	}
	if actor.HasRole(auth.RoleMaker) && actor.Office != "" && actor.OfficeScoped(actor.Office) &&
		string(actor.Office) == data.partyInfo.Office {
		return nil
	}
	return domain.ErrForbidden
}

// WithdrawTaxpayerStatus cancels a pending parent status request, releases the
// target lock and, for a terminal deregistration case, queues one restoration
// instruction to Filing. Replaying the withdrawal is idempotent.
func (s *Service) WithdrawTaxpayerStatus(ctx context.Context, actor auth.Principal, requestID,
	tin, statusReference string, req TypeStatusDecisionRequest) (TaxpayerStatusView, error) {
	if s.store == nil {
		return TaxpayerStatusView{}, fmt.Errorf("withdraw taxpayer status: store unavailable")
	}
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	return s.executeTaxpayerStatusDecision(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TaxpayerStatusView, error) {
		return s.withdrawTaxpayerStatusCore(ctx, tx, typeClosureTaxpayerWithdrawalInput{actor: actor, requestID: requestID, tin: tin, statusReference: statusReference, req: req, now: now, today: today})
	})
}

func (s *Service) withdrawTaxpayerStatusCore(ctx context.Context, tx pgx.Tx, in typeClosureTaxpayerWithdrawalInput) (TaxpayerStatusView, error) {
	actor, requestID, tin := in.actor, in.requestID, in.tin
	statusReference, req, now, today := in.statusReference, in.req, in.now, in.today
	if statusReq, found, err := loadTypeStatusRequest(ctx, tx, statusReference, false, s.pack); err != nil {
		return TaxpayerStatusView{}, err
	} else if found && statusReq.ProposedState == TypeStatusProposalClose {
		return s.withdrawTypeClosureAsTaxpayerCore(ctx, tx, typeClosureTaxpayerWithdrawalInput{actor: actor, requestID: requestID, tin: tin, statusReference: statusReference, req: req, now: now, today: today})
	}
	data, statusReq, err := s.loadWithdrawableParentStatus(ctx, tx, tin, statusReference)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := authorizeParentStatusWithdrawer(actor, data, statusReq); err != nil {
		return TaxpayerStatusView{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if statusReq.DecisionState == TypeStatusRequestCancelled {
		if err := s.queueDeregistrationRestoreTx(ctx, tx, statusReq, statusReq.DecisionReason, now); err != nil {
			return TaxpayerStatusView{}, err
		}
		return s.taxpayerStatusViewCore(ctx, tx, data, today, &statusReq)
	}
	if statusReq.DecisionState != TypeStatusRequestPending {
		return TaxpayerStatusView{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonClosureAlreadyDecided, pointerRequest, "closure request is no longer pending"))
	}
	reason, err := parseParentStatusDecision(req, data.revision, data)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := s.cancelPendingParentStatusRequest(ctx, tx, parentStatusCancellationInput{
		actor: actor, requestID: requestID, data: data, statusReq: &statusReq, reason: reason, now: now, today: today,
	}); err != nil {
		return TaxpayerStatusView{}, err
	}
	return s.taxpayerStatusViewCore(ctx, tx, data, today, &statusReq)
}

func (s *Service) loadWithdrawableParentStatus(ctx context.Context, tx pgx.Tx, tin, statusReference string) (parentActionContext, TaxpayerStatusRequest, error) {
	probe, found, err := loadTaxpayerStatusRequest(ctx, tx, statusReference, false)
	if err != nil {
		return parentActionContext{}, TaxpayerStatusRequest{}, err
	}
	if !found {
		return parentActionContext{}, TaxpayerStatusRequest{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrNotFound)
	}
	data, err := s.resolveTaxpayerStatusContext(ctx, tx, tin, probe)
	if err != nil {
		return parentActionContext{}, TaxpayerStatusRequest{}, err
	}
	if _, err := lockTaxpayer(ctx, tx, data.taxpayer.Reference); err != nil {
		return parentActionContext{}, TaxpayerStatusRequest{}, err
	}
	statusReq, found, err := loadTaxpayerStatusRequest(ctx, tx, statusReference, true)
	if err != nil {
		return parentActionContext{}, TaxpayerStatusRequest{}, err
	}
	if !found || statusReq.Taxpayer != data.taxpayer.Reference {
		return parentActionContext{}, TaxpayerStatusRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
	}
	_, revision, found, err := loadTaxpayerStatusState(ctx, tx, data.taxpayer.Reference, true)
	if err != nil {
		return parentActionContext{}, TaxpayerStatusRequest{}, err
	}
	if !found {
		return parentActionContext{}, TaxpayerStatusRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
	}
	data.revision = revision
	return data, statusReq, nil
}

type parentStatusCancellationInput struct {
	actor     auth.Principal
	requestID string
	data      parentActionContext
	statusReq *TaxpayerStatusRequest
	reason    string
	now       time.Time
	today     string
}

func (s *Service) cancelPendingParentStatusRequest(ctx context.Context, tx pgx.Tx, in parentStatusCancellationInput) error {
	actor, requestID, data := in.actor, in.requestID, in.data
	statusReq, reason, now := in.statusReq, in.reason, in.now
	today := in.today
	if today == "" {
		today = localDay(s.pack, now)
	}
	updated, err := updateTaxpayerStatusRequestDecision(ctx, tx, taxpayerStatusDecisionUpdate{
		reference: statusReq.Reference, decisionState: TypeStatusRequestCancelled,
		decidedBy: string(actor.ID), reason: reason, now: now,
	})
	if err != nil {
		return err
	}
	if !updated {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "closure request state changed concurrently"))
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.taxpayer.Reference, revision: data.revision, action: ActionTaxpayerStatusWithdrawn, actor: actor.ID, office: data.partyInfo.Office, previous: data.taxpayer.Status, next: data.taxpayer.Status, changed: []string{}, reason: reason, purpose: purposeTaxpayerStatus, channel: channelForActor(actor), requestID: requestID, taxpayerReference: data.taxpayer.Reference, effectiveDate: today}); err != nil {
		return err
	}
	if err := s.recordTaxpayerStatusDecision(ctx, tx, taxpayerStatusDecisionRecord{
		target: data.taxpayer.Reference, revision: data.revision, action: DecisionStatusCancelled,
		actor: actor.ID, office: data.partyInfo.Office, reason: reason, now: now,
	}); err != nil {
		return err
	}
	if err := s.queueDeregistrationRestoreTx(ctx, tx, *statusReq, reason, now); err != nil {
		return err
	}
	if err := releaseReservationByHolder(ctx, tx, statusReq.Reference); err != nil {
		return err
	}
	statusReq.DecisionState = TypeStatusRequestCancelled
	statusReq.DecisionReason = reason
	statusReq.DecidedBy = string(actor.ID)
	statusReq.DecidedAt = &now
	statusReq.UpdatedAt = now
	return nil
}

// replayParentStatusDecision makes replays of a terminal approval, rejection
// or withdrawal idempotent for queued Filing instructions without duplicating
// history or state decisions.
func (s *Service) replayParentStatusDecision(ctx context.Context, tx pgx.Tx, dec parentDecisionContext,
	approve bool, now time.Time, today string) (TaxpayerStatusView, bool, error) {
	if !isTerminalTaxpayerStatus(dec.statusReq.ProposedState) {
		return TaxpayerStatusView{}, false, nil
	}
	switch {
	case approve && dec.statusReq.DecisionState == TypeStatusRequestApproved:
		if err := s.queueDeregistrationFinalPeriodTx(ctx, tx, dec.statusReq, now); err != nil {
			return TaxpayerStatusView{}, true, err
		}
	case !approve && dec.statusReq.DecisionState == TypeStatusRequestRejected:
		if err := s.queueDeregistrationRestoreTx(ctx, tx, dec.statusReq, dec.statusReq.DecisionReason, now); err != nil {
			return TaxpayerStatusView{}, true, err
		}
	default:
		return TaxpayerStatusView{}, false, nil
	}
	view, err := s.taxpayerStatusViewCore(ctx, tx, dec.data, today, &dec.statusReq)
	return view, true, err
}
