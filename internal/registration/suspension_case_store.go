package registration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const suspensionCaseSelect = `SELECT c.reference, c.registration, r.taxpayer, c.tax_type,
	       c.state, c.revision, c.supervisor, c.reason, c.reason_code,
	       COALESCE(to_char(c.start_date, 'YYYY-MM-DD'), ''),
	       COALESCE(to_char(c.end_date, 'YYYY-MM-DD'), ''),
	       c.evidence_references, c.review_flagged, c.review_flagged_at, c.final_checker,
	       c.executed_at, c.closed_at, c.created_at, c.updated_at
	FROM suspension_case c
	JOIN type_registration r ON r.reference = c.registration`

func scanSuspensionCase(scanner rowScanner) (SuspensionCase, error) {
	var c SuspensionCase
	if err := scanner.Scan(
		&c.Reference, &c.Registration, &c.Taxpayer, &c.TaxType, &c.State,
		&c.Revision, &c.Supervisor, &c.Reason, &c.ReasonCode,
		&c.StartDate, &c.EndDate, &c.EvidenceReferences,
		&c.ReviewFlagged, &c.ReviewFlaggedAt, &c.FinalChecker,
		&c.ExecutedAt, &c.ClosedAt, &c.CreatedAt, &c.UpdatedAt,
	); err != nil {
		return SuspensionCase{}, err
	}
	if c.EvidenceReferences == nil {
		c.EvidenceReferences = []string{}
	}
	return c, nil
}

func insertSuspensionCase(ctx context.Context, db store.DBTX, c SuspensionCase) error {
	startDate, err := optionalDay(c.StartDate)
	if err != nil {
		return fmt.Errorf("insert suspension case start date: %w", err)
	}
	endDate, err := optionalDay(c.EndDate)
	if err != nil {
		return fmt.Errorf("insert suspension case end date: %w", err)
	}
	evidence := normalizeEvidenceReferences(c.EvidenceReferences)
	_, err = db.Exec(ctx,
		`INSERT INTO suspension_case
		 (reference, registration, tax_type, state, revision, supervisor, reason,
		  reason_code, start_date, end_date, evidence_references,
		  review_flagged, review_flagged_at,
		  final_checker, executed_at, closed_at, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
		         $12, $13, $14, $15, $16, $17, $18)`,
		c.Reference, c.Registration, c.TaxType, c.State, c.Revision,
		c.Supervisor, c.Reason, c.ReasonCode, startDate, endDate, evidence,
		c.ReviewFlagged, c.ReviewFlaggedAt,
		c.FinalChecker, c.ExecutedAt, c.ClosedAt, c.CreatedAt, c.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert suspension case: %w", err)
	}
	return nil
}

func loadSuspensionCase(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (SuspensionCase, bool, error) {
	query := suspensionCaseSelect + ` WHERE c.reference = $1`
	if forUpdate {
		query += ` FOR UPDATE OF c`
	}
	c, err := scanSuspensionCase(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return SuspensionCase{}, false, nil
	}
	if err != nil {
		return SuspensionCase{}, false, fmt.Errorf("load suspension case: %w", err)
	}
	return c, true, nil
}

func loadLatestSuspensionCaseForRegistration(ctx context.Context, db store.DBTX, registration string) (SuspensionCase, bool, error) {
	c, err := scanSuspensionCase(db.QueryRow(ctx,
		suspensionCaseSelect+` WHERE c.registration = $1 ORDER BY c.created_at DESC, c.reference DESC LIMIT 1`,
		registration))
	if errors.Is(err, pgx.ErrNoRows) {
		return SuspensionCase{}, false, nil
	}
	if err != nil {
		return SuspensionCase{}, false, fmt.Errorf("load latest suspension case: %w", err)
	}
	return c, true, nil
}

func pendingSuspensionCaseForColumn(ctx context.Context, db store.DBTX, column, value string) (string, error) {
	query := `SELECT reference FROM suspension_case
		WHERE ` + column + ` = $1 AND state = ANY($2)
		ORDER BY created_at, reference LIMIT 1`
	var reference string
	err := db.QueryRow(ctx, query, value, SuspensionBlockingStates).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load pending suspension case: %w", err)
	}
	return reference, nil
}

