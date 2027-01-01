package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const frequencySelect = `SELECT c.reference,c.registration,c.previous_frequency,c.frequency,
 c.proposed_start::text,c.state,c.revision,c.proposed_by,COALESCE(c.recommended_by,''),
 COALESCE(c.decided_by,''),c.guard,COALESCE(i.effective_start::text,'')
 FROM vat_frequency_change c LEFT JOIN filing_frequency_instruction i ON i.change_ref=c.reference `

func scanFrequency(row pgx.Row) (frequencyChange, error) {
	var c frequencyChange
	err := row.Scan(&c.Reference, &c.Registration, &c.Previous, &c.Frequency, &c.Start, &c.State, &c.Revision, &c.proposer, &c.recommender, &c.decider, &c.guard, &c.Effective)
	c.Warning = c.guard.Warning
	return c, err
}

func loadFrequency(ctx context.Context, tx pgx.Tx, ref string) (frequencyChange, error) {
	c, err := scanFrequency(tx.QueryRow(ctx, frequencySelect+" WHERE c.reference=$1 FOR UPDATE OF c", ref))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, refuse(refusalTargetTypeRegistration, "", domain.ErrNotFound)
	}
	return c, err
}

func frequencyQueue(ctx context.Context, tx pgx.Tx, office, state string) ([]frequencyChange, error) {
	rows, err := tx.Query(ctx, frequencySelect+`
 JOIN type_registration r ON r.reference=c.registration
 JOIN taxpayer t ON t.reference=r.taxpayer
 JOIN party p ON p.reference=t.party
 WHERE p.office=$1 AND c.state=$2 ORDER BY c.created_at,c.reference`, office, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []frequencyChange{}
	for rows.Next() {
		c, err := scanFrequency(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

func saveFrequency(ctx context.Context, tx pgx.Tx, c frequencyChange, now time.Time) error {
	if c.Revision == 1 {
		_, err := tx.Exec(ctx, `INSERT INTO vat_frequency_change
 (reference,registration,previous_frequency,frequency,proposed_start,state,revision,proposed_by,guard,created_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, c.Reference, c.Registration, c.Previous, c.Frequency, c.Start, c.State, c.Revision, c.proposer, c.guard, now)
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE vat_frequency_change SET state=$3,revision=revision+1,
 recommended_by=NULLIF($4,''),decided_by=NULLIF($5,''),proposed_start=$6,guard=$7
 WHERE reference=$1 AND revision=$2`, c.Reference, c.Revision-1, c.State, c.recommender, c.decider, c.Start, c.guard)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "frequency change changed concurrently")
	}
	return nil
}

// Serialize the Registry decision and instruction with resumption. Ask Filing
// for opened periods at the same instant used to choose the effective date.
func applyFrequency(ctx context.Context, tx pgx.Tx, opened OpenedPeriodsPort,
	c *frequencyChange, start string, now time.Time,
) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1)::bigint)`, c.guard.Type); err != nil {
		return err
	}
	if opened == nil {
		return errors.New("filing opened-periods port unavailable")
	}
	latest, err := opened.OpenedThrough(ctx, now, c.Registration)
	if err != nil {
		return err
	}
	open := now
	if latest.After(open) {
		open = latest
	}
	c.Effective = firstUnopenedStart(start, c.Previous, c.Frequency, open)
	tag, err := tx.Exec(ctx, `INSERT INTO filing_frequency_instruction
 (change_ref,registration,frequency,effective_start,applied_at) VALUES ($1,$2,$3,$4,$5)
 ON CONFLICT DO NOTHING`, c.Reference, c.Registration, c.Frequency, c.Effective, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonFrequencyConflict, "/frequency_change", "frequency instruction already recorded")
	}
	return nil
}

func projectFrequency(ctx context.Context, db store.DBTX, reg *TypeRegistration, day string) error {
	return projectFrequencyAt(ctx, db, reg, day, nil)
}

func projectFrequencyAt(ctx context.Context, db store.DBTX, reg *TypeRegistration, day string, cutoff *time.Time) error {
	err := db.QueryRow(ctx, `SELECT frequency FROM filing_frequency_instruction
 WHERE registration=$1 AND effective_start <= $2 AND ($3::timestamptz IS NULL OR applied_at <= $3) ORDER BY effective_start DESC LIMIT 1`, reg.Reference, day, cutoff).Scan(&reg.Frequency)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// Filing instructions are committed only on approval, even when the
// schedule starts later. The interval runs from that approval.
func lastFrequencyApproval(ctx context.Context, tx pgx.Tx, registration string) (frequencyApproval, error) {
	var last frequencyApproval
	err := tx.QueryRow(ctx, `SELECT c.previous_frequency,i.applied_at
 FROM filing_frequency_instruction i JOIN vat_frequency_change c ON c.reference=i.change_ref
 WHERE i.registration=$1 ORDER BY i.applied_at DESC,i.effective_start DESC LIMIT 1`, registration).Scan(&last.previous, &last.at)
	if errors.Is(err, pgx.ErrNoRows) {
		return last, nil
	}
	return last, err
}
