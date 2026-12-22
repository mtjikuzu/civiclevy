package outbound

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Persist the schema in queue JSON. On read the markers belong on the
// Request itself, leaving its operation-specific payload unchanged.
const requestColumns = `id, request_key, amendment, party, taxpayer, kind, destination,
	action, previous_year_end, new_year_end, previous_sector, new_sector,
	changed_fields, payload - 'schema_id' - 'schema_version', created_at, coalesce(transfer, ''), payload`

// EnqueueTx inserts req inside tx. A replay with the same deterministic key
// (or the same source and kind) leaves the existing row untouched and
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
		  changed_fields, payload, created_at, transfer)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb || $16::jsonb, $14, nullif($15, ''))
		 ON CONFLICT DO NOTHING`,
		req.Key, req.Amendment, req.Party, req.Taxpayer, req.Kind, req.Destination,
		req.Action, req.PreviousYearEnd, req.NewYearEnd, req.PreviousSector,
		req.NewSector, fields, payload, req.CreatedAt.UTC(), req.Transfer, domain.VersionOne(requestSchema),
	)
	if err != nil {
		return false, fmt.Errorf("insert outbound request: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ListByKind returns every queued request of one kind in creation order.
func ListByKind(ctx context.Context, db store.DBTX, kind string) ([]Request, error) {
	return listRequests(ctx, db, "kind", kind)
}

// ListByAmendment returns every queued request for one amendment in creation
// order.
func ListByAmendment(ctx context.Context, db store.DBTX, amendment string) ([]Request, error) {
	return listRequests(ctx, db, "amendment", amendment)
}

func listRequests(ctx context.Context, db store.DBTX, column, value string) ([]Request, error) {
	if db == nil {
		return nil, fmt.Errorf("list outbound requests: database unavailable")
	}
	if value == "" {
		return nil, fmt.Errorf("list outbound requests: %s is required", column)
	}
	rows, err := db.Query(ctx,
		`SELECT `+requestColumns+`
		 FROM outbound_request
		 WHERE `+column+` = $1
		 ORDER BY id`, value,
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
		&req.CreatedAt, &req.Transfer, &req.PayloadSchema,
	)
	if err != nil {
		return Request{}, err
	}
	if err := req.ValidateSchema(); err != nil {
		return Request{}, err
	}
	req.CreatedAt = req.CreatedAt.UTC()
	req.Payload = append(req.Payload[:0], payload...)
	return req, nil
}
