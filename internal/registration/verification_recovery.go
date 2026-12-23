package registration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Verification outcomes persisted for one provider attempt. The first five
// reuse R11b's outcome vocabulary so existing history and holds remain stable.
const (
	CheckOutcomePending         = "pending"
	CheckOutcomePassed          = "passed"
	CheckOutcomeFailed          = "failed"
	CheckOutcomeInapplicable    = "inapplicable"
	CheckOutcomeMissingEvidence = "missing_evidence"
	CheckOutcomeBlocked         = "blocked"
	CheckOutcomeUnavailable     = "unavailable"
	CheckOutcomeTimeout         = "timeout"
	CheckOutcomeMalformed       = "malformed"
)

// History actions written by verification recovery.
const (
	ActionCheckCycleAuthorised = "verification_cycle_authorised"
	ActionCheckResultIgnored   = "verification_result_ignored"
	checkAuditStale            = "stale"
	defaultCheckAttempts       = 3
	defaultCheckTimeoutSeconds = 2
	defaultCheckRetryDelay     = time.Minute
)

// Provider sentinel errors returned by the Receiver abstraction. Any other
// receiver failure is treated as an outage so a provider cannot fail a
// submission transaction instead of holding it.
var (
	ErrCheckPending        = errors.New("check result pending")
	ErrProviderUnavailable = errors.New("check provider unavailable")
	ErrProviderTimeout     = errors.New("check provider timed out")
	ErrMalformedCheckReply = errors.New("malformed check reply")
	ErrStaleCheckResult    = domain.NewConflict(domain.ReasonCheckStale, pointerAttempt, "check result is stale")
	ErrCheckResultConflict = domain.NewConflict(domain.ReasonCheckResultConflict, pointerAttempt, "check result conflicts with recorded outcome")
)

