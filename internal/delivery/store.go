package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// Delivery states retained in event_delivery.
const (
	StatePending      = "pending"
	StateClaimed      = "claimed"
	StateAcknowledged = "acknowledged"
	StateDeadLettered = "dead_lettered"
)

// Delivery outcomes reported for an attempt or a dispatch pass.
const (
	OutcomeAcknowledged = "acknowledged"
	OutcomeFailed       = "failed"
	OutcomeDeadLettered = "dead_lettered"
	OutcomeAbandoned    = "abandoned"
)

// ErrReceiverStarting keeps a delivery pending through a startup gate, even
// when the gate takes longer than the normal retry budget.
var ErrReceiverStarting = errors.New("receiver starting")

// ErrLeaseLost reports that a claim was reclaimed before its result was
// recorded; the worker must not overwrite the newer claim.
var ErrLeaseLost = errors.New("delivery lease lost")

const deliveryColumns = `id, destination, event_id, subject, revision, sequence,
	state, attempts, next_attempt_at, lease_owner, lease_token, lease_expires_at,
	last_error, acknowledged_at, dead_lettered_at, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

// Delivery is the durable delivery record for one event at one destination.
type Delivery struct {
	ID             int64      `json:"id"`
	Destination    string     `json:"destination"`
	EventID        string     `json:"event_id"`
	Subject        string     `json:"subject"`
	Revision       int        `json:"revision"`
	Sequence       int        `json:"sequence"`
	State          string     `json:"state"`
	Attempts       int        `json:"attempts"`
	NextAttemptAt  *time.Time `json:"next_attempt_at,omitempty"`
	LeaseOwner     string     `json:"lease_owner,omitempty"`
	LeaseToken     string     `json:"lease_token,omitempty"`
	LeaseExpiresAt *time.Time `json:"lease_expires_at,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	AcknowledgedAt *time.Time `json:"acknowledged_at,omitempty"`
	DeadLetteredAt *time.Time `json:"dead_lettered_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// Attempt is one recorded delivery attempt for an event and destination.
type Attempt struct {
	ID            int64      `json:"id"`
	DeliveryID    int64      `json:"delivery_id"`
	Destination   string     `json:"destination"`
	EventID       string     `json:"event_id"`
	Attempt       int        `json:"attempt"`
	Outcome       string     `json:"outcome"`
	Error         string     `json:"error,omitempty"`
	AttemptedAt   time.Time  `json:"attempted_at"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
}

// DeadLetter is a durable dead-letter record created after attempt exhaustion.
type DeadLetter struct {
	ID             int64      `json:"id"`
	DeliveryID     int64      `json:"delivery_id"`
	Destination    string     `json:"destination"`
	EventID        string     `json:"event_id"`
	Subject        string     `json:"subject"`
	Revision       int        `json:"revision"`
	Sequence       int        `json:"sequence"`
	Attempts       int        `json:"attempts"`
	LastError      string     `json:"last_error,omitempty"`
	DeadLetteredAt time.Time  `json:"dead_lettered_at"`
	RecoveredAt    *time.Time `json:"recovered_at,omitempty"`
	RecoveryAction string     `json:"recovery_action,omitempty"`
}

func scanDelivery(scanner rowScanner) (Delivery, error) {
	var d Delivery
	err := scanner.Scan(
		&d.ID, &d.Destination, &d.EventID, &d.Subject, &d.Revision, &d.Sequence,
		&d.State, &d.Attempts, &d.NextAttemptAt, &d.LeaseOwner, &d.LeaseToken,
		&d.LeaseExpiresAt, &d.LastError, &d.AcknowledgedAt, &d.DeadLetteredAt,
		&d.CreatedAt, &d.UpdatedAt,
	)
	return d, err
}

func scanAttempt(scanner rowScanner) (Attempt, error) {
	var a Attempt
	err := scanner.Scan(
		&a.ID, &a.DeliveryID, &a.Destination, &a.EventID, &a.Attempt,
		&a.Outcome, &a.Error, &a.AttemptedAt, &a.NextAttemptAt,
	)
	return a, err
}

