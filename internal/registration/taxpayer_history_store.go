package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	snapshotIsolation      = "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"
	snapshotAuditIsolation = "SET TRANSACTION ISOLATION LEVEL READ COMMITTED"
)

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
		 ) h ON (h.next_state IN ('active', 'suspended') OR (r.reference=$7 AND h.next_state='closed'))`

func membershipActions() []string {
	return []string{ActionTypeRegistrationActivated, ActionTypeRegistrationSuspended, ActionTypeRegistrationReactivated, ActionTypeRegistrationClosed}
}

// Only resolve identity and current assignment here. All returned facts come
// from the dated projection in the same repeatable-read transaction.
func snapshotScope(ctx context.Context, tx pgx.Tx, ref string) (TaxpayerSummary, string, string, error) {
	var t TaxpayerSummary
	var office, segment string
	err := tx.QueryRow(ctx, `SELECT t.reference,t.party,t.tin,p.office,`+store.AssignmentSegmentSQL+`
 FROM type_registration r JOIN taxpayer t ON t.reference=r.taxpayer
 JOIN party p ON p.reference=t.party WHERE r.reference=$1`, ref).Scan(&t.Reference, &t.Party, &t.TIN, &office, &segment)
	return t, office, segment, err
}
