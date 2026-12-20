package migration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func insertQuarantineRecord(ctx context.Context, db store.DBTX, record QuarantineRecord) error {
	_, err := db.Exec(ctx,
		`INSERT INTO quarantine_record
		 (reference, source, source_row, tin, kind, reason, draft_reference,
		  taxpayer_reference, office, state, verified, dormant, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		record.Reference, record.Source, record.SourceRow, record.TIN, record.Kind,
		record.Reason, record.DraftReference, record.TaxpayerReference, record.Office,
		record.State, record.Verified, record.Dormant, record.CreatedAt, record.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert quarantine record: %w", err)
	}
	return nil
}

func loadQuarantineRecordForUpdate(ctx context.Context, db store.DBTX, reference string) (QuarantineRecord, bool, error) {
	var record QuarantineRecord
	var releasedAt *time.Time
	err := db.QueryRow(ctx,
		`SELECT reference, source, source_row, tin, kind, reason, draft_reference,
		        taxpayer_reference, office, state, verified, dormant, created_at,
		        updated_at, released_at
		 FROM quarantine_record WHERE reference = $1 FOR UPDATE`, reference,
	).Scan(&record.Reference, &record.Source, &record.SourceRow, &record.TIN, &record.Kind,
		&record.Reason, &record.DraftReference, &record.TaxpayerReference, &record.Office,
		&record.State, &record.Verified, &record.Dormant, &record.CreatedAt,
		&record.UpdatedAt, &releasedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return QuarantineRecord{}, false, nil
	}
	if err != nil {
		return QuarantineRecord{}, false, fmt.Errorf("load quarantine record: %w", err)
	}
	record.ReleasedAt = releasedAt
	return record, true, nil
}

func markQuarantineReleased(ctx context.Context, db store.DBTX, reference, taxpayerRef string, now time.Time) error {
	tag, err := db.Exec(ctx,
		`UPDATE quarantine_record
		 SET state = 'released', verified = true, dormant = false,
		     taxpayer_reference = $2, released_at = $3, updated_at = $3
		 WHERE reference = $1 AND state = 'quarantined'`,
		reference, taxpayerRef, now,
	)
	if err != nil {
		return fmt.Errorf("mark quarantine released: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("mark quarantine released: unexpected row count")
	}
	return nil
}

func tinRegistered(ctx context.Context, db store.DBTX, tin string) (bool, error) {
	var exists bool
	if err := db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM taxpayer WHERE tin = $1)`, tin,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check registered tin: %w", err)
	}
	return exists, nil
}

func identityRegistered(ctx context.Context, db store.DBTX, key duplicate.Key) (bool, error) {
	var exists bool
	if err := db.QueryRow(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM identity_record
			WHERE kind = $1 AND issuer = $2 AND document_kind = $3 AND number = $4
			  AND state IN ('pending', 'active', 'archived')
		)`, key.Kind, key.Issuer, key.DocumentKind, key.Number,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check registered identity: %w", err)
	}
	return exists, nil
}