// CheckAttempt is one persisted provider attempt. (Application, Revision,
// Provider, Cycle, Attempt) is the stable identity used to accept or reject a
// result without letting an older result touch newer state.
type CheckAttempt struct {
	ID             int64      `json:"id"`
	Application    string     `json:"application"`
	Revision       int        `json:"revision"`
	Provider       string     `json:"provider"`
	Cycle          int        `json:"cycle"`
	Attempt        int        `json:"attempt"`
	Outcome        string     `json:"outcome"`
	Reason         string     `json:"reason,omitempty"`
	AttemptedAt    time.Time  `json:"attempted_at"`
	Deadline       *time.Time `json:"deadline,omitempty"`
	NextRetry      *time.Time `json:"next_retry,omitempty"`
	ResolvedAt     *time.Time `json:"resolved_at,omitempty"`
	EvidenceToken  string     `json:"evidence_token,omitempty"`
	BasisReference string     `json:"basis_reference,omitempty"`
	Exhausted      bool       `json:"exhausted"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// CheckResultDelivery is a provider result for one persisted attempt.
// Identity fields select the attempt; Outcome is the provider verdict.
type CheckResultDelivery struct {
	Application    string `json:"application"`
	Revision       int    `json:"revision"`
	Provider       string `json:"provider"`
	Cycle          int    `json:"cycle"`
	Attempt        int    `json:"attempt"`
	Outcome        string `json:"outcome"`
	Reason         string `json:"reason,omitempty"`
	EvidenceToken  string `json:"evidence_token,omitempty"`
	BasisReference string `json:"basis_reference,omitempty"`
}

// CheckResultRequest is a provider's late verdict for one persisted attempt,
// posted by the simulated provider gateway. The application comes from the
// route; the attempt identity selects exactly one attempt. The basis is never
// taken from the caller: the attempt keeps the grant it was dispatched under.
type CheckResultRequest struct {
	Revision      *int   `json:"revision"`
	Provider      string `json:"provider"`
	Cycle         *int   `json:"cycle"`
	Attempt       *int   `json:"attempt"`
	Outcome       string `json:"outcome"`
	Reason        string `json:"reason,omitempty"`
	EvidenceToken string `json:"evidence_token,omitempty"`
}

// CheckResultReceipt reports what a delivered provider result did. Applied is
// false when the same verdict was already recorded for the attempt.
type CheckResultReceipt struct {
	Applied bool         `json:"applied"`
	Attempt CheckAttempt `json:"attempt"`
}

// NewCheckCycleRequest authorises a fresh bounded cycle for exhausted
// verification checks. Provider may be omitted to restart every exhausted
// check on the revision; unrelated holds are never changed.
type NewCheckCycleRequest struct {
	Revision *int    `json:"revision"`
	Provider string  `json:"provider,omitempty"`
	Reason   *string `json:"reason"`
}

// CheckProcessingResult reports attempt transitions applied by ProcessDueChecks.
type CheckProcessingResult struct {
	Processed int            `json:"processed"`
	Attempts  []CheckAttempt `json:"attempts,omitempty"`
}

type checkAttemptSchedule struct {
	Cycle   int
	Attempt int
	Now     time.Time
}

type pendingCheckInsert struct {
	Application string
	Revision    int
	Provider    string
	Cycle       int
	Attempt     int
	Deadline    time.Time
	Basis       string
	Now         time.Time
}

type checkAuditMeta struct {
	Revision  int
	Delivery  CheckResultDelivery
	Outcome   string
	Reason    string
	Actor     domain.PrincipalID
	RequestID string
}

type holdReconcile struct {
	Actor     domain.PrincipalID
	RequestID string
	Now       time.Time
	Channel   string
}

type deliveryAction struct {
	App       Application
	Delivery  CheckResultDelivery
	Actor     auth.Principal
	RequestID string
	Now       time.Time
}

const checkAttemptColumns = `id, application, revision, provider, cycle, attempt,
	outcome, reason, attempted_at, deadline, next_retry, resolved_at,
	evidence_token, basis_reference, exhausted, updated_at`

func scanCheckAttempt(scanner rowScanner) (CheckAttempt, error) {
	var a CheckAttempt
	err := scanner.Scan(
		&a.ID, &a.Application, &a.Revision, &a.Provider, &a.Cycle, &a.Attempt,
		&a.Outcome, &a.Reason, &a.AttemptedAt, &a.Deadline, &a.NextRetry, &a.ResolvedAt,
		&a.EvidenceToken, &a.BasisReference, &a.Exhausted, &a.UpdatedAt,
	)
	return a, err
}

func insertPendingCheckAttempt(ctx context.Context, db store.DBTX, in pendingCheckInsert) (CheckAttempt, error) {
	a, err := scanCheckAttempt(db.QueryRow(ctx,
		`INSERT INTO verification_check
		 (application, revision, provider, cycle, attempt, outcome, reason,
		  attempted_at, deadline, basis_reference, updated_at)
		 VALUES ($1, $2, $3, $4, $5, 'pending', '', $6, $7, $8, $6)
		 RETURNING `+checkAttemptColumns,
		in.Application, in.Revision, in.Provider, in.Cycle, in.Attempt, in.Now, in.Deadline, in.Basis,
	))
	if err != nil {
		return CheckAttempt{}, fmt.Errorf("insert pending verification check: %w", err)
	}
	return a, nil
}

func (s *Service) finalizeCheckAttempt(ctx context.Context, tx pgx.Tx, a CheckAttempt,
	reply checkReply, now time.Time) (CheckAttempt, bool, error) {
	a.Outcome = reply.outcome
	a.Reason = reply.reason
	a.ResolvedAt = &now
	a.Deadline = nil
	a.NextRetry = nil
	a.Exhausted = false
	if reply.evidence != "" {
		a.EvidenceToken = reply.evidence
	}
	if reply.basis != "" {
		a.BasisReference = reply.basis
	}
	if retryableCheckOutcome(reply.outcome) {
		if a.Attempt < s.maxAttemptsPerCycle() {
			next := now.Add(s.retryDelay(a.Attempt))
			a.NextRetry = &next
		} else {
			a.Exhausted = true
		}
	}
	a.UpdatedAt = now
	tag, err := tx.Exec(ctx,
		`UPDATE verification_check
		 SET outcome = $2, reason = $3, deadline = NULL, next_retry = $4,
		     resolved_at = $5,
		     evidence_token = CASE WHEN $6 <> '' THEN $6 ELSE evidence_token END,
		     basis_reference = CASE WHEN $7 <> '' THEN $7 ELSE basis_reference END,
		     exhausted = $8, updated_at = $5
		 WHERE id = $1 AND outcome = 'pending'`,
		a.ID, a.Outcome, a.Reason, a.NextRetry, now, reply.evidence, reply.basis, a.Exhausted,
	)
	if err != nil {
		return CheckAttempt{}, false, fmt.Errorf("finalize verification check: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return CheckAttempt{}, false, nil
	}
	return a, true, nil
}

func loadCheckAttempt(ctx context.Context, db store.DBTX, d CheckResultDelivery, forUpdate bool) (CheckAttempt, bool, error) {
	query := `SELECT ` + checkAttemptColumns + ` FROM verification_check
		WHERE application = $1 AND revision = $2 AND provider = $3 AND cycle = $4 AND attempt = $5`
	if forUpdate {
		query += " FOR UPDATE"
	}
	a, err := scanCheckAttempt(db.QueryRow(ctx, query, d.Application, d.Revision, d.Provider, d.Cycle, d.Attempt))
	if errors.Is(err, pgx.ErrNoRows) {
		return CheckAttempt{}, false, nil
	}
	if err != nil {
		return CheckAttempt{}, false, fmt.Errorf("load verification check: %w", err)
	}
	return a, true, nil
}

func loadLatestCheckForProvider(ctx context.Context, db store.DBTX, application string, revision int, provider string) (CheckAttempt, bool, error) {
	a, err := scanCheckAttempt(db.QueryRow(ctx,
		`SELECT `+checkAttemptColumns+` FROM verification_check
		 WHERE application = $1 AND revision = $2 AND provider = $3
		 ORDER BY cycle DESC, attempt DESC, id DESC LIMIT 1`,
		application, revision, provider,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return CheckAttempt{}, false, nil
	}
	if err != nil {
		return CheckAttempt{}, false, fmt.Errorf("load latest verification check: %w", err)
	}
	return a, true, nil
}

func loadLatestChecks(ctx context.Context, db store.DBTX, application string, revision int) (map[string]CheckAttempt, error) {
	rows, err := db.Query(ctx,
		`SELECT DISTINCT ON (provider) id, application, revision, provider, cycle, attempt,
         COALESCE(r.outcome,c.outcome), c.reason, attempted_at, deadline, next_retry, resolved_at,
         evidence_token, basis_reference, c.exhausted AND r.outcome IS NULL, updated_at
         FROM verification_check c LEFT JOIN verification_review r USING(application,revision,provider,cycle,attempt)
		 WHERE application = $1 AND revision = $2
		 ORDER BY provider, cycle DESC, attempt DESC, id DESC`,
		application, revision,
	)
	if err != nil {
		return nil, fmt.Errorf("load verification checks: %w", err)
	}
	defer rows.Close()
	out := make(map[string]CheckAttempt)
	for rows.Next() {
		a, scanErr := scanCheckAttempt(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan verification check: %w", scanErr)
		}
		out[a.Provider] = a
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate verification checks: %w", err)
	}
	return out, nil
}

func loadDueCheckAttempts(ctx context.Context, db store.DBTX, application string, revision int, now time.Time) ([]CheckAttempt, error) {
	rows, err := db.Query(ctx,
		`SELECT `+checkAttemptColumns+` FROM verification_check
		 WHERE application = $1 AND revision = $2
		   AND ((outcome = 'pending' AND deadline IS NOT NULL AND deadline <= $3)
		        OR (next_retry IS NOT NULL AND next_retry <= $3))
		 ORDER BY provider, cycle, attempt, id
		 FOR UPDATE`,
		application, revision, now,
	)
	if err != nil {
		return nil, fmt.Errorf("load due verification checks: %w", err)
	}
	defer rows.Close()
	out := make([]CheckAttempt, 0)
	for rows.Next() {
		a, scanErr := scanCheckAttempt(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan due verification check: %w", scanErr)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due verification checks: %w", err)
	}
	return out, nil
}

func (s *Service) maxAttemptsPerCycle() int {
	attempts := defaultCheckAttempts
	if s.pack != nil && s.pack.Checks.AttemptsPerCycle > 0 {
		attempts = min(s.pack.Checks.AttemptsPerCycle, defaultCheckAttempts)
	}
	return attempts
}

func (s *Service) checkTimeout() time.Duration {
	seconds := defaultCheckTimeoutSeconds
	if s.pack != nil && s.pack.Checks.TimeoutSeconds > 0 {
		seconds = s.pack.Checks.TimeoutSeconds
	}
	return time.Duration(seconds) * time.Second
}

func (s *Service) retryDelay(failedAttempt int) time.Duration {
	if s.pack != nil {
		index := failedAttempt - 1
		if index >= 0 && index < len(s.pack.Checks.RetryDelaySeconds) {
			if delay := s.pack.Checks.RetryDelaySeconds[index]; delay > 0 {
				return time.Duration(delay) * time.Second
			}
		}
	}
	return defaultCheckRetryDelay
}

func retryableCheckOutcome(outcome string) bool {
	switch outcome {
	case CheckOutcomeUnavailable, CheckOutcomeTimeout, CheckOutcomeMalformed:
		return true
	default:
		return false
	}
}

func verificationHoldReason(provider string, exhausted bool) string {
	if exhausted {
		return provider + "_verification_exhausted"
	}
	return provider + "_verification_pending"
}

func (s *Service) recordCheckAttemptHistory(ctx context.Context, tx pgx.Tx, app Application, a CheckAttempt,
	actor domain.PrincipalID, requestID string) error {
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target:               app.Reference,
		TargetRevision:       app.Revision,
		Action:               verificationAction,
		Actor:                actor,
		Office:               officeOr(app.Office, fallbackOffice),
		Outcome:              a.Outcome,
		Reason:               a.Reason,
		Purpose:              a.Provider,
		BasisReference:       a.BasisReference,
		Channel:              channelService,
		CorrelationReference: requestID,
		ChangedFields:        []string{fieldCycle, fieldAttempt},
	})
}

func (s *Service) recordIgnoredCheckResult(ctx context.Context, tx pgx.Tx, app Application, meta checkAuditMeta) error {
	revision := meta.Revision
	if revision < 1 {
		revision = app.Revision
	}
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target:               app.Reference,
		TargetRevision:       revision,
		Action:               ActionCheckResultIgnored,
		Actor:                meta.Actor,
		Office:               officeOr(app.Office, fallbackOffice),
		Outcome:              meta.Outcome,
		Reason:               meta.Reason,
		Purpose:              meta.Delivery.Provider,
		Channel:              channelService,
		CorrelationReference: meta.RequestID,
		ChangedFields:        []string{"provider", fieldCycle, fieldAttempt},
	})
}

func normalizeDeliveredOutcome(outcome, reason string) (string, string) {
	outcome = strings.TrimSpace(outcome)
	if outcome == "" {
		return CheckOutcomeMalformed, reasonMalformed
	}
	switch outcome {
	case CheckOutcomePassed, CheckOutcomeFailed, CheckOutcomeBlocked,
		CheckOutcomeMissingEvidence, CheckOutcomeInapplicable,
		CheckOutcomeUnavailable, CheckOutcomeTimeout:
		if reason == "" {
			reason = outcome
		}
		return outcome, reason
	case CheckOutcomeMalformed:
		if reason == "" {
			reason = reasonMalformed
		}
		return CheckOutcomeMalformed, reason
	default:
		return CheckOutcomeMalformed, reasonMalformed
	}
}

// startSubmissionChecks persists an attempt for every provider and records the
// R11b history outcome vocabulary. Required checks that did not pass remain
// held; transient failures schedule bounded retries.
func (s *Service) startSubmissionChecks(ctx context.Context, tx pgx.Tx, app Application,
	req CheckRequest, gate CheckResult) (CheckResult, error) {
	now := s.clock.Now().UTC()
	for _, check := range s.checksFor(app) {
		attempt, err := s.startCheckAttempt(ctx, tx, app, check, req,
			checkAttemptSchedule{Cycle: 1, Attempt: 1, Now: now})
		if err != nil {
			return CheckResult{}, err
		}
		if check.required && attempt.Outcome != CheckOutcomePassed || !check.required && attempt.Outcome != CheckOutcomeInapplicable {
			gate.Clear = false
			gate.Reasons = append(gate.Reasons, verificationHoldReason(check.recipient, attempt.Exhausted))
		}
	}
	return gate, nil
}

func (s *Service) startCheckAttempt(ctx context.Context, tx pgx.Tx, app Application, check verification,
	req CheckRequest, schedule checkAttemptSchedule) (CheckAttempt, error) {
	deadline := schedule.Now.Add(s.checkTimeout())
	attempt, err := insertPendingCheckAttempt(ctx, tx, pendingCheckInsert{
		Application: app.Reference, Revision: app.Revision, Provider: check.recipient,
		Cycle: schedule.Cycle, Attempt: schedule.Attempt, Deadline: deadline,
		Basis: s.checkBasis(check), Now: schedule.Now,
	})
	if err != nil {
		return CheckAttempt{}, err
	}
	reply := s.dispatchCheck(ctx, check, req)
	if reply.outcome == CheckOutcomePending {
		if err := s.recordCheckAttemptHistory(ctx, tx, app, attempt, req.Actor, req.RequestID); err != nil {
			return CheckAttempt{}, err
		}
		return attempt, nil
	}
	finished, applied, err := s.finalizeCheckAttempt(ctx, tx, attempt, reply, schedule.Now)
	if err != nil {
		return CheckAttempt{}, err
	}
	if !applied {
		return CheckAttempt{}, fmt.Errorf("verification check attempt %d became non-pending unexpectedly", attempt.ID)
	}
	if err := s.recordCheckAttemptHistory(ctx, tx, app, finished, req.Actor, req.RequestID); err != nil {
		return CheckAttempt{}, err
	}
	return finished, nil
}

func (s *Service) checkBasis(check verification) string {
	if s.pack == nil {
		return ""
	}
	for _, grant := range s.pack.Grants {
		if grant.Recipient == check.recipient && grant.Purpose == check.purpose {
			return s.pack.Edition + "/" + grant.Instrument
		}
	}
	return ""
}

func verificationSatisfied(check verification, outcome string) bool {
	if check.required {
		return outcome == CheckOutcomePassed
	}
	return outcome == CheckOutcomeInapplicable
}

func (s *Service) storedCheckOutcome(ctx context.Context, tx pgx.Tx, app Application,
	latest map[string]CheckAttempt, check verification, recorded *map[string]string) (string, bool, error) {
	if attempt, ok := latest[check.recipient]; ok {
		return attempt.Outcome, attempt.Exhausted, nil
	}
	if *recorded == nil {
		loaded, err := loadRecordedVerificationOutcomes(ctx, tx, app.Reference, app.Revision)
		if err != nil {
			return "", false, err
		}
		*recorded = loaded
	}
	return (*recorded)[check.recipient], false, nil
}

// applyStoredVerification derives holds from persisted current attempts without
// dispatching any provider, so resolution and approval consume frozen results.
func (s *Service) applyStoredVerification(ctx context.Context, tx pgx.Tx, app Application, gate CheckResult) (CheckResult, error) {
	latest, err := loadLatestChecks(ctx, tx, app.Reference, app.Revision)
	if err != nil {
		return CheckResult{}, err
	}
	var recorded map[string]string
	for _, check := range s.checksFor(app) {
		outcome, exhausted, err := s.storedCheckOutcome(ctx, tx, app, latest, check, &recorded)
		if err != nil {
			return CheckResult{}, err
		}
		if verificationSatisfied(check, outcome) {
			continue
		}
		gate.Clear = false
		gate.Reasons = append(gate.Reasons, verificationHoldReason(check.recipient, exhausted))
	}
	return gate, nil
}

func loadRecordedVerificationOutcomes(ctx context.Context, db store.DBTX, application string, revision int) (map[string]string, error) {
	rows, err := db.Query(ctx,
		`SELECT DISTINCT ON (purpose) purpose, outcome FROM history_record
		 WHERE target = $1 AND target_revision = $2 AND action = $3
		 ORDER BY purpose, id DESC`,
		application, revision, verificationAction,
	)
	if err != nil {
		return nil, fmt.Errorf("load recorded verification outcomes: %w", err)
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var purpose, outcome string
		if err := rows.Scan(&purpose, &outcome); err != nil {
			return nil, fmt.Errorf("scan recorded verification outcome: %w", err)
		}
		out[purpose] = outcome
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recorded verification outcomes: %w", err)
	}
	return out, nil
}

// reconcileApplicationHolds recomputes the current revision's holds from
// duplicate candidates and persisted verification attempts. It clears or adds
// only the reasons that changed and preserves independent holds.
func (s *Service) reconcileApplicationHolds(ctx context.Context, tx pgx.Tx, app *Application,
	rc holdReconcile) error {
	switch app.State {
	case StateHeld, StateSubmitted:
	default:
		return nil
	}
	open, confirmed, err := candidateCountsTx(ctx, tx, app.Reference, app.Revision)
	if err != nil {
		return err
	}
	gate, err := s.evaluateChecks(ctx, tx, *app, rc.Actor, rc.RequestID)
	if err != nil {
		return err
	}
	holds := preserveReviewHolds(app.Holds, holdList(open, confirmed, gate))
	if app.State == StateHeld {
		return s.reconcileHeldApplication(ctx, tx, app, holds, rc)
	}
	return s.reconcileSubmittedApplication(ctx, tx, app, holds, rc)
}

func (s *Service) reconcileHeldApplication(ctx context.Context, tx pgx.Tx, app *Application,
	holds []string, rc holdReconcile) error {
	if len(holds) == 0 {
		return s.clearHeldApplication(ctx, tx, app, rc)
	}
	if slices.Equal(app.Holds, holds) {
		return nil
	}
	updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision, fromState: StateHeld, toState: StateHeld, holds: holds, now: rc.Now})
	if err != nil {
		return err
	}
	if !updated {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged)
	}
	app.Holds = holds
	app.UpdatedAt = rc.Now
	return nil
}

func (s *Service) clearHeldApplication(ctx context.Context, tx pgx.Tx, app *Application, rc holdReconcile) error {
	event, ok := Transition(StateHeld, StateSubmitted)
	if !ok {
		return domain.NewConflict(domain.ReasonInvalidState, pointerState, "application cannot return to submitted")
	}
	updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision, fromState: StateHeld, toState: StateSubmitted, holds: nil, now: rc.Now})
	if err != nil {
		return err
	}
	if !updated {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged)
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: event.Action, actor: rc.Actor, office: app.Office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: allCurrentCausesClearedReason, purpose: purposeDecision, channel: rc.Channel, requestID: rc.RequestID}); err != nil {
		return err
	}
	if err := s.recordDecision(ctx, tx, decisionInput{app: *app, action: DecisionSubmitted, actor: rc.Actor, reason: allCurrentCausesClearedReason, packVersion: app.PackVersion, now: rc.Now}); err != nil {
		return err
	}
	app.State = StateSubmitted
	app.Holds = []string{}
	app.UpdatedAt = rc.Now
	return nil
}

func (s *Service) reconcileSubmittedApplication(ctx context.Context, tx pgx.Tx, app *Application,
	holds []string, rc holdReconcile) error {
	if len(holds) == 0 {
		return nil
	}
	event, ok := Transition(StateSubmitted, StateHeld)
	if !ok {
		return domain.NewConflict(domain.ReasonInvalidState, pointerState, "application cannot be held")
	}
	updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision, fromState: StateSubmitted, toState: StateHeld, holds: holds, now: rc.Now})
	if err != nil {
		return err
	}
	if !updated {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged)
	}
	reason := strings.Join(holds, ",")
	if err := s.writeHistory(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: event.Action, actor: rc.Actor, office: app.Office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: reason, purpose: purposeDecision, channel: rc.Channel, requestID: rc.RequestID}); err != nil {
		return err
	}
	if err := s.recordDecision(ctx, tx, decisionInput{app: *app, action: DecisionHeld, actor: rc.Actor, reason: reason, packVersion: app.PackVersion, now: rc.Now}); err != nil {
		return err
	}
	app.State = StateHeld
	app.Holds = holds
	app.UpdatedAt = rc.Now
	return nil
}

func (s *Service) dueCheckApplications(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.store.Query(ctx,
		`SELECT DISTINCT c.application
		 FROM verification_check c
		 JOIN party_application a
		   ON a.reference = c.application AND a.revision = c.revision
		 WHERE a.state IN ('held', 'submitted')
		   AND ((c.outcome = 'pending' AND c.deadline IS NOT NULL AND c.deadline <= $1)
		        OR (c.next_retry IS NOT NULL AND c.next_retry <= $1))
		 ORDER BY c.application`, now,
	)
	if err != nil {
		return nil, fmt.Errorf("list due verification applications: %w", err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var reference string
		if err := rows.Scan(&reference); err != nil {
			return nil, fmt.Errorf("scan due verification application: %w", err)
		}
		out = append(out, reference)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due verification applications: %w", err)
	}
	return out, nil
}

// ProcessDueChecks expires pending attempts at their deadline and dispatches
// scheduled retries at their retry deadlines. It uses only the injected clock.
func (s *Service) ProcessDueChecks(ctx context.Context, actor auth.Principal, requestID string) (CheckProcessingResult, error) {
	if err := s.authorizeDueWork(actor); err != nil {
		return CheckProcessingResult{}, s.recordDueWorkFailed(ctx, actor, requestID, "verification", err)
	}
	now := s.clock.Now().UTC()
	refs, err := s.dueCheckApplications(ctx, now)
	if err != nil {
		return CheckProcessingResult{}, err
	}
	result := CheckProcessingResult{Attempts: make([]CheckAttempt, 0)}
	for _, reference := range refs {
		attempts, err := s.processDueApplication(ctx, actor, requestID, reference, now)
		if err != nil {
			return CheckProcessingResult{}, err
		}
		result.Attempts = append(result.Attempts, attempts...)
		result.Processed += len(attempts)
	}
	return result, nil
}

func (s *Service) processDueApplication(ctx context.Context, actor auth.Principal, requestID, reference string,
	now time.Time) ([]CheckAttempt, error) {
	var processed []CheckAttempt
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		app, found, err := loadApplication(ctx, tx, reference, true)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		attempts, err := s.processDueChecks(ctx, tx, app, actor, requestID, now)
		if err != nil {
			return err
		}
		if len(attempts) == 0 {
			return nil
		}
		rc := holdReconcile{Actor: actor.ID, RequestID: requestID, Now: now, Channel: channelService}
		if err := s.reconcileApplicationHolds(ctx, tx, &app, rc); err != nil {
			return err
		}
		processed = attempts
		return nil
	})
	return processed, err
}

func (s *Service) processDueChecks(ctx context.Context, tx pgx.Tx, app Application,
	actor auth.Principal, requestID string, now time.Time) ([]CheckAttempt, error) {
	due, err := loadDueCheckAttempts(ctx, tx, app.Reference, app.Revision, now)
	if err != nil {
		return nil, err
	}
	req := CheckRequest{
		Application: app.Reference,
		Revision:    app.Revision,
		PackVersion: app.PackVersion,
		Actor:       actor.ID,
		Office:      app.Office,
		RequestID:   requestID,
	}
	out := make([]CheckAttempt, 0)
	for _, row := range due {
		attempt, processed, err := s.processDueAttempt(ctx, tx, app, req, row, now)
		if err != nil {
			return nil, err
		}
		if processed {
			out = append(out, attempt)
		}
	}
	return out, nil
}

func (s *Service) processDueAttempt(ctx context.Context, tx pgx.Tx, app Application, req CheckRequest,
	row CheckAttempt, now time.Time) (CheckAttempt, bool, error) {
	latest, ok, err := loadLatestCheckForProvider(ctx, tx, app.Reference, app.Revision, row.Provider)
	if err != nil {
		return CheckAttempt{}, false, err
	}
	if !ok || latest.ID != row.ID {
		return CheckAttempt{}, false, clearStaleSchedule(ctx, tx, row.ID, now)
	}
	if row.Outcome == CheckOutcomePending {
		return s.expirePendingAttempt(ctx, tx, app, req, row, now)
	}
	return s.retryDueAttempt(ctx, tx, app, req, row, now)
}

func (s *Service) expirePendingAttempt(ctx context.Context, tx pgx.Tx, app Application, req CheckRequest,
	row CheckAttempt, now time.Time) (CheckAttempt, bool, error) {
	finished, applied, err := s.finalizeCheckAttempt(ctx, tx, row,
		checkReply{outcome: CheckOutcomeTimeout, reason: reasonTimeout}, now)
	if err != nil || !applied {
		return CheckAttempt{}, false, err
	}
	if err := s.recordCheckAttemptHistory(ctx, tx, app, finished, req.Actor, req.RequestID); err != nil {
		return CheckAttempt{}, false, err
	}
	return finished, true, nil
}

func (s *Service) retryDueAttempt(ctx context.Context, tx pgx.Tx, app Application, req CheckRequest,
	row CheckAttempt, now time.Time) (CheckAttempt, bool, error) {
	if row.NextRetry == nil || row.Exhausted || row.Attempt >= s.maxAttemptsPerCycle() {
		return CheckAttempt{}, false, clearStaleSchedule(ctx, tx, row.ID, now)
	}
	cleared, err := clearRetrySchedule(ctx, tx, row.ID, now)
	if err != nil || !cleared {
		return CheckAttempt{}, false, err
	}
	check, found := s.checkForProvider(app, row.Provider)
	if !found {
		return CheckAttempt{}, false, nil
	}
	started, err := s.startCheckAttempt(ctx, tx, app, check, req,
		checkAttemptSchedule{Cycle: row.Cycle, Attempt: row.Attempt + 1, Now: now})
	if err != nil {
		return CheckAttempt{}, false, err
	}
	return started, true, nil
}

func clearRetrySchedule(ctx context.Context, db store.DBTX, id int64, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE verification_check SET next_retry = NULL, updated_at = $2
		 WHERE id = $1 AND next_retry IS NOT NULL`,
		id, now,
	)
	if err != nil {
		return false, fmt.Errorf("clear verification retry: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func clearStaleSchedule(ctx context.Context, db store.DBTX, id int64, now time.Time) error {
	_, err := db.Exec(ctx,
		`UPDATE verification_check
		 SET next_retry = NULL, deadline = NULL, updated_at = $2
		 WHERE id = $1 AND (next_retry IS NOT NULL OR deadline IS NOT NULL)`,
		id, now,
	)
	if err != nil {
		return fmt.Errorf("clear stale verification schedule: %w", err)
	}
	return nil
}

func (s *Service) checkForProvider(app Application, provider string) (verification, bool) {
	for _, check := range s.checksFor(app) {
		if check.recipient == provider {
			return check, true
		}
	}
	return verification{}, false
}

// ReceiveCheckResult validates a provider result posted for one application
// and applies it through DeliverCheckResult.
func (s *Service) ReceiveCheckResult(ctx context.Context, actor auth.Principal, requestID, reference string,
	req CheckResultRequest) (CheckResultReceipt, error) {
	if err := authorizeProviderResult(actor); err != nil {
		return CheckResultReceipt{}, s.recordDueWorkFailed(ctx, actor, requestID, "verification", err)
	}
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	cycle := parsePositiveField(req.Cycle, "/cycle", "cycle", &issues)
	attempt := parsePositiveField(req.Attempt, pointerAttempt, "attempt", &issues)
	provider := strings.TrimSpace(req.Provider)
	if provider == "" {
		issues.add(pointerProvider, reasonMissing, "provider is required")
	}
	if len(issues) > 0 {
		return CheckResultReceipt{}, validationError(issues)
	}
	updated, applied, err := s.DeliverCheckResult(ctx, actor, requestID, CheckResultDelivery{
		Application: reference, Revision: revision, Provider: provider, Cycle: cycle, Attempt: attempt,
		Outcome: req.Outcome, Reason: req.Reason, EvidenceToken: req.EvidenceToken,
	})
	if err != nil {
		return CheckResultReceipt{}, err
	}
	return CheckResultReceipt{Applied: applied, Attempt: updated}, nil
}

func parsePositiveField(value *int, pointer, name string, issues *issueList) int {
	if value == nil {
		issues.add(pointer, reasonMissing, name+" is required")
		return 0
	}
	if *value < 1 {
		issues.add(pointer, reasonInvalidValue, name+" must be a positive integer")
		return 0
	}
	return *value
}

// authorizeProviderResult admits only the service principal that fronts the
// verification providers. Staff may start a new cycle but never record a
// provider verdict themselves.
func authorizeProviderResult(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleService) {
		return domain.ErrForbidden
	}
	if actor.Office != "" && !actor.OfficeScoped(actor.Office) {
		return domain.ErrForbidden
	}
	return nil
}

