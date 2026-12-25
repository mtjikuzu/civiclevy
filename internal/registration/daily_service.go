package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Qualifying activity kinds counted by the dormancy policy.
const (
	ActivityRegistration         = "registration"
	ActivityProfileChange        = "profile_change"
	ActivityTypeActivation       = "type_activation"
	ActivityTypeReactivation     = "type_reactivation"
	ActivityTaxpayerReactivation = "taxpayer_reactivation"
	ActivityVATFiling            = "vat_filing"
)

const (
	stageActivateDue                    = "activate_due_types"
	stageCheckDormancy                  = "check_dormancy"
	stageRecheckSuspensionClearance     = "recheck_suspension_clearance"
	stageRecheckDeregistrationClearance = "recheck_deregistration_clearance"
	stageExpireMandates                 = "expire_mandates"
	stageOpenPromotionTransfers         = "open_promotion_transfers"
	suspensionClearanceRecheckKind      = "suspension_clearance_recheck"
	deregistrationClearanceRecheckKind  = "deregistration_clearance_recheck"
	dormancyReason                      = "inactivity_threshold_reached"
	missingActivityReason               = "missing_activity_history"
	fallbackDormancyDays                = 365
)

type dormancyOutcome int

const (
	dormancyStale dormancyOutcome = iota
	dormancyPending
	dormancyRecentActivity
	dormancyException
	dormancyTransitioned
)

type dormancyCandidate struct {
	Taxpayer     string
	Party        string
	TIN          string
	RegisteredOn string
	Office       string
}

type dormancyDecision struct {
	outcome    dormancyOutcome
	transition DormantTransition
	exception  DormancyException
}

// ScheduledServicePrincipal is the named service identity used by the daily
// scheduler for automatic status transitions.
func ScheduledServicePrincipal() auth.Principal {
	return auth.Principal{
		ID:    domain.PrincipalID("principal-service"),
		Roles: []auth.Role{auth.RoleService},
	}
}

// NextDailyRun returns the next UTC instant at the pack's daily run time.
func NextDailyRun(now time.Time, at string) (time.Time, error) {
	parsed, err := time.Parse("15:04", at)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse daily run time: %w", err)
	}
	now = now.UTC()
	next := time.Date(now.Year(), now.Month(), now.Day(), parsed.Hour(), parsed.Minute(), 0, 0, time.UTC)
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next, nil
}

func (s *Service) dormancyDays() int {
	if s.pack != nil && s.pack.Scheduling.DormancyDays > 0 {
		return s.pack.Scheduling.DormancyDays
	}
	return fallbackDormancyDays
}

func elapsedCalendarDays(fromDay, toDay string) (int, error) {
	from, err := parseDay(fromDay)
	if err != nil {
		return 0, err
	}
	to, err := parseDay(toDay)
	if err != nil {
		return 0, err
	}
	return int(to.Sub(from) / (24 * time.Hour)), nil
}

type taxpayerActivityInput struct {
	taxpayerRef string
	kind        string
	day         string
	source      string
	actor       domain.PrincipalID
	office      string
	now         time.Time
	requestID   string
}

// recordTaxpayerActivity appends one qualifying activity inside tx. It locks
// the taxpayer row so a concurrent daily dormancy recheck observes activity in
// mutation order.
func (s *Service) recordTaxpayerActivity(ctx context.Context, tx pgx.Tx, in taxpayerActivityInput) error {
	return appendTaxpayerActivity(ctx, tx, in)
}

// appendTaxpayerActivity appends one qualifying activity row inside tx after
// locking the taxpayer row.
func appendTaxpayerActivity(ctx context.Context, tx pgx.Tx, in taxpayerActivityInput) error {
	found, err := lockTaxpayer(ctx, tx, in.taxpayerRef)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("record taxpayer activity: taxpayer %s not found", in.taxpayerRef)
	}
	return insertTaxpayerActivity(ctx, tx, in)
}

