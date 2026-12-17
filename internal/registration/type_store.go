package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func parseDay(value string) (time.Time, error) {
	day, err := time.Parse("2006-01-02", value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse day %q: %w", value, err)
	}
	return day, nil
}

func loadTypeRegistrationByReference(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (TypeRegistration, bool, error) {
	query := typeRegistrationSelect + " WHERE r.reference = $1"
	if forUpdate {
		query += " FOR UPDATE OF r"
	}
	reg, err := scanTypeRegistration(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return TypeRegistration{}, false, nil
	}
	if err != nil {
		return TypeRegistration{}, false, fmt.Errorf("load type registration: %w", err)
	}
	return reg, true, nil
}

func loadTypeRegistrationForTaxpayer(ctx context.Context, db store.DBTX, taxpayer, reference string, forUpdate bool) (TypeRegistration, bool, error) {
	query := typeRegistrationSelect + " WHERE r.reference = $1 AND r.taxpayer = $2"
	if forUpdate {
		query += " FOR UPDATE OF r"
	}
	reg, err := scanTypeRegistration(db.QueryRow(ctx, query, reference, taxpayer))
	if errors.Is(err, pgx.ErrNoRows) {
		return TypeRegistration{}, false, nil
	}
	if err != nil {
		return TypeRegistration{}, false, fmt.Errorf("load taxpayer type registration: %w", err)
	}
	return reg, true, nil
}

func approveTypeRegistration(ctx context.Context, db store.DBTX, reference string, revision int, effectiveStart string, now time.Time) (bool, error) {
	day, err := parseDay(effectiveStart)
	if err != nil {
		return false, err
	}
	tag, err := db.Exec(ctx,
		`UPDATE type_registration
		 SET state = 'approved', effective_start = $3, updated_at = $4
		 WHERE reference = $1 AND revision = $2 AND state = 'pending'`,
		reference, revision, day, now,
	)
	if err != nil {
		return false, fmt.Errorf("approve type registration: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func transitionTypeRegistrationState(ctx context.Context, db store.DBTX, reference string, revision int, fromState, toState string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE type_registration
		 SET state = $3, updated_at = $4
		 WHERE reference = $1 AND revision = $2 AND state = $5`,
		reference, revision, toState, now, fromState,
	)
	if err != nil {
		return false, fmt.Errorf("transition type registration state: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func activateTypeRegistrationRow(ctx context.Context, db store.DBTX, reference string, revision int, effectiveStart, frequency, firstPeriodStart string, now time.Time) (bool, error) {
	day, err := parseDay(effectiveStart)
	if err != nil {
		return false, err
	}
	var firstPeriod any
	if firstPeriodStart != "" {
		parsed, parseErr := parseDay(firstPeriodStart)
		if parseErr != nil {
			return false, parseErr
		}
		firstPeriod = parsed
	}
	tag, err := db.Exec(ctx,
		`UPDATE type_registration
		 SET state = 'active', effective_start = $3, frequency = NULLIF($4, ''),
		     first_period_start = $5, updated_at = $6
		 WHERE reference = $1 AND revision = $2 AND state = 'approved'`,
		reference, revision, day, frequency, firstPeriod, now,
	)
	if err != nil {
		return false, fmt.Errorf("activate type registration: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func loadDueApprovedRegistrations(ctx context.Context, db store.DBTX, day string) ([]TypeRegistration, error) {
	parsed, err := parseDay(day)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx,
		typeRegistrationSelect+` WHERE r.state = 'approved' AND r.effective_start IS NOT NULL
		 AND r.effective_start <= $1
		 ORDER BY r.effective_start, r.requested_at, r.reference
		 FOR UPDATE OF r SKIP LOCKED`, parsed,
	)
	if err != nil {
		return nil, fmt.Errorf("load due approved type registrations: %w", err)
	}
	defer rows.Close()
	out := make([]TypeRegistration, 0)
	for rows.Next() {
		reg, scanErr := scanTypeRegistration(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan due type registration: %w", scanErr)
		}
		out = append(out, reg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due type registrations: %w", err)
	}
	return out, nil
}

func loadDatedMemberships(ctx context.Context, db store.DBTX, taxpayer, day string) ([]TypeRegistration, error) {
	parsed, err := parseDay(day)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx,
		typeRegistrationSelect+` WHERE r.taxpayer = $1
		 AND r.state IN ('active', 'suspended', 'closed')
		 AND r.effective_start IS NOT NULL
		 AND r.effective_start <= $2
		 AND (r.effective_end IS NULL OR r.effective_end > $2)
		 ORDER BY r.requested_at, r.reference`, taxpayer, parsed,
	)
	if err != nil {
		return nil, fmt.Errorf("load dated memberships: %w", err)
	}
	defer rows.Close()
	out := make([]TypeRegistration, 0)
	for rows.Next() {
		reg, scanErr := scanTypeRegistration(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan dated membership: %w", scanErr)
		}
		out = append(out, reg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dated memberships: %w", err)
	}
	return out, nil
}

func insertTypeRegistrationDecision(ctx context.Context, db store.DBTX, d Decision) error {
	if _, err := db.Exec(ctx,
		`INSERT INTO type_registration_decision
		 (target, target_revision, action, actor, office, reason, recorded_at, pack_version)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		d.Target, d.Revision, d.Action, d.Actor, d.Office, d.Reason, d.RecordedAt, d.PackVersion,
	); err != nil {
		return fmt.Errorf("insert type registration decision: %w", err)
	}
	if _, err := db.Exec(ctx,
		`INSERT INTO registration_decision
		 (target, target_revision, action, actor, office, reason, recorded_at, pack_version)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		d.Target, d.Revision, d.Action, d.Actor, d.Office, d.Reason, d.RecordedAt, d.PackVersion,
	); err != nil {
		return fmt.Errorf("insert shared type registration decision: %w", err)
	}
	return nil
}

func loadTypeRegistrationDecisions(ctx context.Context, db store.DBTX, target string) ([]Decision, error) {
	rows, err := db.Query(ctx,
		`SELECT target, target_revision, action, actor, office, reason, recorded_at, pack_version
		 FROM type_registration_decision WHERE target = $1 ORDER BY id`, target,
	)
	if err != nil {
		return nil, fmt.Errorf("load type registration decisions: %w", err)
	}
	defer rows.Close()
	out := make([]Decision, 0)
	for rows.Next() {
		var d Decision
		if err := rows.Scan(&d.Target, &d.Revision, &d.Action, &d.Actor, &d.Office, &d.Reason, &d.RecordedAt, &d.PackVersion); err != nil {
			return nil, fmt.Errorf("scan type registration decision: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate type registration decisions: %w", err)
	}
	return out, nil
}

func insertActivationBlockIfNew(ctx context.Context, db store.DBTX, registration, day, reason string, now time.Time) (bool, error) {
	parsed, err := parseDay(day)
	if err != nil {
		return false, err
	}
	tag, err := db.Exec(ctx,
		`INSERT INTO type_registration_activation_block (registration, day, reason, recorded_at)
		 VALUES ($1, $2, $3, $4) ON CONFLICT (registration, day) DO NOTHING`,
		registration, parsed, reason, now,
	)
	if err != nil {
		return false, fmt.Errorf("record type activation block: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