// DeliverCheckResult applies one provider result to the exact current attempt.
// Repeated delivery of the same verdict is idempotent; stale or superseded
// attempts are ignored with an audit trail and return ErrStaleCheckResult.
func (s *Service) DeliverCheckResult(ctx context.Context, actor auth.Principal, requestID string,
	d CheckResultDelivery) (CheckAttempt, bool, error) {
	if err := authorizeProviderResult(actor); err != nil {
		return CheckAttempt{}, false, s.recordDueWorkFailed(ctx, actor, requestID, "verification", err)
	}
	action := deliveryAction{Delivery: d, Actor: actor, RequestID: requestID, Now: s.clock.Now().UTC()}
	var out CheckAttempt
	var applied bool
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		attempt, wasApplied, txErr := s.deliverCheckResultTx(ctx, tx, action)
		out, applied = attempt, wasApplied
		if txErr != nil {
			if errors.Is(txErr, ErrStaleCheckResult) {
				outcomeErr = txErr
				return nil
			}
			return txErr
		}
		return nil
	})
	if err != nil {
		return CheckAttempt{}, false, err
	}
	if outcomeErr != nil {
		return out, applied, outcomeErr
	}
	return out, applied, nil
}

func (s *Service) deliverCheckResultTx(ctx context.Context, tx pgx.Tx, action deliveryAction) (CheckAttempt, bool, error) {
	d := action.Delivery
	app, found, err := loadApplication(ctx, tx, d.Application, true)
	if err != nil || !found {
		return CheckAttempt{}, false, deliveryNotFound(err)
	}
	action.App = app
	reviewed, err := reviewedDelivery(ctx, tx, d)
	if err != nil {
		return CheckAttempt{}, false, err
	}
	if reviewed {
		outcome, _ := normalizeDeliveredOutcome(d.Outcome, "")
		meta := checkAuditMeta{Revision: d.Revision, Delivery: d, Outcome: outcome, Reason: "documentary_review_stands", Actor: action.Actor.ID, RequestID: action.RequestID}
		return s.ignoreDelivery(ctx, tx, action, meta, ErrStaleCheckResult)
	}
	if !deliveryMatchesCurrentRevision(app, d) {
		meta := checkAuditMeta{Revision: d.Revision, Delivery: d, Outcome: checkAuditStale, Reason: "superseded_revision", Actor: action.Actor.ID, RequestID: action.RequestID}
		return s.ignoreDelivery(ctx, tx, action, meta, ErrStaleCheckResult)
	}
	attempt, staleReason, found, err := s.currentDeliveryAttempt(ctx, tx, action)
	if err != nil {
		return CheckAttempt{}, false, err
	}
	if !found {
		meta := checkAuditMeta{Revision: app.Revision, Delivery: d, Outcome: checkAuditStale, Reason: staleReason, Actor: action.Actor.ID, RequestID: action.RequestID}
		return s.ignoreDelivery(ctx, tx, action, meta, ErrStaleCheckResult)
	}
	outcome, reason := s.deliveryOutcome(app, d)
	if attempt.Outcome != CheckOutcomePending {
		return s.resolvedDelivery(ctx, tx, action, attempt, outcome)
	}
	reply := checkReply{outcome: outcome, reason: reason, evidence: d.EvidenceToken, basis: attempt.BasisReference}
	updated, ok, err := s.finalizeCheckAttempt(ctx, tx, attempt, reply, action.Now)
	if err != nil {
		return CheckAttempt{}, false, err
	}
	if !ok {
		meta := checkAuditMeta{Revision: app.Revision, Delivery: d, Outcome: "duplicate", Reason: "attempt_already_resolved", Actor: action.Actor.ID, RequestID: action.RequestID}
		if err := s.recordIgnoredCheckResult(ctx, tx, app, meta); err != nil {
			return CheckAttempt{}, false, err
		}
		return attempt, false, nil
	}
	if err := s.recordCheckAttemptHistory(ctx, tx, app, updated, action.Actor.ID, action.RequestID); err != nil {
		return CheckAttempt{}, false, err
	}
	rc := holdReconcile{Actor: action.Actor.ID, RequestID: action.RequestID, Now: action.Now, Channel: channelService}
	if err := s.reconcileApplicationHolds(ctx, tx, &app, rc); err != nil {
		return CheckAttempt{}, false, err
	}
	return updated, true, nil
}

