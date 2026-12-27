package accountingcontract

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// AppendReply shares the Accounting outbox and sequence between handoff
// replies and refusals of Payments instructions in the caller's transaction.
func AppendReply(ctx context.Context, tx pgx.Tx, id, action, subject string, at time.Time, payload Payload) error {
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return fmt.Errorf("next accounting outbox sequence: %w", err)
	}
	event, err := NewEvent(id, action, subject, 1, sequence, at, payload)
	if err != nil {
		return err
	}
	return appendOutbox(ctx, tx, event)
}

func appendOutbox(ctx context.Context, tx pgx.Tx, event OutboxEvent) error {
	if err := event.Validate(); err != nil {
		return err
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode accounting event envelope: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (event_id) DO NOTHING`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		event.Revision, event.Sequence, event.Time, []byte(event.Data), envelope,
	); err != nil {
		return fmt.Errorf("append accounting event: %w", err)
	}
	return nil
}