func scanDeadLetter(scanner rowScanner) (DeadLetter, error) {
	var d DeadLetter
	err := scanner.Scan(
		&d.ID, &d.DeliveryID, &d.Destination, &d.EventID, &d.Subject,
		&d.Revision, &d.Sequence, &d.Attempts, &d.LastError,
		&d.DeadLetteredAt, &d.RecoveredAt, &d.RecoveryAction,
	)
	return d, err
}

type claimedEvent struct {
	deliveryID   int64
	destination  string
	eventID      string
	subject      string
	revision     int
	sequence     int
	attempt      int
	token        string
	event        outbox.Event
	message      Event
	source       *sourceBinding
	payloadError error
	decodeError  error
}

func (c *claimedEvent) meta() eventMeta {
	if c.source != nil {
		return metaFromDeliveryEvent(c.source.name(), c.message)
	}
	return metaFromEvent(c.event)
}

// prepareSource only wakes destinations with outstanding work. Starting every
// possible source/destination pair at once exhausts the module pools on idle polls.
func (d *Dispatcher) prepareSource(ctx context.Context, source *sourceBinding, now time.Time, names []string) ([]string, error) {
	if err := d.validateTaskDestinations(ctx, source); err != nil {
		return nil, err
	}
	var ready []string
	err := source.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := d.materializeSource(ctx, tx, source, now); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT DISTINCT destination FROM %s
			WHERE destination=ANY($1) AND state IN ('pending','claimed')
			ORDER BY destination`, source.tables.Deliveries), names)
		if err != nil {
			return err
		}
		ready, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return ready, err
}

func (d *Dispatcher) validateSources(ctx context.Context) error {
	if d.sourceErr != nil {
		return d.sourceErr
	}
	for i := range d.sources {
		if err := d.validateTaskDestinations(ctx, &d.sources[i]); err != nil {
			return err
		}
	}
	return nil
}

func (d *Dispatcher) materializeSource(ctx context.Context, tx pgx.Tx, source *sourceBinding, now time.Time) error {
	pending, err := loadOutboxRows(ctx, tx, source)
	if err != nil {
		return err
	}
	for _, row := range pending {
		if err := d.materializeRow(ctx, tx, source, row, now); err != nil {
			return err
		}
	}
	return nil
}

type outboxRow struct {
	outboxID                 int64
	eventID, subject, evType string
	action, targetKind, dest string
	revision, sequence       int
}

func loadOutboxRows(ctx context.Context, tx pgx.Tx, source *sourceBinding) ([]outboxRow, error) {
	rows, err := tx.Query(ctx,
		fmt.Sprintf(`SELECT id, event_id, subject, revision, sequence, event_type,
		        COALESCE(data->>'action', ''), COALESCE(data->>'target_kind', ''),
		        COALESCE(data->>'destination', '')
		 FROM %s ORDER BY id`, source.tables.Outbox))
	if err != nil {
		return nil, fmt.Errorf("materialize event deliveries: %w", err)
	}
	defer rows.Close()
	pending := make([]outboxRow, 0)
	for rows.Next() {
		var row outboxRow
		if err := rows.Scan(&row.outboxID, &row.eventID, &row.subject, &row.revision,
			&row.sequence, &row.evType, &row.action, &row.targetKind, &row.dest); err != nil {
			return nil, fmt.Errorf("materialize event deliveries: %w", err)
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("materialize event deliveries: %w", err)
	}
	return pending, nil
}

func (row outboxRow) meta(source *sourceBinding) eventMeta {
	return eventMeta{
		Source: source.name(), EventType: row.evType, Action: row.action,
		TargetKind: row.targetKind, Destination: row.dest,
	}
}

func (d *Dispatcher) materializeRow(ctx context.Context, tx pgx.Tx, source *sourceBinding, row outboxRow, now time.Time) error {
	meta := row.meta(source)
	for _, destination := range d.registry.subscribersFor(meta) {
		if _, err := tx.Exec(ctx,
			fmt.Sprintf(`INSERT INTO %s
			 (destination, event_id, subject, revision, sequence, outbox_id,
			  state, next_attempt_at, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, 'pending', $7, $7, $7)
			 ON CONFLICT (destination, event_id) DO NOTHING`, source.tables.Deliveries),
			destination, row.eventID, row.subject, row.revision, row.sequence,
			row.outboxID, now,
		); err != nil {
			return fmt.Errorf("materialize event deliveries: %w", err)
		}
	}
	return nil
}

func (d *Dispatcher) validateTaskDestinations(ctx context.Context, source *sourceBinding) error {
	if source.store == nil {
		return fmt.Errorf("source %q store unavailable", source.name())
	}
	rows, err := source.store.Query(ctx,
		fmt.Sprintf(`SELECT event_id, event_type, COALESCE(data->>'destination', ''),
		        COALESCE(data->>'action', ''), COALESCE(data->>'target_kind', '')
		 FROM %s
		 WHERE event_type IN ($1, $2) ORDER BY id`, source.tables.Outbox),
		outbox.TaskEventType, outbox.RefundClearanceEventType)
	if err != nil {
		return fmt.Errorf("validate task event destinations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var eventID, eventType, destination, action, targetKind string
		if err := rows.Scan(&eventID, &eventType, &destination, &action, &targetKind); err != nil {
			return fmt.Errorf("validate task event destinations: %w", err)
		}
		meta := eventMeta{
			Source: source.name(), EventType: eventType, Action: action,
			TargetKind: targetKind, Destination: destination,
		}
		if !outbox.IsTaskDestination(destination) || !d.registry.subscribed(destination, meta) {
			return fmt.Errorf("task event %s has unknown or unconfigured destination %q", eventID, destination)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("validate task event destinations: %w", err)
	}
	return nil
}

func (d *Dispatcher) claimReadyFor(ctx context.Context, source *sourceBinding, destinations []string) ([]claimedEvent, error) {
	now := d.clock.Now().UTC()
	var claimed []claimedEvent
	err := source.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		claimed, err = d.claimSource(ctx, tx, source, destinations, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

func (d *Dispatcher) claimSource(ctx context.Context, tx pgx.Tx, source *sourceBinding,
	destinations []string, now time.Time) ([]claimedEvent, error) {
	candidates, err := selectCandidates(ctx, tx, source, destinations, now)
	if err != nil {
		return nil, err
	}
	claimed := make([]claimedEvent, 0, len(candidates))
	for i := range candidates {
		c := candidates[i]
		// An undecodable envelope already has a durable destination. Record
		// its failure without sending it or trusting its routing metadata.
		if c.decodeError == nil && !d.registry.subscribed(c.destination, c.meta()) {
			continue
		}
		if err := d.claimCandidate(ctx, tx, source, &c, now); err != nil {
			return nil, err
		}
		claimed = append(claimed, c.claimedEvent)
	}
	return claimed, nil
}

func (d *Dispatcher) claimCandidate(ctx context.Context, tx pgx.Tx, source *sourceBinding, c *claimCandidate, now time.Time) error {
	token := randToken()
	if c.state == StateClaimed {
		if err := insertAttempt(ctx, tx, source, deliveryAttempt{
			deliveryID: c.deliveryID, destination: c.destination, eventID: c.eventID,
			attempt: c.attempt, outcome: OutcomeAbandoned, errMsg: "lease expired",
			at: now, next: &now,
		}); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx,
		fmt.Sprintf(`UPDATE %s
		 SET state = 'claimed', attempts = attempts + 1, next_attempt_at = NULL,
		     lease_owner = $2, lease_token = $3, lease_expires_at = $4,
		     updated_at = $1
		 WHERE id = $5`, source.tables.Deliveries),
		now, d.owner, token, now.Add(d.cfg.LeaseDuration), c.deliveryID,
	)
	if err != nil {
		return fmt.Errorf("claim event delivery: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("claim event delivery: row missing")
	}
	c.attempt++
	c.token = token
	return nil
}

type claimCandidate struct {
	claimedEvent
	state string
}

func selectCandidates(ctx context.Context, tx pgx.Tx, source *sourceBinding, destinations []string, now time.Time) ([]claimCandidate, error) {
	rows, err := tx.Query(ctx,
		fmt.Sprintf(`SELECT d.id, d.destination, d.event_id, d.subject, d.revision, d.sequence,
		        d.state, d.attempts, o.envelope
		 FROM %s d
		 JOIN %s o ON o.event_id = d.event_id
		 WHERE d.destination = ANY($1)
		   AND ((d.state = 'pending' AND d.next_attempt_at <= $2)
		     OR (d.state = 'claimed' AND d.lease_expires_at <= $2))
		   AND NOT EXISTS (
		       SELECT 1 FROM %s earlier
		       WHERE earlier.destination = d.destination
		         AND earlier.subject = d.subject
		         AND earlier.state <> 'acknowledged'
		         AND earlier.id <> d.id
		         AND (earlier.revision, earlier.sequence, earlier.outbox_id)
		             < (d.revision, d.sequence, d.outbox_id)
		   )
		 ORDER BY d.destination, d.subject, d.revision, d.sequence, d.outbox_id
		 FOR UPDATE OF d SKIP LOCKED`,
			source.tables.Deliveries, source.tables.Outbox, source.tables.Deliveries),
		destinations, now)
	if err != nil {
		return nil, fmt.Errorf("select due event deliveries: %w", err)
	}
	defer rows.Close()
	out := make([]claimCandidate, 0)
	for rows.Next() {
		var c claimCandidate
		var envelope []byte
		if err := rows.Scan(&c.deliveryID, &c.destination, &c.eventID, &c.subject,
			&c.revision, &c.sequence, &c.state, &c.attempt, &envelope); err != nil {
			return nil, fmt.Errorf("scan due event delivery: %w", err)
		}
		event, err := decodeSourceEnvelope(source, envelope)
		if err != nil {
			c.decodeError = fmt.Errorf("decode event envelope %s: %w", c.eventID, err)
			event = Event{PayloadError: fmt.Errorf("decode event envelope %s", c.eventID)}
		}
		c.applyDecoded(source, event)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due event deliveries: %w", err)
	}
	return out, nil
}

func (c *claimedEvent) applyDecoded(source *sourceBinding, event Event) {
	c.source = source
	c.message = event
	c.payloadError = event.PayloadError
	if event.legacy != nil {
		c.event = *event.legacy
	}
}

// Keep a bad data field on its own delivery attempt. Corrupt transport
// envelopes still fail the claim because there is no decodable event.
func (c *claimedEvent) decodeEnvelope(raw []byte) error {
	event, err := decodeRegistryEnvelope(raw)
	if err != nil {
		return err
	}
	c.applyDecoded(nil, event)
	return nil
}

type deliveryAttempt struct {
	deliveryID  int64
	destination string
	eventID     string
	attempt     int
	outcome     string
	errMsg      string
	at          time.Time
	next        *time.Time
}

func insertAttempt(ctx context.Context, tx pgx.Tx, source *sourceBinding, a deliveryAttempt) error {
	_, err := tx.Exec(ctx,
		fmt.Sprintf(`INSERT INTO %s
		 (delivery_id, destination, event_id, attempt_number, outcome, error,
		  attempted_at, next_attempt_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, source.tables.Attempts),
		a.deliveryID, a.destination, a.eventID, a.attempt, a.outcome, a.errMsg, a.at, a.next,
	)
	if err != nil {
		return fmt.Errorf("record event delivery attempt: %w", err)
	}
	return nil
}

