package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func historySnapshot(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ")
	return err
}

// Take both the value and its provenance from the revision that changed it.
// A backdated correction can otherwise carry a future bank from its base.
func bankRevisionAt(ctx context.Context, db store.DBTX, party, day string, cutoff time.Time) (int, *string, error) {
	var revision int
	var bank *string
	err := db.QueryRow(ctx,
		`SELECT c.revision, v.profile->>'bank_reference'
		   FROM profile_effective_change c
		   JOIN party_profile_version v USING (party, revision)
		   WHERE c.party = $1 AND c.field_path = '/profile/bank_reference'
		     AND c.effective_date <= $2::date AND c.recorded_at <= $3
		   ORDER BY c.recorded_at DESC, c.revision DESC LIMIT 1`, party, day, cutoff).Scan(&revision, &bank)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, nil
	}
	return revision, bank, err
}

func ownershipAt(ctx context.Context, db store.DBTX, taxpayer, day string, cutoff time.Time) (*HistoricalOwnership, []byte, error) {
	var version HistoricalOwnership
	var payload []byte
	err := db.QueryRow(ctx,
		`SELECT version, recorded_at, payload_ciphertext
		 FROM ownership_effective_interval
		 WHERE taxpayer = $1 AND effective_date <= $2::date AND recorded_at <= $3
		 ORDER BY recorded_at DESC, version DESC LIMIT 1`, taxpayer, day, cutoff).Scan(&version.Version, &version.RecordedAt, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	return &version, payload, err
}

const membershipTransitionJoin = ` JOIN LATERAL (
		   SELECT target_revision, next_state, recorded_at FROM history_record
		   WHERE target = r.reference AND purpose = 'tax_type_registration' AND recorded_at <= $3
		     AND action = ANY($4)
		     AND CASE action
		         WHEN $5 THEN r.effective_start
		         WHEN $6 THEN r.effective_end
		         ELSE (recorded_at AT TIME ZONE 'UTC')::date END <= $2::date
		   ORDER BY id DESC LIMIT 1
		 ) h ON h.next_state IN ('active', 'suspended')`

func membershipActions() []string {
	return []string{ActionTypeRegistrationActivated, ActionTypeRegistrationSuspended, ActionTypeRegistrationReactivated, ActionTypeRegistrationClosed}
}

// Use the transition known at the cutoff, never the current mutable state.
// Activation and closure use membership boundaries. Other transitions apply
// on their UTC recording day, just as in membershipStateAsOf.
func registrationsAt(ctx context.Context, db store.DBTX, taxpayer, day string, cutoff time.Time) ([]HistoricalRegistration, error) {
	rows, err := db.Query(ctx,
		`SELECT r.reference, r.type, h.target_revision, h.next_state, h.recorded_at,
		 to_char(r.effective_start, 'YYYY-MM-DD'), COALESCE(r.fin, ''), r.branch_reference,
		 COALESCE(f.frequency, r.frequency, ''), d.details, r.dormant, r.exempt
		 FROM type_registration r
		`+membershipTransitionJoin+`
		 LEFT JOIN type_registration_details d ON d.registration = r.reference
		 LEFT JOIN LATERAL (
		   SELECT frequency FROM filing_frequency_instruction
		   WHERE registration = r.reference AND effective_start <= $2::date AND applied_at <= $3
		   ORDER BY effective_start DESC LIMIT 1
		 ) f ON true
		 WHERE r.taxpayer = $1 AND r.effective_start <= $2::date
		 ORDER BY r.requested_at, r.reference`, taxpayer, day, cutoff,
		membershipActions(), ActionTypeRegistrationActivated, ActionTypeRegistrationClosed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return pgx.CollectRows(rows, pgx.RowToStructByPos[HistoricalRegistration])
}
