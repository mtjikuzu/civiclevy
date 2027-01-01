package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CheckDrained checks every configured source after dispatchers and publishers
// have stopped. It neither materializes deliveries nor advances retries.
func (d *Dispatcher) CheckDrained(ctx context.Context) error {
	if err := d.validateSources(ctx); err != nil {
		return err
	}
	var failures []error
	for i := range d.sources {
		source := &d.sources[i]
		err := source.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return d.checkSourceDrained(ctx, tx, source)
		})
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", source.name(), err))
		}
	}
	return errors.Join(failures...)
}

type deliveryKey struct{ destination, eventID string }

func (d *Dispatcher) checkSourceDrained(ctx context.Context, tx pgx.Tx, source *sourceBinding) error {
	events, err := loadOutboxRows(ctx, tx, source)
	if err != nil {
		return err
	}
	expected := make(map[deliveryKey]struct{})
	for _, row := range events {
		for _, dest := range d.registry.subscribersFor(row.meta(source)) {
			expected[deliveryKey{dest, row.eventID}] = struct{}{}
		}
	}
	// An unresolved letter is evidence even if the delivery state has changed.
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT destination, event_id, state, last_error, next_attempt_at, lease_expires_at
		FROM %s
		UNION ALL
		SELECT destination, event_id, 'unresolved letter', last_error, NULL, NULL
		FROM %s WHERE recovered_at IS NULL`, source.tables.Deliveries, source.tables.DeadLetters))
	if err != nil {
		return err
	}
	defer rows.Close()
	var failures []error
	for rows.Next() {
		var item Delivery
		if err := rows.Scan(&item.Destination, &item.EventID, &item.State,
			&item.LastError, &item.NextAttemptAt, &item.LeaseExpiresAt); err != nil {
			return err
		}
		delete(expected, deliveryKey{item.Destination, item.EventID})
		if item.State != StateAcknowledged {
			failures = append(failures, fmt.Errorf("%s event %s: %s (next_attempt_at=%v lease_expires_at=%v) %s",
				item.Destination, item.EventID, item.State, item.NextAttemptAt, item.LeaseExpiresAt, item.LastError))
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for key := range expected {
		failures = append(failures, fmt.Errorf("%s event %s: missing delivery", key.destination, key.eventID))
	}
	return errors.Join(failures...)
}