func deliveryNotFound(loadErr error) error {
	if loadErr != nil {
		return loadErr
	}
	return domain.ErrNotFound
}

func deliveryMatchesCurrentRevision(app Application, d CheckResultDelivery) bool {
	if d.Revision < 1 || d.Revision != app.Revision || d.Provider == "" || d.Cycle < 1 || d.Attempt < 1 {
		return false
	}
	return app.State == StateHeld || app.State == StateSubmitted
}

func (s *Service) currentDeliveryAttempt(ctx context.Context, tx pgx.Tx,
	action deliveryAction) (CheckAttempt, string, bool, error) {
	attempt, found, err := loadCheckAttempt(ctx, tx, action.Delivery, true)
	if err != nil || !found {
		return CheckAttempt{}, "unknown_attempt", false, err
	}
	latest, ok, err := loadLatestCheckForProvider(ctx, tx, action.App.Reference, action.App.Revision, action.Delivery.Provider)
	if err != nil {
		return CheckAttempt{}, "", false, err
	}
	if !ok || latest.Cycle != action.Delivery.Cycle || latest.Attempt != action.Delivery.Attempt {
		return CheckAttempt{}, "superseded_attempt", false, nil
	}
	return attempt, "", true, nil
}

func (s *Service) deliveryOutcome(app Application, d CheckResultDelivery) (string, string) {
	outcome, reason := normalizeDeliveredOutcome(d.Outcome, d.Reason)
	if outcome == CheckOutcomePassed {
		if check, ok := s.checkForProvider(app, d.Provider); ok && d.EvidenceToken != "" && check.proof != "" && d.EvidenceToken != check.proof {
			return CheckOutcomeFailed, reasonMismatch
		}
	}
	return outcome, reason
}