func pendingSuspensionCaseForRegistration(ctx context.Context, db store.DBTX, registration string) (string, error) {
	return pendingSuspensionCaseForColumn(ctx, db, "registration", registration)
}

func transitionSuspensionCaseState(ctx context.Context, db store.DBTX, reference string, revision int,
	fromState, toState string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE suspension_case
		 SET state = $3, revision = revision + 1, updated_at = $4
		 WHERE reference = $1 AND revision = $2 AND state = $5`,
		reference, revision, toState, now.UTC(), fromState,
	)
	if err != nil {
		return false, fmt.Errorf("transition suspension case: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func saveSuspensionApproval(ctx context.Context, db store.DBTX, c SuspensionCase, now time.Time) error {
	tag, err := db.Exec(ctx, `UPDATE suspension_case
 SET revision = revision + 1, final_checker = $3, reason = $4, updated_at = $5
 WHERE reference = $1 AND revision = $2 AND state = 'cleared' AND final_checker = ''`,
		c.Reference, c.Revision, c.FinalChecker, c.Reason, now)
	if err != nil {
		return fmt.Errorf("schedule suspension: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrStaleRevision
	}
	return nil
}

func markSuspensionCaseExecuted(ctx context.Context, db store.DBTX, reference string, revision int,
	finalChecker, reason string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE suspension_case
		 SET state = $3, revision = revision + 1, final_checker = $4,
		     reason = CASE WHEN length($5) > 0 THEN $5 ELSE reason END,
		     executed_at = $6, updated_at = $6
		 WHERE reference = $1 AND revision = $2 AND state = 'cleared'`,
		reference, revision, SuspensionCaseStateExecuted, finalChecker, reason, now.UTC(),
	)
	if err != nil {
		if isSuspensionLockViolation(err) {
			return false, &SuspensionLockedError{CaseReference: reference}
		}
		return false, fmt.Errorf("execute suspension case: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

type suspensionCaseCloseInput struct {
	reference    string
	revision     int
	fromState    string
	toState      string
	finalChecker string
	reason       string
	now          time.Time
}

func closeSuspensionCase(ctx context.Context, db store.DBTX, in suspensionCaseCloseInput) (bool, error) {
	reference, revision, fromState, toState := in.reference, in.revision, in.fromState, in.toState
	finalChecker, reason, now := in.finalChecker, in.reason, in.now
	tag, err := db.Exec(ctx,
		`UPDATE suspension_case
		 SET state = $3, revision = revision + 1, final_checker = $4,
		     reason = CASE WHEN length($5) > 0 THEN $5 ELSE reason END,
		     closed_at = $6, updated_at = $6
		 WHERE reference = $1 AND revision = $2 AND state = $7`,
		reference, revision, toState, finalChecker, reason, now.UTC(), fromState,
	)
	if err != nil {
		return false, fmt.Errorf("close suspension case: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func upsertSuspensionCheck(ctx context.Context, db store.DBTX, caseRef string,
	check SuspensionCheck, evaluatedAt time.Time) error {
	detail := check.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	encoded, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("encode suspension check detail: %w", err)
	}
	var before string
	err = db.QueryRow(ctx,
		`INSERT INTO suspension_check (case_ref, check_kind, outcome, detail, evaluated_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (case_ref, check_kind) DO UPDATE
		 SET outcome = EXCLUDED.outcome, detail = EXCLUDED.detail,
		     evaluated_at = EXCLUDED.evaluated_at
		 RETURNING COALESCE(old.outcome, '')`,
		caseRef, check.Kind, check.Outcome, encoded, evaluatedAt.UTC()).Scan(&before)
	if err != nil {
		return fmt.Errorf("record suspension check: %w", err)
	}
	return audit.WriteState(ctx, db, audit.StateChange{Target: caseRef, Kind: "suspension_check", Action: "check_" + check.Kind, Before: before, After: check.Outcome, At: evaluatedAt})
}

func loadSuspensionChecks(ctx context.Context, db store.DBTX, caseRef string) ([]SuspensionCheck, error) {
	rows, err := db.Query(ctx,
		`SELECT check_kind, outcome, detail, evaluated_at
		 FROM suspension_check
		 WHERE case_ref = $1
		 ORDER BY CASE check_kind
		   WHEN 'open_cases' THEN 1
		   WHEN 'unposted_returns' THEN 2
		   WHEN 'balances' THEN 3
		   ELSE 4 END`, caseRef,
	)
	if err != nil {
		return nil, fmt.Errorf("load suspension checks: %w", err)
	}
	defer rows.Close()
	out := make([]SuspensionCheck, 0, 3)
	for rows.Next() {
		var check SuspensionCheck
		var detail []byte
		var evaluatedAt *time.Time
		if err := rows.Scan(&check.Kind, &check.Outcome, &detail, &evaluatedAt); err != nil {
			return nil, fmt.Errorf("scan suspension check: %w", err)
		}
		if len(detail) > 0 {
			if err := json.Unmarshal(detail, &check.Detail); err != nil {
				return nil, fmt.Errorf("decode suspension check detail: %w", err)
			}
		}
		if check.Detail == nil {
			check.Detail = map[string]any{}
		}
		check.EvaluatedAt = evaluatedAt
		out = append(out, check)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate suspension checks: %w", err)
	}
	return out, nil
}

// suspensionTaskRoute describes one task notice created by balance routing or
// unpaid-debit enforcement.
type suspensionTaskRoute struct {
	ClearanceReference   string
	CaseReference        string
	RetryKey             string
	Destination          string
	Action               string
	EventType            string
	TaxType              string
	Registration         string
	ReturnReference      string
	OwnerNoticeEventID   string
	RefundReference      string
	CorrelationReference string
	BasisReference       string
	Deadline             time.Time
	Now                  time.Time
}

// SuspensionTaskIdempotencyKey derives the stable task-notice key for one
// suspension case task, matching the clearance task key convention.
func SuspensionTaskIdempotencyKey(caseRef, retryKey, destination, action string) string {
	name := fmt.Sprintf("%d:%s|%d:%s|%d:%s|%d:%s",
		len(caseRef), caseRef, len(retryKey), retryKey,
		len(destination), destination, len(action), action)
	sum := sha256.Sum256([]byte(name))
	return "task-" + hex.EncodeToString(sum[:])
}

func recordSuspensionTask(ctx context.Context, db store.DBTX, route suspensionTaskRoute) error {
	tag, err := db.Exec(ctx,
		`INSERT INTO clearance_case (reference, retry_key, state, revision, created_at, updated_at)
		 VALUES ($1, $2, 'open', 1, $3, $3)
		 ON CONFLICT (reference) DO NOTHING`,
		route.ClearanceReference, route.RetryKey, route.Now.UTC(),
	)
	if err != nil {
		return fmt.Errorf("insert suspension clearance case: %w", err)
	}
	if tag.RowsAffected() == 1 {
		if err := audit.RecordClearanceCreation(ctx, db, route.ClearanceReference, route.Now); err != nil {
			return err
		}
	}
	key := SuspensionTaskIdempotencyKey(route.CaseReference, route.RetryKey, route.Destination, route.Action)
	taskID, err := insertSuspensionTaskNotice(ctx, db, route, key)
	if err != nil {
		return err
	}
	if !outbox.IsTaskDestination(route.Destination) {
		return nil
	}
	deadline := route.Deadline.UTC()
	correlation := route.CorrelationReference
	if correlation == "" {
		correlation = route.OwnerNoticeEventID
	}
	if _, err := outbox.AppendTaskEvent(ctx, db, outbox.TaskEvent{
		SchemaVersion:        outbox.TaskEventSchemaVersion,
		EventType:            route.EventType,
		TaskID:               taskID,
		Destination:          route.Destination,
		IdempotencyKey:       key,
		OrderingKey:          "case:" + route.CaseReference,
		CorrelationReference: correlation,
		BasisReference:       route.BasisReference,
		Payload: outbox.TaskPayload{
			CaseReference:      route.CaseReference,
			Action:             route.Action,
			Deadline:           deadline,
			TaxType:            route.TaxType,
			Registration:       route.Registration,
			ReturnReference:    route.ReturnReference,
			OwnerNoticeEventID: route.OwnerNoticeEventID,
			RefundReference:    route.RefundReference,
		},
		Time: route.Now.UTC(),
	}); err != nil {
		return fmt.Errorf("append suspension task event: %w", err)
	}
	return nil
}

func insertSuspensionTaskNotice(ctx context.Context, db store.DBTX, route suspensionTaskRoute,
	key string) (int64, error) {
	var taskID int64
	err := db.QueryRow(ctx,
		`INSERT INTO task_notice
		 (case_ref, destination, action, idempotency_key, deadline,
		  acknowledgement_state, escalation_state, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, 'pending', 'pending', $6, $6)
		 ON CONFLICT (idempotency_key) DO NOTHING
		 RETURNING id`,
		route.ClearanceReference, route.Destination, route.Action, key,
		route.Deadline.UTC(), route.Now.UTC(),
	).Scan(&taskID)
	if err == nil {
		return taskID, audit.RecordTaskCreation(ctx, db, taskID, "pending", route.CorrelationReference, route.Now)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("insert suspension task notice: %w", err)
	}
	if err := db.QueryRow(ctx,
		`SELECT id FROM task_notice WHERE idempotency_key = $1`, key,
	).Scan(&taskID); err != nil {
		return 0, fmt.Errorf("load suspension task notice: %w", err)
	}
	return taskID, nil
}

func loadPendingSuspensionCases(ctx context.Context, db store.DBTX) ([]SuspensionCase, error) {
	rows, err := db.Query(ctx,
		suspensionCaseSelect+`
		 WHERE c.state = ANY($1)
		 ORDER BY c.created_at, c.reference
		 FOR UPDATE OF c SKIP LOCKED`, SuspensionBlockingStates)
	if err != nil {
		return nil, fmt.Errorf("load pending suspension cases: %w", err)
	}
	defer rows.Close()
	out := make([]SuspensionCase, 0)
	for rows.Next() {
		c, scanErr := scanSuspensionCase(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan pending suspension case: %w", scanErr)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pending suspension cases: %w", err)
	}
	return out, nil
}

func updateSuspensionCaseEndDate(ctx context.Context, db store.DBTX, reference string, revision int,
	endDate string, evidence []string, now time.Time) (bool, error) {
	day, err := parseDay(endDate)
	if err != nil {
		return false, err
	}
	if evidence == nil {
		evidence = []string{}
	}
	tag, err := db.Exec(ctx,
		`UPDATE suspension_case
		 SET end_date = $3, evidence_references = $4,
		     revision = revision + 1, updated_at = $5
		 WHERE reference = $1 AND revision = $2
		   AND state NOT IN ('rejected', 'withdrawn')`,
		reference, revision, day, evidence, now.UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("update suspension case end date: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func flagSuspensionCaseForReview(ctx context.Context, db store.DBTX, reference string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE suspension_case
		 SET review_flagged = true, review_flagged_at = $2,
		     revision = revision + 1, updated_at = $2
		 WHERE reference = $1 AND review_flagged = false AND state = 'executed'`,
		reference, now.UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("flag suspension case for review: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func recordSuspensionExpiryNotice(ctx context.Context, db store.DBTX, suspensionRef, kind, windowKey string,
	now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`INSERT INTO suspension_expiry_notice (suspension_reference, kind, window_key, recorded_at)
		 VALUES ($1, $2, $3, $4)
		 ON CONFLICT (suspension_reference, kind, window_key) DO NOTHING`,
		suspensionRef, kind, windowKey, now.UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("record suspension expiry notice: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func loadDueSuspensionExpiryCases(ctx context.Context, db store.DBTX, throughDay string) ([]SuspensionCase, error) {
	cutoff, err := parseDay(throughDay)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx,
		suspensionCaseSelect+` WHERE c.state = 'executed' AND r.state = 'suspended'
		   AND c.end_date IS NOT NULL AND c.end_date <= $1
		 ORDER BY c.end_date, c.reference
		 FOR UPDATE OF c SKIP LOCKED`, cutoff,
	)
	if err != nil {
		return nil, fmt.Errorf("load due suspension expiry cases: %w", err)
	}
	defer rows.Close()
	return collectRows(rows, scanSuspensionCase,
		"scan due suspension expiry case", "iterate due suspension expiry cases")
}

func loadFlaggedSuspensionCasesForOffice(ctx context.Context, db store.DBTX, office string) ([]SuspensionCase, error) {
	rows, err := db.Query(ctx,
		suspensionCaseSelect+`
		 JOIN taxpayer t ON t.reference = r.taxpayer
		 JOIN party p ON p.reference = t.party
		 WHERE c.state = 'executed' AND r.state = 'suspended'
		   AND c.review_flagged = true AND p.office = $1
		 ORDER BY c.end_date NULLS LAST, c.reference`, office,
	)
	if err != nil {
		return nil, fmt.Errorf("load flagged suspension cases: %w", err)
	}
	defer rows.Close()
	return collectRows(rows, scanSuspensionCase,
		"scan flagged suspension case", "iterate flagged suspension cases")
}

func loadReviewSuspensionCasesForOffice(ctx context.Context, db store.DBTX, office, cutoff string) ([]SuspensionCase, error) {
	through, err := parseDay(cutoff)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx,
		suspensionCaseSelect+`
			 JOIN taxpayer t ON t.reference = r.taxpayer
			 JOIN party p ON p.reference = t.party
			 WHERE c.state = 'executed' AND r.state = 'suspended'
			   AND (c.review_flagged = true OR (c.end_date IS NOT NULL AND c.end_date <= $2))
			   AND p.office = $1
			 ORDER BY c.end_date NULLS LAST, c.reference`, office, through,
	)
	if err != nil {
		return nil, fmt.Errorf("load review suspension cases: %w", err)
	}
	defer rows.Close()
	cases, err := collectRows(rows, scanSuspensionCase,
		"scan review suspension case", "iterate review suspension cases")
	if err != nil {
		return nil, err
	}
	for i := range cases {
		if err := hydrateSuspensionReview(ctx, db, &cases[i]); err != nil {
			return nil, err
		}
	}
	return cases, nil
}

func loadSuspensionExtensions(ctx context.Context, db store.DBTX, caseRef string) ([]SuspensionExtension, error) {
	rows, err := db.Query(ctx,
		`SELECT reference, case_ref, COALESCE(to_char(previous_end_date, 'YYYY-MM-DD'), ''),
		        to_char(end_date, 'YYYY-MM-DD'), reason, evidence_references, recorded_by, recorded_at
		 FROM suspension_extension
		 WHERE case_ref = $1
		 ORDER BY id`, caseRef,
	)
	if err != nil {
		return nil, fmt.Errorf("load suspension extensions: %w", err)
	}
	defer rows.Close()
	out := make([]SuspensionExtension, 0)
	for rows.Next() {
		var ext SuspensionExtension
		if err := rows.Scan(&ext.Reference, &ext.CaseReference, &ext.PreviousEndDate,
			&ext.EndDate, &ext.Reason, &ext.EvidenceReferences, &ext.RecordedBy, &ext.RecordedAt); err != nil {
			return nil, fmt.Errorf("scan suspension extension: %w", err)
		}
		if ext.EvidenceReferences == nil {
			ext.EvidenceReferences = []string{}
		}
		out = append(out, ext)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate suspension extensions: %w", err)
	}
	return out, nil
}

func insertSuspensionExtension(ctx context.Context, db store.DBTX, ext SuspensionExtension) error {
	previous, err := optionalDay(ext.PreviousEndDate)
	if err != nil {
		return fmt.Errorf("insert suspension extension previous end date: %w", err)
	}
	endDate, err := optionalDay(ext.EndDate)
	if err != nil {
		return fmt.Errorf("insert suspension extension end date: %w", err)
	}
	evidence := normalizeEvidenceReferences(ext.EvidenceReferences)
	_, err = db.Exec(ctx,
		`INSERT INTO suspension_extension
		 (reference, case_ref, previous_end_date, end_date, reason, evidence_references, recorded_by, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		ext.Reference, ext.CaseReference, previous, endDate, ext.Reason, evidence,
		ext.RecordedBy, ext.RecordedAt.UTC(),
	)
	if err != nil {
		return fmt.Errorf("insert suspension extension: %w", err)
	}
	return nil
}

func loadSuspensionReferrals(ctx context.Context, db store.DBTX, caseRef string) ([]SuspensionReferral, error) {
	rows, err := db.Query(ctx,
		`SELECT reference, case_ref, target, reason, recorded_by, recorded_at
		 FROM suspension_referral
		 WHERE case_ref = $1
		 ORDER BY id`, caseRef,
	)
	if err != nil {
		return nil, fmt.Errorf("load suspension referrals: %w", err)
	}
	defer rows.Close()
	out := make([]SuspensionReferral, 0)
	for rows.Next() {
		var referral SuspensionReferral
		if err := rows.Scan(&referral.Reference, &referral.CaseReference, &referral.Target,
			&referral.Reason, &referral.RecordedBy, &referral.RecordedAt); err != nil {
			return nil, fmt.Errorf("scan suspension referral: %w", err)
		}
		out = append(out, referral)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate suspension referrals: %w", err)
	}
	return out, nil
}

func insertSuspensionReferral(ctx context.Context, db store.DBTX, referral SuspensionReferral) error {
	_, err := db.Exec(ctx,
		`INSERT INTO suspension_referral
		 (reference, case_ref, target, reason, recorded_by, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		referral.Reference, referral.CaseReference, referral.Target, referral.Reason,
		referral.RecordedBy, referral.RecordedAt.UTC(),
	)
	if err != nil {
		return fmt.Errorf("insert suspension referral: %w", err)
	}
	return nil
}

func updateSuspensionCaseReviewRevision(ctx context.Context, db store.DBTX, reference string, revision int,
	now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE suspension_case
		 SET revision = revision + 1, updated_at = $3
		 WHERE reference = $1 AND revision = $2 AND state = 'executed'`,
		reference, revision, now.UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("update suspension case review revision: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func hydrateSuspensionReview(ctx context.Context, db store.DBTX, c *SuspensionCase) error {
	extensions, err := loadSuspensionExtensions(ctx, db, c.Reference)
	if err != nil {
		return err
	}
	c.Extensions = extensions
	if len(extensions) > 0 {
		latest := extensions[len(extensions)-1]
		c.LatestExtension = &latest
		c.ExtensionReason = latest.Reason
		c.ExtensionEndDate = latest.EndDate
	}
	referrals, err := loadSuspensionReferrals(ctx, db, c.Reference)
	if err != nil {
		return err
	}
	c.Referrals = referrals
	if len(referrals) > 0 {
		latest := referrals[len(referrals)-1]
		c.Referral = latest.Target
		c.ReferralReason = latest.Reason
		c.ReferralRecordedBy = latest.RecordedBy
		c.ReferralRecordedAt = &latest.RecordedAt
	}
	if c.State == SuspensionCaseStateExecuted {
		c.ReferralOptions = []string{SuspensionReferralReactivation, SuspensionReferralClosure}
	}
	return nil
}

func isSuspensionLockViolation(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == "CV001" || strings.HasPrefix(pgErr.Message, "suspension_lock")
}
