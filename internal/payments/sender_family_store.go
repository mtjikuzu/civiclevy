package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	senderFamilyColumns    = `family, state, switched_at, revision`
	senderFamilyOrderBySQL = ` ORDER BY array_position(
		ARRAY['clearing', 'refund', 'plan', 'tourist_refund']::text[], family)`
	senderFamilyShareLockSQL = `SELECT ` + senderFamilyColumns + ` FROM payments.sender_family
		WHERE family = $1 FOR SHARE`
	senderFamilyExclusiveLockSQL = `SELECT ` + senderFamilyColumns + ` FROM payments.sender_family
		WHERE family = $1 FOR UPDATE`
	senderFamilyAdoptionColumns = `family, reference, adopted_at, adopted_by, revision`
)

func scanSenderFamily(row pgx.Row) (senderFamilyRecord, error) {
	var record senderFamilyRecord
	err := row.Scan(&record.Family, &record.State, &record.SwitchedAt, &record.Revision)
	return record, err
}

func listSenderFamilies(ctx context.Context, db store.DBTX) ([]senderFamilyRecord, error) {
	rows, err := db.Query(ctx, `SELECT `+senderFamilyColumns+` FROM payments.sender_family`+senderFamilyOrderBySQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []senderFamilyRecord
	for rows.Next() {
		record, err := scanSenderFamily(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func lockSenderFamily(ctx context.Context, tx pgx.Tx, family string,
	exclusive bool,
) (senderFamilyRecord, bool, error) {
	query := senderFamilyShareLockSQL
	if exclusive {
		query = senderFamilyExclusiveLockSQL
	}
	record, err := scanSenderFamily(tx.QueryRow(ctx, query, family))
	if errors.Is(err, pgx.ErrNoRows) {
		return senderFamilyRecord{}, false, nil
	}
	if err != nil {
		return senderFamilyRecord{}, false, err
	}
	return record, true, nil
}

// Start from the outbox because the dispatcher creates delivery rows lazily.
func unacknowledgedProblemReport(ctx context.Context, tx pgx.Tx) (string, error) {
	var subject string
	err := tx.QueryRow(ctx, `SELECT o.subject FROM payments.outbox o
		WHERE o.source = $1 AND starts_with(o.event_id, $2) AND o.event_type = $3
		  AND NOT EXISTS (SELECT FROM payments.event_delivery d
		    WHERE d.event_id = o.event_id AND d.destination = 'accounting' AND d.state = $4)
		ORDER BY o.id LIMIT 1`, Source, paymentcontract.SimulatedSenderPrefix+"-",
		paymentcontract.TypePrefix+paymentcontract.ActionPaymentProblemReported, delivery.StateAcknowledged).Scan(&subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return subject, err
}

func updateSenderFamily(ctx context.Context, tx pgx.Tx, record senderFamilyRecord) error {
	_, err := tx.Exec(ctx, `UPDATE payments.sender_family
		SET state = $2, switched_at = $3, revision = $4
		WHERE family = $1`,
		record.Family, record.State, record.SwitchedAt, record.Revision)
	return err
}

func insertSenderFamilyAdoption(ctx context.Context, tx pgx.Tx,
	record senderFamilyAdoptionRecord,
) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO payments.sender_family_adoption
		(family, reference, adopted_at, adopted_by, revision)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (family, reference) DO NOTHING`,
		record.Family, record.Reference, record.AdoptedAt, record.AdoptedBy, record.Revision)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func liabilityBackfillCompleted(ctx context.Context, db store.DBTX) (bool, error) {
	var complete bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT FROM `+jobRunTable+`
		WHERE kind = $1 AND state = $2)`, JobLiabilityBackfill, jobStateFinished).Scan(&complete)
	return complete, err
}

func loadSenderFamilyAdoption(ctx context.Context, tx pgx.Tx,
	family, reference string,
) (senderFamilyAdoptionRecord, bool, error) {
	var record senderFamilyAdoptionRecord
	var adoptedAt time.Time
	err := tx.QueryRow(ctx, `SELECT `+senderFamilyAdoptionColumns+`
		FROM payments.sender_family_adoption
		WHERE family = $1 AND reference = $2`, family, reference).
		Scan(&record.Family, &record.Reference, &adoptedAt, &record.AdoptedBy, &record.Revision)
	record.AdoptedAt = adoptedAt
	if errors.Is(err, pgx.ErrNoRows) {
		return senderFamilyAdoptionRecord{}, false, nil
	}
	if err != nil {
		return senderFamilyAdoptionRecord{}, false, err
	}
	return record, true, nil
}