func (s *Service) resolvedDelivery(ctx context.Context, tx pgx.Tx, action deliveryAction,
	attempt CheckAttempt, outcome string) (CheckAttempt, bool, error) {
	meta := checkAuditMeta{Revision: action.App.Revision, Delivery: action.Delivery, Actor: action.Actor.ID, RequestID: action.RequestID}
	if attempt.Outcome == outcome {
		meta.Outcome, meta.Reason = "duplicate", "repeated_result"
		if err := s.recordIgnoredCheckResult(ctx, tx, action.App, meta); err != nil {
			return CheckAttempt{}, false, err
		}
		return attempt, false, nil
	}
	meta.Outcome, meta.Reason = checkAuditStale, "late_result"
	if err := s.recordIgnoredCheckResult(ctx, tx, action.App, meta); err != nil {
		return CheckAttempt{}, false, err
	}
	return CheckAttempt{}, false, ErrStaleCheckResult
}

func (s *Service) ignoreDelivery(ctx context.Context, tx pgx.Tx, action deliveryAction,
	meta checkAuditMeta, resultErr error) (CheckAttempt, bool, error) {
	if err := s.recordIgnoredCheckResult(ctx, tx, action.App, meta); err != nil {
		return CheckAttempt{}, false, err
	}
	return CheckAttempt{}, false, resultErr
}

