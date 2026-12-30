package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	circuitBreakerTable   = "payments.circuit_breaker"
	circuitBreakerColumns = `reference,scope,target,kind,automatic_band,reason,state,
		raised_by,raised_at,lift_requested_by,lift_requested_at,
		lift_decided_by,lift_decided_at,revision`
)

func scanCircuitBreaker(row pgx.Row) (storedCircuitBreaker, error) {
	var record storedCircuitBreaker
	err := row.Scan(&record.Reference, &record.Scope, &record.Target, &record.Kind,
		&record.AutomaticBand, &record.Reason, &record.State, &record.RaisedBy, &record.RaisedAt,
		&record.LiftRequestedBy, &record.LiftRequestedAt, &record.LiftDecidedBy,
		&record.LiftDecidedAt, &record.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedCircuitBreaker{}, domain.ErrNotFound
	}
	if err != nil {
		return storedCircuitBreaker{}, err
	}
	record.RaisedAt = record.RaisedAt.UTC()
	record.LiftRequestedAt = utcPointer(record.LiftRequestedAt)
	record.LiftDecidedAt = utcPointer(record.LiftDecidedAt)
	return record, nil
}

func utcPointer(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	at := value.UTC()
	return &at
}

func insertCircuitBreaker(ctx context.Context, tx pgx.Tx, breaker CircuitBreaker,
	actor domain.PrincipalID, at time.Time,
) (CircuitBreaker, error) {
	row, err := scanCircuitBreaker(tx.QueryRow(ctx, `INSERT INTO `+circuitBreakerTable+`
		(scope,target,kind,automatic_band,reason,state,raised_by,raised_at,revision)
		VALUES ($1,$2,$3,$4,$5,'active',$6,$7,1)
		RETURNING `+circuitBreakerColumns, breaker.Scope, breaker.Target, breaker.Kind,
		breaker.AutomaticBand, breaker.Reason, actor, at.UTC().Truncate(time.Microsecond)))
	if err != nil {
		return CircuitBreaker{}, err
	}
	return row.view(), nil
}

func lockCircuitBreaker(ctx context.Context, tx pgx.Tx, reference string) (CircuitBreaker, error) {
	row, err := scanCircuitBreaker(tx.QueryRow(ctx, `SELECT `+circuitBreakerColumns+`
		FROM `+circuitBreakerTable+` WHERE reference=$1 FOR UPDATE`, reference))
	if err != nil {
		return CircuitBreaker{}, err
	}
	return row.view(), nil
}

func updateCircuitBreakerLift(ctx context.Context, tx pgx.Tx,
	before, after CircuitBreaker,
) (CircuitBreaker, error) {
	row, err := scanCircuitBreaker(tx.QueryRow(ctx, `UPDATE `+circuitBreakerTable+`
		SET state=$2,lift_requested_by=$3,lift_requested_at=$4,
		    lift_decided_by=$5,lift_decided_at=$6,revision=revision+1
		WHERE reference=$1 AND revision=$7
		RETURNING `+circuitBreakerColumns, after.Reference, after.State, after.LiftRequestedBy,
		after.LiftRequestedAt, after.LiftDecidedBy, after.LiftDecidedAt, before.Revision))
	if errors.Is(err, pgx.ErrNoRows) {
		return CircuitBreaker{}, domain.ErrConflict
	}
	if err != nil {
		return CircuitBreaker{}, err
	}
	return row.view(), nil
}

func listCircuitBreakers(ctx context.Context, db store.DBTX) ([]CircuitBreaker, error) {
	rows, err := db.Query(ctx, `SELECT `+circuitBreakerColumns+` FROM `+circuitBreakerTable+`
		ORDER BY raised_at,reference`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CircuitBreaker, 0)
	for rows.Next() {
		row, err := scanCircuitBreaker(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row.view())
	}
	return out, rows.Err()
}

func loadActiveBreakersForClaim(ctx context.Context, tx pgx.Tx,
	taxType, lane string,
) ([]CircuitBreaker, error) {
	rows, err := tx.Query(ctx, `SELECT `+circuitBreakerColumns+` FROM `+circuitBreakerTable+`
		WHERE state IN ('active','lift_requested')
		  AND ((scope='tax_type' AND target=$1) OR (scope='lane' AND target=$2))
		ORDER BY reference`, taxType, lane)
	if err != nil {
		return nil, err
	}
	return collectCircuitBreakers(rows)
}

func loadOpenPauseBreakers(ctx context.Context, tx pgx.Tx) ([]CircuitBreaker, error) {
	rows, err := tx.Query(ctx, `SELECT `+circuitBreakerColumns+` FROM `+circuitBreakerTable+`
		WHERE state IN ('active','lift_requested') AND kind='pause'
		ORDER BY reference`)
	if err != nil {
		return nil, err
	}
	return collectCircuitBreakers(rows)
}

func collectCircuitBreakers(rows pgx.Rows) ([]CircuitBreaker, error) {
	defer rows.Close()
	var out []CircuitBreaker
	for rows.Next() {
		row, err := scanCircuitBreaker(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row.view())
	}
	return out, rows.Err()
}