func insertTaxpayerActivity(ctx context.Context, tx pgx.Tx, in taxpayerActivityInput) error {
	activityDay, err := parseDay(in.day)
	if err != nil {
		return fmt.Errorf("record taxpayer activity: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO taxpayer_activity
		 (taxpayer, kind, activity_date, source, actor, office, recorded_at, correlation_reference)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		in.taxpayerRef, in.kind, activityDay, in.source, string(in.actor),
		officeOr(in.office, fallbackOffice), in.now, in.requestID,
	); err != nil {
		return fmt.Errorf("record taxpayer activity: %w", err)
	}
	return nil
}

func latestTaxpayerActivity(ctx context.Context, db store.DBTX, taxpayer string) (string, bool, error) {
	var activityDate string
	err := db.QueryRow(ctx,
		`SELECT to_char(activity_date, 'YYYY-MM-DD')
		 FROM taxpayer_activity
		 WHERE taxpayer = $1
		 ORDER BY activity_date DESC, id DESC
		 LIMIT 1`, taxpayer,
	).Scan(&activityDate)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("load latest taxpayer activity: %w", err)
	}
	return activityDate, true, nil
}

func newDueWorkResult(day string) DueWorkResult {
	return DueWorkResult{
		Date: day, Day: day,
		Activated: []TypeRegistration{}, Completed: []TypeRegistration{},
		Dormant: []DormantTransition{}, Exceptions: []DormancyException{},
		Order: []DailyWorkStep{},
	}
}

func (s *Service) runDailyWork(ctx context.Context, actor auth.Principal, requestID string,
	req DueWorkRequest, now time.Time) (DueWorkResult, error) {
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID)
	day := dueWorkDay(req, now, s.pack)
	if !s.dailyMu.TryLock() {
		result := newDueWorkResult(day)
		result.AlreadyRunning = true
		return result, nil
	}
	defer s.dailyMu.Unlock()

	var out DueWorkResult
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := s.runDailyWorkTx(ctx, tx, actor, requestID, req, now)
		if err == nil {
			out = result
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
			if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: purposeTaxpayerStatus, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return DueWorkResult{}, err
	}
	return s.finishDailyWork(ctx, requestID, out, outcomeErr)
}

func (s *Service) finishDailyWork(ctx context.Context, requestID string,
	out DueWorkResult, outcomeErr error,
) (DueWorkResult, error) {
	if outcomeErr != nil {
		return DueWorkResult{}, outcomeErr
	}
	if s.dailyWorkHook != nil {
		if err := s.dailyWorkHook(ctx, requestID); err != nil {
			return DueWorkResult{}, err
		}
	}
	return out, nil
}

// monitorDueWorkTx runs the suspension expiry, accreditation expiry and
// clearance recheck stages in pack order.
func (s *Service) monitorDueWorkTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, day string, now time.Time, result *DueWorkResult) error {
	if err := s.escalateRegistrationDeadlines(ctx, tx, string(actor.ID), requestID, now); err != nil {
		return err
	}
	if err := s.monitorSuspensionExpiryTx(ctx, tx, actor, requestID, day, now, result); err != nil {
		return err
	}
	if err := s.monitorAccreditationExpiryTx(ctx, tx, string(actor.ID), requestID, day, now, result); err != nil {
		return err
	}
	if err := s.queueExpiryReminders(ctx, tx, day, now); err != nil {
		return err
	}
	return s.recheckSuspensionClearanceTx(ctx, tx, actor, requestID, now, result)
}