func (d *Dispatcher) acknowledge(ctx context.Context, c claimedEvent) error {
	now := d.clock.Now().UTC()
	return c.source.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			fmt.Sprintf(`UPDATE %s
			 SET state = 'acknowledged', acknowledged_at = $2, next_attempt_at = NULL,
			     lease_owner = '', lease_token = '', lease_expires_at = NULL,
			     last_error = '', updated_at = $2
			 WHERE id = $1 AND state = 'claimed' AND lease_token = $3`,
				c.source.tables.Deliveries),
			c.deliveryID, now, c.token,
		)
		if err != nil {
			return fmt.Errorf("acknowledge event delivery: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		return insertAttempt(ctx, tx, c.source, deliveryAttempt{
			deliveryID: c.deliveryID, destination: c.destination, eventID: c.eventID,
			attempt: c.attempt, outcome: OutcomeAcknowledged, at: now,
		})
	})
}

func (d *Dispatcher) fail(ctx context.Context, c claimedEvent, cause error) (string, *time.Time, error) {
	errMsg := cause.Error()
	now := d.clock.Now().UTC()
	outcome := OutcomeFailed
	var next *time.Time
	if c.attempt >= d.cfg.MaxAttempts && !errors.Is(cause, ErrReceiverStarting) {
		outcome = OutcomeDeadLettered
	} else {
		deadline := now.Add(d.cfg.RetryDelay(c.attempt))
		next = &deadline
	}
	err := c.source.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := d.recordFailure(ctx, tx, c, errMsg, outcome, now, next); err != nil {
			return err
		}
		return insertAttempt(ctx, tx, c.source, deliveryAttempt{
			deliveryID: c.deliveryID, destination: c.destination, eventID: c.eventID,
			attempt: c.attempt, outcome: OutcomeFailed, errMsg: errMsg, at: now, next: next,
		})
	})
	if err != nil {
		return "", nil, err
	}
	return outcome, next, nil
}