// StartCheckCycle authorises a new reasoned cycle after retries are exhausted.
// It restarts only the named provider (or all exhausted providers when omitted)
// and leaves every unrelated hold untouched.
func (s *Service) StartCheckCycle(ctx context.Context, actor auth.Principal, requestID, reference string,
	req NewCheckCycleRequest) (Application, error) {
	now := s.clock.Now().UTC()
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		return s.startCheckCycleCore(ctx, tx, actor, requestID, reference, req, now)
	})
}

type checkCycleTarget struct {
	check  verification
	latest CheckAttempt
}

func (s *Service) selectCycleTargets(app Application, latest map[string]CheckAttempt, provider string) ([]checkCycleTarget, error) {
	if provider != "" {
		check, found := s.checkForProvider(app, provider)
		if !found {
			return nil, validationError(issueList{{
				Pointer: pointerProvider, Reason: reasonUnknownCode, Detail: "provider is not configured for this application",
			}})
		}
		attempt, ok := latest[provider]
		if !ok || !attempt.Exhausted {
			return nil, domain.NewConflict(domain.ReasonCheckNotExhausted, pointerProvider, "verification check is not exhausted")
		}
		return []checkCycleTarget{{check: check, latest: attempt}}, nil
	}
	targets := make([]checkCycleTarget, 0)
	for _, check := range s.checksFor(app) {
		if attempt, ok := latest[check.recipient]; ok && attempt.Exhausted {
			targets = append(targets, checkCycleTarget{check: check, latest: attempt})
		}
	}
	if len(targets) == 0 {
		return nil, domain.NewConflict(domain.ReasonCheckNotExhausted, pointerProvider, "verification check is not exhausted")
	}
	return targets, nil
}