func (s *Service) runDailyWorkTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string,
	req DueWorkRequest, now time.Time) (DueWorkResult, error) {
	if err := s.authorizeDueWork(actor); err != nil {
		return DueWorkResult{}, refuse(refusalTargetDueWork, refusalOffice(actor), err)
	}
	day := dueWorkDay(req, now, s.pack)
	if !validDay(day) {
		return DueWorkResult{}, refuse(refusalTargetDueWork, refusalOffice(actor),
			validationError(issueList{{Pointer: datePointer, Reason: reasonInvalidDate, Detail: detailInvalidDate}}))
	}
	result := newDueWorkResult(day)
	locked, previousRunDay, err := lockDailyRunState(ctx, tx)
	if err != nil {
		return DueWorkResult{}, err
	}
	if !locked {
		result.AlreadyRunning = true
		return result, nil
	}
	result.PreviousRunDay = previousRunDay
	result.CatchUp = previousRunDay == "" || previousRunDay < day
	// Pack order: expire passes, activate due types, then check dormancy.
	if err := s.expirePasses(ctx, tx, actor.ID, requestID, now, &result); err != nil {
		return DueWorkResult{}, err
	}
	if err := s.expireMandatesTx(ctx, tx, actor, requestID, day, now, &result); err != nil {
		return DueWorkResult{}, err
	}
	if err := s.activateDueWorkTx(ctx, tx, actor, requestID, day, now, &result); err != nil {
		return DueWorkResult{}, err
	}
	if err := s.checkDormancyTx(ctx, tx, actor, requestID, day, now, &result); err != nil {
		return DueWorkResult{}, err
	}
	if err := s.monitorSuspensionRequestsTx(ctx, tx, actor, requestID, day, now, &result); err != nil {
		return DueWorkResult{}, err
	}
	if err := s.monitorDueWorkTx(ctx, tx, actor, requestID, day, now, &result); err != nil {
		return DueWorkResult{}, err
	}
	if err := s.recheckDeregistrationClearanceTx(ctx, tx, actor, requestID, now, &result); err != nil {
		return DueWorkResult{}, err
	}
	if err := s.reviewAnnualSegments(ctx, tx, actor, requestID, day, now, &result); err != nil {
		return DueWorkResult{}, err
	}
	result.ActivatedCount = len(result.Activated)
	result.Completed = result.Activated
	result.DormantCount = len(result.Dormant)
	result.ExceptionCount = len(result.Exceptions)
	if err := updateDailyRunState(ctx, tx, day, now, result.ActivatedCount, result.DormantCount); err != nil {
		return DueWorkResult{}, err
	}
	return result, nil
}

func (s *Service) activateDueWorkTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID,
	day string, now time.Time, result *DueWorkResult) error {
	due, err := loadDueApprovedRegistrations(ctx, tx, day)
	if err != nil {
		return err
	}
	for i := range due {
		reg := due[i]
		partyInfo, found, err := s.partyForTypeRegistration(ctx, tx, reg)
		if err != nil {
			return err
		}
		office := fallbackOffice
		if found {
			office = partyInfo.Office
		}
		activated, err := s.activateTypeRegistrationTx(ctx, tx, typeActivationInput{reg: &reg, actor: actor.ID, office: office, channel: channelService, day: day, now: now, requestID: requestID})
		if err != nil {
			if errors.Is(err, ErrStateConflict) {
				continue
			}
			return err
		}
		if !activated {
			result.BlockedCount++
			continue
		}
		if err := hydrateTypeRegistration(ctx, tx, &reg, s.pack); err != nil {
			return err
		}
		result.Activated = append(result.Activated, reg)
		result.Order = append(result.Order, DailyWorkStep{
			Stage: stageActivateDue, Kind: ActivityTypeActivation,
			Target: reg.Reference, Reference: reg.Reference,
		})
	}
	return nil
}

