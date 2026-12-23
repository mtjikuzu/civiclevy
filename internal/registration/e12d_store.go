package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const legalReferralColumns = `reference, application, application_revision,
	question, state, referred_by, office, answered_by, opinion,
	evidence_references, answered_at, pack_version, created_at, updated_at, attachment_digests, withdrawal_reason, COALESCE(registration,'')`

type legalRowScanner interface {
	Scan(dest ...any) error
}

func scanLegalReferral(scanner legalRowScanner) (LegalReferral, error) {
	var r LegalReferral
	var answeredAt *time.Time
	if err := scanner.Scan(
		&r.Reference, &r.Application, &r.ApplicationRevision, &r.Question,
		&r.State, &r.ReferredBy, &r.Office, &r.AnsweredBy, &r.Opinion,
		&r.EvidenceReferences, &answeredAt, &r.PackVersion, &r.CreatedAt, &r.UpdatedAt, &r.AttachmentDigests, &r.WithdrawalReason, &r.Registration,
	); err != nil {
		return LegalReferral{}, err
	}
	if r.EvidenceReferences == nil {
		r.EvidenceReferences = []string{}
	}
	r.AnsweredAt = answeredAt
	return r, nil
}

func insertLegalReferral(ctx context.Context, db store.DBTX, r LegalReferral) error {
	tag, err := db.Exec(ctx,
		`INSERT INTO legal_referral
		 (reference, application, application_revision, question, state,
		  referred_by, office, pack_version, created_at, updated_at,registration)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10,NULLIF($11,'')) ON CONFLICT DO NOTHING`,
		r.Reference, r.Application, r.ApplicationRevision, r.Question,
		r.State, r.ReferredBy, r.Office, r.PackVersion, r.CreatedAt, r.UpdatedAt, r.Registration,
	)
	if err != nil {
		return fmt.Errorf("insert legal referral: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.NewConflict(domain.ReasonLegalReferralConflict, pointerLegalReferral, "legal referral could not be recorded")
	}
	return nil
}

func loadLegalReferral(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (LegalReferral, bool, error) {
	query := `SELECT ` + legalReferralColumns + ` FROM legal_referral WHERE reference = $1`
	if forUpdate {
		query += forUpdateClause
	}
	r, err := scanLegalReferral(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return LegalReferral{}, false, nil
	}
	if err != nil {
		return LegalReferral{}, false, fmt.Errorf("load legal referral: %w", err)
	}
	return r, true, nil
}

func listOpenLegalReferrals(ctx context.Context, db store.DBTX, office string, segments []string) ([]LegalReferral, error) {
	rows, err := db.Query(ctx,
		`SELECT `+legalReferralColumns+`
		 FROM legal_referral
		 WHERE state = 'open' AND office = $1
         AND (registration IS NULL OR EXISTS (SELECT FROM type_registration tr WHERE tr.reference=legal_referral.registration AND tr.state='pending'))
         AND EXISTS (SELECT 1 FROM party_application a LEFT JOIN party p ON p.reference=a.party_ref
             WHERE a.reference=legal_referral.application AND COALESCE(p.office,a.office)=$1
             AND `+store.AssignmentSegmentSQL+` = ANY($2))
		 ORDER BY created_at, reference`, office, segments,
	)
	if err != nil {
		return nil, fmt.Errorf("list legal referrals: %w", err)
	}
	defer rows.Close()
	out := make([]LegalReferral, 0)
	for rows.Next() {
		r, scanErr := scanLegalReferral(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan legal referral: %w", scanErr)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate legal referrals: %w", err)
	}
	return out, nil
}

func listLegalReferralsByApplication(ctx context.Context, db store.DBTX, application string) ([]LegalReferral, error) {
	rows, err := db.Query(ctx,
		`SELECT `+legalReferralColumns+`
		 FROM legal_referral
		 WHERE application = $1 AND registration IS NULL
		 ORDER BY created_at, reference`, application,
	)
	if err != nil {
		return nil, fmt.Errorf("list application legal referrals: %w", err)
	}
	defer rows.Close()
	out := make([]LegalReferral, 0)
	for rows.Next() {
		r, scanErr := scanLegalReferral(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan application legal referral: %w", scanErr)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate application legal referrals: %w", err)
	}
	return out, nil
}

func hasOpenLegalReferral(ctx context.Context, db store.DBTX, application string) (bool, error) {
	var found bool
	err := db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM legal_referral WHERE application = $1 AND registration IS NULL AND state = 'open')`,
		application,
	).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("check open legal referral: %w", err)
	}
	return found, nil
}

type legalAnswer struct {
	answeredBy, opinion string
	evidence            []string
	digests             map[string]string
	now                 time.Time
}

func answerLegalReferral(ctx context.Context, db store.DBTX, reference string, answer legalAnswer) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE legal_referral
		 SET state = 'answered', answered_by = $2, opinion = $3,
		     evidence_references = $4, answered_at = $5, updated_at = $5, attachment_digests = $6
		 WHERE reference = $1 AND state = 'open'`,
		reference, answer.answeredBy, answer.opinion, answer.evidence, answer.now, answer.digests,
	)
	if err != nil {
		return false, fmt.Errorf("answer legal referral: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// processingRow is the persisted portion of one application's processing
// clock. settle folds the elapsed interval into active or hold seconds before
// a state change so active time and time on hold stay separate.
type processingRow struct {
	Application   string
	State         string
	ActiveSeconds int64
	OnHoldSeconds int64
	HoldReasons   []string
	LastChangedAt time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func settleProcessing(r *processingRow, now time.Time) {
	now = now.UTC()
	elapsed := int64(now.Sub(r.LastChangedAt).Seconds())
	if elapsed < 0 {
		elapsed = 0
	}
	switch r.State {
	case ProcessingStateActive:
		r.ActiveSeconds += elapsed
	case ProcessingStatePaused:
		r.OnHoldSeconds += elapsed
	}
	r.LastChangedAt = now
	r.HoldReasons = dedupeStrings(r.HoldReasons)
}

func loadProcessingRow(ctx context.Context, db store.DBTX, application string, forUpdate bool) (processingRow, bool, error) {
	query := `SELECT application, state, active_seconds, on_hold_seconds,
	                 hold_reasons, last_changed_at, created_at, updated_at
	          FROM application_processing_clock WHERE application = $1`
	if forUpdate {
		query += forUpdateClause
	}
	var r processingRow
	err := db.QueryRow(ctx, query, application).Scan(
		&r.Application, &r.State, &r.ActiveSeconds, &r.OnHoldSeconds,
		&r.HoldReasons, &r.LastChangedAt, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return processingRow{}, false, nil
	}
	if err != nil {
		return processingRow{}, false, fmt.Errorf("load processing clock: %w", err)
	}
	if r.HoldReasons == nil {
		r.HoldReasons = []string{}
	}
	return r, true, nil
}

func insertProcessingRow(ctx context.Context, db store.DBTX, r processingRow) error {
	if r.HoldReasons == nil {
		r.HoldReasons = []string{}
	}
	_, err := db.Exec(ctx,
		`INSERT INTO application_processing_clock
		 (application, state, active_seconds, on_hold_seconds, hold_reasons,
		  last_changed_at, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		r.Application, r.State, r.ActiveSeconds, r.OnHoldSeconds, r.HoldReasons,
		r.LastChangedAt, r.CreatedAt, r.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert processing clock: %w", err)
	}
	return nil
}

func updateProcessingRow(ctx context.Context, db store.DBTX, r processingRow) error {
	if r.HoldReasons == nil {
		r.HoldReasons = []string{}
	}
	tag, err := db.Exec(ctx,
		`UPDATE application_processing_clock
		 SET state = $2, active_seconds = $3, on_hold_seconds = $4,
		     hold_reasons = $5, last_changed_at = $6, updated_at = $6
		 WHERE application = $1`,
		r.Application, r.State, r.ActiveSeconds, r.OnHoldSeconds,
		r.HoldReasons, r.LastChangedAt,
	)
	if err != nil {
		return fmt.Errorf("update processing clock: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update processing clock: unexpected row count")
	}
	return nil
}

// startOrResumeProcessing starts the clock on first submission and resumes an
// active clock on resubmission after correction. A legal advice pause persists
// until the referral is answered; applicant evidence pauses clear on resubmit.
func startOrResumeProcessing(ctx context.Context, db store.DBTX, application string,
	legalHold bool, now time.Time) error {
	now = now.UTC()
	r, found, err := loadProcessingRow(ctx, db, application, true)
	if err != nil {
		return err
	}
	if !found {
		state := ProcessingStateActive
		reasons := []string{}
		if legalHold {
			state = ProcessingStatePaused
			reasons = []string{HoldLegalAdvice}
		}
		return insertProcessingRow(ctx, db, processingRow{
			Application: application, State: state, ActiveSeconds: 0, OnHoldSeconds: 0,
			HoldReasons: reasons, LastChangedAt: now, CreatedAt: now, UpdatedAt: now,
		})
	}
	settleProcessing(&r, now)
	reasons := removeHold(r.HoldReasons, holdApplicantEvidence)
	if !legalHold {
		reasons = removeHold(reasons, HoldLegalAdvice)
	}
	r.HoldReasons = reasons
	if len(reasons) > 0 {
		r.State = ProcessingStatePaused
	} else {
		r.State = ProcessingStateActive
	}
	r.UpdatedAt = now
	return updateProcessingRow(ctx, db, r)
}

// addProcessingPause pauses the clock for one reason, creating the clock in an
// active state at now when a legacy application has none yet.
func addProcessingPause(ctx context.Context, db store.DBTX, application, reason string, now time.Time) error {
	now = now.UTC()
	r, found, err := loadProcessingRow(ctx, db, application, true)
	if err != nil {
		return err
	}
	if !found {
		r = processingRow{
			Application: application, State: ProcessingStateActive,
			LastChangedAt: now, CreatedAt: now, UpdatedAt: now,
		}
	}
	settleProcessing(&r, now)
	r.State = ProcessingStatePaused
	r.HoldReasons = addHold(r.HoldReasons, reason)
	r.UpdatedAt = now
	if !found {
		return insertProcessingRow(ctx, db, r)
	}
	return updateProcessingRow(ctx, db, r)
}

// clearProcessingPause removes one pause reason. The clock resumes active
// only when every pause reason is gone, so a digital VAT application with both
// applicant evidence and legal advice pauses stays paused until both arrive.
func clearProcessingPause(ctx context.Context, db store.DBTX, application, reason string, now time.Time) error {
	now = now.UTC()
	r, found, err := loadProcessingRow(ctx, db, application, true)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	settleProcessing(&r, now)
	r.HoldReasons = removeHold(r.HoldReasons, reason)
	if len(r.HoldReasons) == 0 && r.State == ProcessingStatePaused {
		r.State = ProcessingStateActive
	}
	r.UpdatedAt = now
	return updateProcessingRow(ctx, db, r)
}

// stopProcessingClock closes the interval at completion and marks the clock
// stopped so later reads report the final active and hold durations.
func stopProcessingClock(ctx context.Context, db store.DBTX, application string, now time.Time) error {
	now = now.UTC()
	r, found, err := loadProcessingRow(ctx, db, application, true)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	settleProcessing(&r, now)
	r.State = ProcessingStateStopped
	r.HoldReasons = []string{}
	r.UpdatedAt = now
	return updateProcessingRow(ctx, db, r)
}

func processingView(r processingRow, now time.Time) ProcessingClock {
	settleProcessing(&r, now)
	hours := func(seconds int64) float64 { return float64(seconds) / 3600.0 }
	return ProcessingClock{
		Application:   r.Application,
		State:         r.State,
		ActiveSeconds: r.ActiveSeconds,
		OnHoldSeconds: r.OnHoldSeconds,
		ActiveHours:   hours(r.ActiveSeconds),
		OnHoldHours:   hours(r.OnHoldSeconds),
		HoldReasons:   append([]string{}, r.HoldReasons...),
	}
}

func loadProcessingView(ctx context.Context, db store.DBTX, application string, now time.Time, deadlineHours int) (*ProcessingClock, error) {
	r, found, err := loadProcessingRow(ctx, db, application, false)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	view := processingView(r, now)
	view.DigitalVATRemainingSeconds = max(0, int64(deadlineHours)*3600-view.ActiveSeconds)
	return &view, nil
}

func legalReferralReference() string {
	return "legal-" + strings.ToLower(rand.Text())
}

func withdrawReferral(ctx context.Context, tx pgx.Tx, reference, reason string, now time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE legal_referral SET state='withdrawn', withdrawal_reason=$2, updated_at=$3
 WHERE reference=$1 AND state='open'`, reference, reason, now)
	if err != nil {
		return fmt.Errorf("withdraw referral: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonLegalReferralConflict, pointerLegalReferral, "legal referral is no longer open")
	}
	return nil
}

func hasRevisionOpinion(ctx context.Context, tx pgx.Tx, app Application) (bool, error) {
	var answered bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM legal_referral WHERE application=$1 AND registration IS NULL
 AND application_revision=$2 AND state='answered')`, app.Reference, app.Revision).Scan(&answered)
	return answered, err
}

func listDossierReferrals(ctx context.Context, tx pgx.Tx, party string) ([]LegalReferral, error) {
	rows, err := tx.Query(ctx, `SELECT `+legalReferralColumns+` FROM legal_referral
 WHERE application IN (SELECT reference FROM party_application WHERE party_ref=$1 AND state='completed')
 ORDER BY created_at,reference`, party)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (LegalReferral, error) { return scanLegalReferral(row) })
}
