package payments

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	planTerminationTable   = "payments.plan_termination"
	planTerminationColumns = `reference, plan_reference, state, defaulted,
		COALESCE(reason, ''), COALESCE(decision_reason, ''), maker, decided_by,
		approval_id, revision, created_at, updated_at`
	planTerminationInsertColumns = `reference, plan_reference, state, defaulted,
		reason, decision_reason, maker, decided_by, approval_id, revision, created_at, updated_at`
)

type storedPlanTermination struct {
	Reference      string
	PlanReference  string
	State          string
	Defaulted      bool
	Reason         string
	DecisionReason string
	Maker          domain.PrincipalID
	DecidedBy      domain.PrincipalID
	ApprovalID     int64
	Revision       int
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func scanPlanTermination(scanner rowScanner) (storedPlanTermination, error) {
	var row storedPlanTermination
	err := scanner.Scan(&row.Reference, &row.PlanReference, &row.State, &row.Defaulted,
		&row.Reason, &row.DecisionReason, &row.Maker, &row.DecidedBy,
		&row.ApprovalID, &row.Revision, &row.CreatedAt, &row.UpdatedAt)
	return row, err
}

func (r storedPlanTermination) view() PlanTermination {
	return PlanTermination{
		Reference: r.Reference, PlanReference: r.PlanReference, State: r.State,
		Maker: r.Maker, Reason: r.Reason, DecidedBy: r.DecidedBy,
		Revision: r.Revision, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

func nullablePlanTerminationText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func insertPlanTermination(ctx context.Context, tx pgx.Tx, row storedPlanTermination) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+planTerminationTable+` (`+planTerminationInsertColumns+`)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		row.Reference, row.PlanReference, row.State, row.Defaulted,
		nullablePlanTerminationText(row.Reason), nullablePlanTerminationText(row.DecisionReason),
		row.Maker, row.DecidedBy, row.ApprovalID, row.Revision, row.CreatedAt, row.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert plan termination %s: %w", row.Reference, err)
	}
	return nil
}

func updatePlanTermination(ctx context.Context, tx pgx.Tx, row storedPlanTermination,
	previousRevision int,
) error {
	tag, err := tx.Exec(ctx, `UPDATE `+planTerminationTable+`
		SET state = $2, decision_reason = $3, decided_by = $4, approval_id = $5,
		    revision = $6, updated_at = $7
		WHERE reference = $1 AND revision = $8`,
		row.Reference, row.State, nullablePlanTerminationText(row.DecisionReason),
		row.DecidedBy, row.ApprovalID, row.Revision, row.UpdatedAt, previousRevision)
	if err != nil {
		return fmt.Errorf("update plan termination %s: %w", row.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return planRevisionConflict()
	}
	return nil
}

func loadPlanTermination(ctx context.Context, db store.DBTX,
	reference string,
) (storedPlanTermination, bool, error) {
	row, err := scanPlanTermination(db.QueryRow(ctx, `SELECT `+planTerminationColumns+`
		FROM `+planTerminationTable+` WHERE reference = $1`, reference))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storedPlanTermination{}, false, nil
		}
		return storedPlanTermination{}, false, err
	}
	return row, true, nil
}

func lockPlanTermination(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedPlanTermination, bool, error) {
	row, err := scanPlanTermination(tx.QueryRow(ctx, `SELECT `+planTerminationColumns+`
		FROM `+planTerminationTable+` WHERE reference = $1 FOR UPDATE`, reference))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storedPlanTermination{}, false, nil
		}
		return storedPlanTermination{}, false, err
	}
	return row, true, nil
}

func lockOpenPlanTermination(ctx context.Context, tx pgx.Tx,
	planReference string,
) (storedPlanTermination, bool, error) {
	row, err := scanPlanTermination(tx.QueryRow(ctx, `SELECT `+planTerminationColumns+`
		FROM `+planTerminationTable+`
		WHERE plan_reference = $1 AND state IN ('proposed', 'approved')
		ORDER BY created_at DESC, reference DESC LIMIT 1 FOR UPDATE`, planReference))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storedPlanTermination{}, false, nil
		}
		return storedPlanTermination{}, false, err
	}
	return row, true, nil
}