func loadDormancyCandidates(ctx context.Context, db store.DBTX) ([]dormancyCandidate, error) {
	rows, err := db.Query(ctx,
		`SELECT t.reference, t.party, t.tin, to_char(t.registered_on, 'YYYY-MM-DD'), p.office
		 FROM taxpayer t
		 JOIN party p ON p.reference = t.party
		 WHERE t.status = $1
		 ORDER BY t.registered_on, t.reference`, TaxpayerStatusActive,
	)
	if err != nil {
		return nil, fmt.Errorf("load dormancy candidates: %w", err)
	}
	defer rows.Close()
	out := make([]dormancyCandidate, 0)
	for rows.Next() {
		var candidate dormancyCandidate
		if err := rows.Scan(&candidate.Taxpayer, &candidate.Party, &candidate.TIN,
			&candidate.RegisteredOn, &candidate.Office); err != nil {
			return nil, fmt.Errorf("scan dormancy candidate: %w", err)
		}
		out = append(out, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dormancy candidates: %w", err)
	}
	return out, nil
}

func (s *Service) checkDormancyTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID,
	day string, now time.Time, result *DueWorkResult) error {
	candidates, err := loadDormancyCandidates(ctx, tx)
	if err != nil {
		return err
	}
	threshold := s.dormancyDays()
	for i := range candidates {
		decision, err := s.recheckDormancyCandidate(ctx, tx, dormancyCheckInput{
			actor: actor, requestID: requestID, candidate: candidates[i], day: day, now: now, threshold: threshold,
		})
		if err != nil {
			return err
		}
		switch decision.outcome {
		case dormancyStale:
			result.SkippedStale++
		case dormancyPending:
			result.SkippedPending++
		case dormancyRecentActivity:
			result.SkippedActivity++
		case dormancyException:
			result.Exceptions = append(result.Exceptions, decision.exception)
		case dormancyTransitioned:
			result.Dormant = append(result.Dormant, decision.transition)
			result.Order = append(result.Order, DailyWorkStep{
				Stage: stageCheckDormancy, Kind: DecisionDormant,
				Target: decision.transition.Taxpayer, Reference: decision.transition.TIN,
			})
		}
	}
	return nil
}

type dormancyCheckInput struct {
	actor        auth.Principal
	requestID    string
	candidate    dormancyCandidate
	day          string
	now          time.Time
	threshold    int
	activityDate string
	inactiveDays int
	revision     int
}

func (s *Service) recheckDormancyCandidate(ctx context.Context, tx pgx.Tx, in dormancyCheckInput) (dormancyDecision, error) {
	candidate, day, now, threshold := in.candidate, in.day, in.now, in.threshold
	state, revision, found, err := loadTaxpayerStatusState(ctx, tx, candidate.Taxpayer, true)
	if err != nil {
		return dormancyDecision{}, err
	}
	if !found || state != TaxpayerStatusActive {
		return dormancyDecision{outcome: dormancyStale}, nil
	}
	pending, err := pendingTaxpayerStatusRequest(ctx, tx, candidate.Taxpayer)
	if err != nil {
		return dormancyDecision{}, err
	}
	if pending {
		return dormancyDecision{outcome: dormancyPending}, nil
	}
	activityDate, hasActivity, err := latestTaxpayerActivity(ctx, tx, candidate.Taxpayer)
	if err != nil {
		return dormancyDecision{}, err
	}
	if !hasActivity {
		return s.recordMissingActivityException(ctx, tx, candidate.Taxpayer, day, now)
	}
	inactiveDays, err := elapsedCalendarDays(activityDate, day)
	if err != nil {
		return dormancyDecision{}, err
	}
	if inactiveDays < threshold {
		return dormancyDecision{outcome: dormancyRecentActivity}, nil
	}
	in.activityDate, in.inactiveDays, in.revision = activityDate, inactiveDays, revision
	return s.transitionDormancy(ctx, tx, in)
}

