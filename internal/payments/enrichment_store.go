package payments

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const enrichmentColumns = `id,reference,claim_reference,tax_type,state,
	COALESCE(answer,''),timeout_action,requested_at,deadline_at,resolved_at,
	pack_version,revision`

func scanEnrichmentRequest(row pgx.Row) (storedEnrichmentRequest, error) {
	var stored storedEnrichmentRequest
	err := row.Scan(&stored.ID, &stored.Reference, &stored.ClaimReference, &stored.TaxType,
		&stored.State, &stored.Answer, &stored.TimeoutAction, &stored.RequestedAt,
		&stored.DeadlineAt, &stored.ResolvedAt, &stored.PackVersion, &stored.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedEnrichmentRequest{}, domain.ErrNotFound
	}
	if err != nil {
		return storedEnrichmentRequest{}, err
	}
	stored.RequestedAt = stored.RequestedAt.UTC()
	stored.DeadlineAt = stored.DeadlineAt.UTC()
	if stored.ResolvedAt != nil {
		at := stored.ResolvedAt.UTC()
		stored.ResolvedAt = &at
	}
	return stored, nil
}

func lockEnrichmentRequest(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedEnrichmentRequest, error) {
	return scanEnrichmentRequest(tx.QueryRow(ctx, `SELECT `+enrichmentColumns+`
		FROM payments.enrichment_request WHERE reference=$1 FOR UPDATE`, reference))
}

func insertEnrichmentRequest(ctx context.Context, tx pgx.Tx,
	row storedEnrichmentRequest,
) (storedEnrichmentRequest, error) {
	inserted, err := scanEnrichmentRequest(tx.QueryRow(ctx, `INSERT INTO payments.enrichment_request
		(claim_reference,tax_type,state,timeout_action,requested_at,deadline_at,pack_version)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		RETURNING `+enrichmentColumns,
		row.ClaimReference, row.TaxType, row.State, row.TimeoutAction,
		row.RequestedAt.UTC(), row.DeadlineAt.UTC(), row.PackVersion))
	if err != nil {
		return storedEnrichmentRequest{}, fmt.Errorf("insert enrichment request: %w", err)
	}
	return inserted, nil
}

func updateEnrichmentRequest(ctx context.Context, tx pgx.Tx, row storedEnrichmentRequest) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.enrichment_request
		SET state=$3, answer=NULLIF($4,''), resolved_at=$5, revision=revision+1
		WHERE reference=$1 AND revision=$2`,
		row.Reference, row.Revision-1, row.State, row.Answer, row.ResolvedAt)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func lockNextDueEnrichment(ctx context.Context, tx pgx.Tx, cutoff time.Time,
	afterID int64,
) (storedEnrichmentRequest, bool, error) {
	row, err := scanEnrichmentRequest(tx.QueryRow(ctx, `SELECT `+enrichmentColumns+`
		FROM payments.enrichment_request
		WHERE state='sent' AND deadline_at <= $1 AND id > $2
		ORDER BY id LIMIT 1 FOR UPDATE`, cutoff.UTC(), afterID))
	if errors.Is(err, domain.ErrNotFound) {
		return storedEnrichmentRequest{}, false, nil
	}
	if err != nil {
		return storedEnrichmentRequest{}, false, err
	}
	return row, true, nil
}

func updateRefundRiskLane(ctx context.Context, tx pgx.Tx, claimReference, lane string) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.risk_score SET lane=$2
		WHERE claim_reference=$1`, claimReference, lane)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrNotFound
	}
	return err
}

func enrichmentCheckpoint(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 0 {
		return 0, fmt.Errorf("payments enrichment checkpoint %q is invalid", raw)
	}
	return id, nil
}
