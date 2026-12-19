package outbound

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const requestColumns = `id, request_key, amendment, party, taxpayer, kind, destination,
	action, previous_year_end, new_year_end, previous_sector, new_sector,
	changed_fields, payload, created_at`

// EnqueueTx inserts req inside tx. A replay with the same deterministic key
// (or the same amendment and kind) leaves the existing row untouched and
// reports created=false. The row commits or rolls back with tx.
func EnqueueTx(ctx context.Context, tx pgx.Tx, req Request) (bool, error) {
	if tx == nil {
		return false, fmt.Errorf("enqueue outbound request: transaction unavailable")
	}
	if err := req.valid(); err != nil {
		return false, err
	}
	payload, err := req.payload()
	if err != nil {
		return false, err
	}
	fields := req.ChangedFields
	if fields == nil {
		fields = []string{}
	}
	tag, err := tx.Exec(ctx,
		`INSERT INTO outbound_request
		 (request_key, amendment, party, taxpayer, kind, destination, action,
		  previous_year_end, new_year_end, previous_sector, new_sector,
		  changed_fields, payload, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		 ON CONFLICT DO NOTHING`,
		req.Key, req.Amendment, req.Party, req.Taxpayer, req.Kind, req.Destination,
		req.Action, req.PreviousYearEnd, req.NewYearEnd, req.PreviousSector,
		req.NewSector, fields, payload, req.CreatedAt.UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("insert outbound request: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ListByKind returns every queued request of one kind in creation order.
func ListByKind(ctx context.Context, db store.DBTX, kind string) ([]Request, error) {
	if db == nil {
		return nil, fmt.Errorf("list outbound requests: database unavailable")
	}
	if kind == "" {
		return nil, fmt.Errorf("list outbound requests: kind is required")
	}
	rows, err := db.Query(ctx,
		`SELECT `+requestColumns+`
		 FROM outbound_request
		 WHERE kind = $1
		 ORDER BY id`, kind,
	)
	if err != nil {
		return nil, fmt.Errorf("list outbound requests: %w", err)
	}
	defer rows.Close()
	out := make([]Request, 0)
	for rows.Next() {
		req, scanErr := scanRequest(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan outbound request: %w", scanErr)
		}
		out = append(out, req)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate outbound requests: %w", err)
	}
	return out, nil
}

// ListByAmendment returns every queued request for one amendment in creation
// order.
func ListByAmendment(ctx context.Context, db store.DBTX, amendment string) ([]Request, error) {
	if db == nil {
		return nil, fmt.Errorf("list outbound requests: database unavailable")
	}
	if amendment == "" {
		return nil, fmt.Errorf("list outbound requests: amendment is required")
	}
	rows, err := db.Query(ctx,
		`SELECT `+requestColumns+`
		 FROM outbound_request
		 WHERE amendment = $1
		 ORDER BY id`, amendment,
	)
	if err != nil {
		return nil, fmt.Errorf("list outbound requests: %w", err)
	}
	defer rows.Close()
	out := make([]Request, 0)
	for rows.Next() {
		req, scanErr := scanRequest(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan outbound request: %w", scanErr)
		}
		out = append(out, req)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate outbound requests: %w", err)
	}
	return out, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRequest(scanner rowScanner) (Request, error) {
	var req Request
	var payload []byte
	err := scanner.Scan(
		&req.ID, &req.Key, &req.Amendment, &req.Party, &req.Taxpayer, &req.Kind,
		&req.Destination, &req.Action, &req.PreviousYearEnd, &req.NewYearEnd,
		&req.PreviousSector, &req.NewSector, &req.ChangedFields, &payload,
		&req.CreatedAt,
	)
	if err != nil {
		return Request{}, err
	}
	req.CreatedAt = req.CreatedAt.UTC()
	req.Payload = append(req.Payload[:0], payload...)
	return req, nil
}