func (s *Service) recordMissingActivityException(ctx context.Context, tx pgx.Tx, taxpayer, day string,
	now time.Time) (dormancyDecision, error) {
	dayTime, err := parseDay(day)
	if err != nil {
		return dormancyDecision{}, err
	}
	tag, err := tx.Exec(ctx,
		`INSERT INTO taxpayer_dormancy_exception (taxpayer, day, reason, recorded_at)
		 VALUES ($1, $2, $3, $4)
		 ON CONFLICT (taxpayer, day) DO NOTHING`,
		taxpayer, dayTime, missingActivityReason, now,
	)
	if err != nil {
		return dormancyDecision{}, fmt.Errorf("record dormancy exception: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return dormancyDecision{outcome: dormancyStale}, nil
	}
	return dormancyDecision{
		outcome:   dormancyException,
		exception: DormancyException{Taxpayer: taxpayer, Day: day, Reason: missingActivityReason},
	}, nil
}

func (s *Service) transitionDormancy(ctx context.Context, tx pgx.Tx, in dormancyCheckInput) (dormancyDecision, error) {
	actor, requestID, candidate := in.actor, in.requestID, in.candidate
	activityDate, inactiveDays, revision := in.activityDate, in.inactiveDays, in.revision
	day, now := in.day, in.now
	event, ok := TaxpayerStatusTransition(TaxpayerStatusActive, TaxpayerStatusDormant)
	if !ok {
		return dormancyDecision{}, domain.NewConflict(domain.ReasonTaxpayerStatusRefused, "/status", "taxpayer status does not allow dormancy")
	}
	updated, err := transitionTaxpayerDormantRow(ctx, tx, candidate.Taxpayer, revision)
	if err != nil {
		return dormancyDecision{}, err
	}
	if !updated {
		return dormancyDecision{outcome: dormancyStale}, nil
	}
	office := officeOr(candidate.Office, fallbackOffice)
	if err := s.writeHistory(ctx, tx, historyInput{target: candidate.Taxpayer, revision: revision, action: event.Action, actor: actor.ID, office: office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: dormancyReason, purpose: purposeTaxpayerStatus, channel: channelService, requestID: requestID, taxpayerReference: candidate.Taxpayer, effectiveDate: day}); err != nil {
		return dormancyDecision{}, err
	}
	if err := s.recordTaxpayerStatusDecision(ctx, tx, taxpayerStatusDecisionRecord{
		target: candidate.Taxpayer, revision: revision, action: DecisionDormant,
		actor: actor.ID, office: office, reason: dormancyReason, now: now,
	}); err != nil {
		return dormancyDecision{}, err
	}
	return dormancyDecision{
		outcome: dormancyTransitioned,
		transition: DormantTransition{
			Taxpayer: candidate.Taxpayer, TIN: candidate.TIN,
			PreviousState: TaxpayerStatusActive, NextState: TaxpayerStatusDormant,
			ActivityDate: activityDate, InactiveDays: inactiveDays,
			EffectiveDate: day, Revision: revision + 1,
		},
	}, nil
}

func transitionTaxpayerDormantRow(ctx context.Context, db store.DBTX, reference string, revision int) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE taxpayer
		 SET status = $3, revision = revision + 1
		 WHERE reference = $1 AND revision = $2 AND status = $4`,
		reference, revision, TaxpayerStatusDormant, TaxpayerStatusActive,
	)
	if err != nil {
		return false, fmt.Errorf("transition taxpayer to dormant: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func lockDailyRunState(ctx context.Context, db store.DBTX) (bool, string, error) {
	var previous string
	err := db.QueryRow(ctx,
		`SELECT COALESCE(to_char(last_run_day, 'YYYY-MM-DD'), '')
		 FROM daily_run_state
		 WHERE id = 1
		 FOR UPDATE SKIP LOCKED`,
	).Scan(&previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("lock daily run state: %w", err)
	}
	return true, previous, nil
}

func updateDailyRunState(ctx context.Context, db store.DBTX, day string, now time.Time,
	activated, dormant int) error {
	dayTime, err := parseDay(day)
	if err != nil {
		return err
	}
	if _, err := db.Exec(ctx,
		`UPDATE daily_run_state
		 SET last_run_day = $1, last_run_at = $2,
		     last_activated_count = $3, last_dormant_count = $4
		 WHERE id = 1`,
		dayTime, now, activated, dormant,
	); err != nil {
		return fmt.Errorf("update daily run state: %w", err)
	}
	return nil
}

// RunDailyWork processes the pack-ordered daily run for the clock's current day
// and catches up any due work missed during downtime.
func (s *Service) RunDailyWork(ctx context.Context, actor auth.Principal, requestID string) (DueWorkResult, error) {
	now := s.clock.Now().UTC()
	return s.runDailyWork(ctx, actor, requestID, DueWorkRequest{Date: localDay(s.pack, now)}, now)
}

// RunScheduledDaily is the entry point used by the startup catch-up and daily
// timer. It runs under the named service identity.
func (s *Service) RunScheduledDaily(ctx context.Context, requestID string) (DueWorkResult, error) {
	return s.RunDailyWork(audit.WithOrigin(ctx, "daily_scheduler"), ScheduledServicePrincipal(), requestID)
}