func (s *Service) recordCycleAuthorisation(ctx context.Context, tx pgx.Tx, app Application, target checkCycleTarget,
	reason string, actor domain.PrincipalID, requestID string) error {
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target:               app.Reference,
		TargetRevision:       app.Revision,
		Action:               ActionCheckCycleAuthorised,
		Actor:                actor,
		Office:               officeOr(app.Office, fallbackOffice),
		Outcome:              "authorised",
		Reason:               reason,
		Purpose:              target.check.recipient,
		Channel:              channelStaff,
		CorrelationReference: requestID,
		ChangedFields:        []string{fieldCycle, "reason"},
		BasisReference:       app.PackVersion,
	})
}

func (s *Service) startCheckCycleCore(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string, req NewCheckCycleRequest, now time.Time) (result, error) {
	app, _, err := s.loadForChecker(ctx, tx, actor, reference)
	if err != nil {
		return result{}, err
	}
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	reason := parseRequiredReason(req.Reason, &issues)
	if len(issues) > 0 {
		return result{}, refuse(app.Reference, app.Office, validationError(issues))
	}
	if revision != app.Revision {
		return result{}, refuse(app.Reference, app.Office, ErrStaleRevision)
	}
	if app.State != StateHeld {
		return result{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonInvalidState, pointerState, "application is not held"))
	}
	latest, err := loadLatestChecks(ctx, tx, app.Reference, app.Revision)
	if err != nil {
		return result{}, err
	}
	targets, err := s.selectCycleTargets(app, latest, strings.TrimSpace(req.Provider))
	if err != nil {
		return result{}, refuse(app.Reference, app.Office, err)
	}
	request := CheckRequest{
		Application: app.Reference,
		Revision:    app.Revision,
		PackVersion: app.PackVersion,
		Actor:       actor.ID,
		Office:      app.Office,
		RequestID:   requestID,
	}
	for _, item := range targets {
		if err := s.recordCycleAuthorisation(ctx, tx, app, item, reason, actor.ID, requestID); err != nil {
			return result{}, err
		}
		schedule := checkAttemptSchedule{Cycle: item.latest.Cycle + 1, Attempt: 1, Now: now}
		if _, err := s.startCheckAttempt(ctx, tx, app, item.check, request, schedule); err != nil {
			return result{}, err
		}
	}
	rc := holdReconcile{Actor: actor.ID, RequestID: requestID, Now: now, Channel: channelService}
	if err := s.reconcileApplicationHolds(ctx, tx, &app, rc); err != nil {
		return result{}, err
	}
	return result{app: app}, nil
}
