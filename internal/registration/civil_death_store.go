package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type civilMatch struct {
	tin, office string
	revision    int
}

// Lock the current binding and taxpayer before checking delivery history.
// Ambiguous bindings must never select an arbitrary taxpayer.
func matchCivilDeath(ctx context.Context, tx pgx.Tx, hash string) (civilMatch, error) {
	rows, err := tx.Query(ctx, `SELECT t.tin,p.office,t.revision
 FROM party_profile_version v JOIN party p ON p.reference=v.party AND p.revision=v.revision
 JOIN taxpayer t ON t.party=p.reference
 WHERE p.kind='individual' AND v.profile ? 'eid_hash' AND v.profile->>'eid_hash'=$1
 ORDER BY t.reference LIMIT 2 FOR UPDATE OF t,p`, hash)
	if err != nil {
		return civilMatch{}, err
	}
	match, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (civilMatch, error) {
		var m civilMatch
		err := row.Scan(&m.tin, &m.office, &m.revision)
		return m, err
	})
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, pgx.ErrTooManyRows) {
		return civilMatch{}, nil
	}
	return match, err
}

func civilDeathReceived(ctx context.Context, tx pgx.Tx, ref string) (bool, error) {
	var received bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM civil_estate WHERE event_reference=$1)`, ref).Scan(&received)
	return received, err
}

func saveEstate(ctx context.Context, tx pgx.Tx, ref string, c GroundConfirmation, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO civil_estate(event_reference,case_reference,confirmation,received_at) VALUES($1,$2,$3,$4)`, c.ExternalReference, ref, c, now)
	return err
}

// receivePenaltyStop simulates the non-filer consumer in the same database.
func receivePenaltyStop(ctx context.Context, tx pgx.Tx, r TaxpayerStatusRequest) error {
	_, err := tx.Exec(ctx, `INSERT INTO non_filer_penalty_stop(case_reference,taxpayer,received_at) VALUES($1,$2,$3)`, r.Reference, r.Taxpayer, r.CreatedAt)
	return err
}

func loadCivilConfirmation(ctx context.Context, tx pgx.Tx, ref string) (*GroundConfirmation, error) {
	var c GroundConfirmation
	err := tx.QueryRow(ctx, `SELECT confirmation FROM civil_estate WHERE case_reference=$1`, ref).Scan(&c)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &c, err
}