func (d *Dispatcher) recordFailure(ctx context.Context, tx pgx.Tx, c claimedEvent,
	errMsg, outcome string, now time.Time, next *time.Time) error {
	if outcome == OutcomeDeadLettered {
		tag, err := tx.Exec(ctx,
			fmt.Sprintf(`UPDATE %s
			 SET state = 'dead_lettered', dead_lettered_at = $2, next_attempt_at = NULL,
			     lease_owner = '', lease_token = '', lease_expires_at = NULL,
			     last_error = $4, updated_at = $2
			 WHERE id = $1 AND state = 'claimed' AND lease_token = $3`,
				c.source.tables.Deliveries),
			c.deliveryID, now, c.token, errMsg,
		)
		if err != nil {
			return fmt.Errorf("dead-letter event delivery: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		_, err = tx.Exec(ctx,
			fmt.Sprintf(`INSERT INTO %s
			 (delivery_id, destination, event_id, subject, revision, sequence,
			  attempts, last_error, dead_lettered_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
				c.source.tables.DeadLetters),
			c.deliveryID, c.destination, c.eventID, c.subject, c.revision,
			c.sequence, c.attempt, errMsg, now,
		)
		if err != nil {
			return fmt.Errorf("record dead letter: %w", err)
		}
		return nil
	}
	tag, err := tx.Exec(ctx,
		fmt.Sprintf(`UPDATE %s
		 SET state = 'pending', next_attempt_at = $2,
		     lease_owner = '', lease_token = '', lease_expires_at = NULL,
		     last_error = $4, updated_at = $5
		 WHERE id = $1 AND state = 'claimed' AND lease_token = $3`,
			c.source.tables.Deliveries),
		c.deliveryID, next, c.token, errMsg, now,
	)
	if err != nil {
		return fmt.Errorf("schedule event delivery retry: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return nil
}

// Delivery returns the durable delivery record for one destination and event.
func (d *Dispatcher) Delivery(ctx context.Context, destination, eventID string) (Delivery, bool, error) {
	if d.store == nil {
		return Delivery{}, false, fmt.Errorf("delivery store unavailable")
	}
	if d.sourceErr != nil {
		return Delivery{}, false, d.sourceErr
	}
	for i := range d.sources {
		if d.sources[i].store == nil {
			return Delivery{}, false, fmt.Errorf("source %q store unavailable", d.sources[i].name())
		}
		row, err := scanDelivery(d.sources[i].store.QueryRow(ctx,
			fmt.Sprintf(`SELECT %s FROM %s
			 WHERE destination = $1 AND event_id = $2`,
				deliveryColumns, d.sources[i].tables.Deliveries), destination, eventID))
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return Delivery{}, false, fmt.Errorf("load event delivery: %w", err)
		}
		return row, true, nil
	}
	return Delivery{}, false, nil
}

// ListDeliveries returns all delivery records for destination in order-key and
// revision order. An empty destination lists every destination.
func (d *Dispatcher) ListDeliveries(ctx context.Context, destination string) ([]Delivery, error) {
	if d.store == nil {
		return nil, fmt.Errorf("delivery store unavailable")
	}
	if d.sourceErr != nil {
		return nil, d.sourceErr
	}
	out := make([]Delivery, 0)
	for i := range d.sources {
		if d.sources[i].store == nil {
			return nil, fmt.Errorf("source %q store unavailable", d.sources[i].name())
		}
		rows, err := d.sources[i].store.Query(ctx,
			fmt.Sprintf(`SELECT %s FROM %s
			 WHERE ($1 = '' OR destination = $1)
			 ORDER BY destination, subject, revision, sequence, outbox_id`,
				deliveryColumns, d.sources[i].tables.Deliveries), destination)
		if err != nil {
			return nil, fmt.Errorf("list event deliveries: %w", err)
		}
		for rows.Next() {
			row, scanErr := scanDelivery(rows)
			if scanErr != nil {
				rows.Close()
				return nil, fmt.Errorf("scan event delivery: %w", scanErr)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate event deliveries: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

// Attempts returns all recorded attempts for one destination and event.
func (d *Dispatcher) Attempts(ctx context.Context, destination, eventID string) ([]Attempt, error) {
	if d.store == nil {
		return nil, fmt.Errorf("delivery store unavailable")
	}
	if d.sourceErr != nil {
		return nil, d.sourceErr
	}
	out := make([]Attempt, 0)
	for i := range d.sources {
		if d.sources[i].store == nil {
			return nil, fmt.Errorf("source %q store unavailable", d.sources[i].name())
		}
		rows, err := d.sources[i].store.Query(ctx,
			fmt.Sprintf(`SELECT a.id, a.delivery_id, a.destination, a.event_id, a.attempt_number,
			        a.outcome, a.error, a.attempted_at, a.next_attempt_at
			 FROM %s a
			 JOIN %s d ON d.id = a.delivery_id
			 WHERE d.destination = $1 AND d.event_id = $2
			 ORDER BY a.attempt_number, a.id`,
				d.sources[i].tables.Attempts, d.sources[i].tables.Deliveries), destination, eventID)
		if err != nil {
			return nil, fmt.Errorf("list event delivery attempts: %w", err)
		}
		for rows.Next() {
			row, scanErr := scanAttempt(rows)
			if scanErr != nil {
				rows.Close()
				return nil, fmt.Errorf("scan event delivery attempt: %w", scanErr)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate event delivery attempts: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

// ListDeadLetters returns unresolved dead-letter records, optionally filtered
// by destination. An empty destination lists every destination.
func (d *Dispatcher) ListDeadLetters(ctx context.Context, destination string) ([]DeadLetter, error) {
	if d.store == nil {
		return nil, fmt.Errorf("delivery store unavailable")
	}
	if d.sourceErr != nil {
		return nil, d.sourceErr
	}
	out := make([]DeadLetter, 0)
	for i := range d.sources {
		if d.sources[i].store == nil {
			return nil, fmt.Errorf("source %q store unavailable", d.sources[i].name())
		}
		rows, err := d.sources[i].store.Query(ctx,
			fmt.Sprintf(`SELECT id, delivery_id, destination, event_id, subject, revision, sequence,
			        attempts, last_error, dead_lettered_at, recovered_at, recovery_action
			 FROM %s
			 WHERE recovered_at IS NULL AND ($1 = '' OR destination = $1)
			 ORDER BY dead_lettered_at, id`, d.sources[i].tables.DeadLetters), destination)
		if err != nil {
			return nil, fmt.Errorf("list dead letters: %w", err)
		}
		for rows.Next() {
			row, scanErr := scanDeadLetter(rows)
			if scanErr != nil {
				rows.Close()
				return nil, fmt.Errorf("scan dead letter: %w", scanErr)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate dead letters: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

// LookupDeadLetter returns the most recent dead-letter record for one
// destination and event, including a resolved one.
func (d *Dispatcher) LookupDeadLetter(ctx context.Context, destination, eventID string) (DeadLetter, bool, error) {
	if d.store == nil {
		return DeadLetter{}, false, fmt.Errorf("delivery store unavailable")
	}
	if d.sourceErr != nil {
		return DeadLetter{}, false, d.sourceErr
	}
	for i := range d.sources {
		if d.sources[i].store == nil {
			return DeadLetter{}, false, fmt.Errorf("source %q store unavailable", d.sources[i].name())
		}
		row, err := scanDeadLetter(d.sources[i].store.QueryRow(ctx,
			fmt.Sprintf(`SELECT id, delivery_id, destination, event_id, subject, revision, sequence,
			        attempts, last_error, dead_lettered_at, recovered_at, recovery_action
			 FROM %s
			 WHERE destination = $1 AND event_id = $2
			 ORDER BY id DESC LIMIT 1`, d.sources[i].tables.DeadLetters), destination, eventID))
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return DeadLetter{}, false, fmt.Errorf("load dead letter: %w", err)
		}
		return row, true, nil
	}
	return DeadLetter{}, false, nil
}

// Pin the exact failure before taking the owning store's lock. A concurrent
// re-exhaustion must never retarget the job at a newer failure.
func (d *Dispatcher) unresolvedHandle(ctx context.Context, destination, eventID string) (letterHandle, error) {
	var handle letterHandle
	for i := range d.sources {
		source := &d.sources[i]
		if source.store == nil {
			return letterHandle{}, fmt.Errorf("source %q store unavailable", source.name())
		}
		var id int64
		err := source.store.QueryRow(ctx, fmt.Sprintf(`SELECT id FROM %s
   WHERE destination=$1 AND event_id=$2 AND recovered_at IS NULL`, source.tables.DeadLetters), destination, eventID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return letterHandle{}, fmt.Errorf("load unresolved dead letter: %w", err)
		}
		if handle.id != 0 {
			return letterHandle{}, fmt.Errorf("ambiguous dead letter across sources")
		}
		handle = letterHandle{source.name(), id}
	}
	return handle, nil
}

func lockLetter(ctx context.Context, tx pgx.Tx, source *sourceBinding, id int64) (DeadLetter, error) {
	var l DeadLetter
	err := tx.QueryRow(ctx, fmt.Sprintf(`
 SELECT l.id,l.delivery_id,l.destination,l.event_id,l.subject,l.revision,l.sequence
 FROM %s l JOIN %s o ON o.event_id=l.event_id
 WHERE l.recovered_at IS NULL AND l.id=$1 FOR UPDATE OF l`, source.tables.DeadLetters, source.tables.Outbox),
		id).Scan(&l.ID, &l.DeliveryID, &l.Destination, &l.EventID, &l.Subject, &l.Revision, &l.Sequence)
	if err != nil {
		return DeadLetter{}, fmt.Errorf("lock unresolved dead letter: %w", err)
	}
	return l, nil
}

func resolveLetter(ctx context.Context, tx pgx.Tx, source *sourceBinding, l DeadLetter, now time.Time) error {
	if _, err := tx.Exec(ctx,
		fmt.Sprintf(`UPDATE %s
			 SET recovered_at = $2, recovery_action = 'requeued'
			 WHERE id = $1`, source.tables.DeadLetters), l.ID, now,
	); err != nil {
		return fmt.Errorf("resolve dead letter: %w", err)
	}
	tag, err := tx.Exec(ctx,
		fmt.Sprintf(`UPDATE %s
			 SET state = 'pending', next_attempt_at = $2,
			     lease_owner = '', lease_token = '', lease_expires_at = NULL,
			     last_error = '', dead_lettered_at = NULL, updated_at = $2
			 WHERE id = $1 AND state = 'dead_lettered'`, source.tables.Deliveries), l.DeliveryID, now,
	)
	if err != nil {
		return fmt.Errorf("requeue dead-lettered delivery: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("requeue dead-lettered delivery: row not dead-lettered")
	}
	return nil
}
