package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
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
	payloadError error
}

func (d *Dispatcher) materialize(ctx context.Context, now time.Time) error {
	if len(d.registry.Names()) == 0 {
		return nil
	}
	if err := d.validateTaskDestinations(ctx); err != nil {
		return err
	}
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		pending, err := loadOutboxRows(ctx, tx)
		if err != nil {
			return err
		}
		for _, row := range pending {
			if err := d.materializeRow(ctx, tx, row, now); err != nil {
				return err
			}
		}
		return nil
	})
}

type outboxRow struct {
	outboxID                 int64
	eventID, subject, evType string
	action, targetKind, dest string
	revision, sequence       int
}

func loadOutboxRows(ctx context.Context, tx pgx.Tx) ([]outboxRow, error) {
	rows, err := tx.Query(ctx,
		`SELECT id, event_id, subject, revision, sequence, event_type,
		        COALESCE(data->>'action', ''), COALESCE(data->>'target_kind', ''),
		        COALESCE(data->>'destination', '')
		 FROM domain_events_outbox ORDER BY id`)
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

func (d *Dispatcher) materializeRow(ctx context.Context, tx pgx.Tx, row outboxRow, now time.Time) error {
	meta := eventMeta{
		EventType: row.evType, Action: row.action,
		TargetKind: row.targetKind, Destination: row.dest,
	}
	for _, destination := range d.registry.subscribersFor(meta) {
		if _, err := tx.Exec(ctx,
			`INSERT INTO event_delivery
			 (destination, event_id, subject, revision, sequence, outbox_id,
			  state, next_attempt_at, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, 'pending', $7, $7, $7)
			 ON CONFLICT (destination, event_id) DO NOTHING`,
			destination, row.eventID, row.subject, row.revision, row.sequence,
			row.outboxID, now,
		); err != nil {
			return fmt.Errorf("materialize event deliveries: %w", err)
		}
	}
	return nil
}

func (d *Dispatcher) validateTaskDestinations(ctx context.Context) error {
	rows, err := d.store.Query(ctx,
		`SELECT event_id, event_type, COALESCE(data->>'destination', ''),
		        COALESCE(data->>'action', ''), COALESCE(data->>'target_kind', '')
		 FROM domain_events_outbox
		 WHERE event_type IN ($1, $2) ORDER BY id`,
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
			EventType: eventType, Action: action,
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

func (d *Dispatcher) claimReady(ctx context.Context) ([]claimedEvent, error) {
	return d.claimReadyFor(ctx, d.registry.Names())
}

func (d *Dispatcher) claimReadyFor(ctx context.Context, destinations []string) ([]claimedEvent, error) {
	now := d.clock.Now().UTC()
	claimed := make([]claimedEvent, 0)
	err := d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		candidates, err := selectCandidates(ctx, tx, destinations, now)
		if err != nil {
			return err
		}
		for i := range candidates {
			c := candidates[i]
			if !d.registry.Subscribed(c.destination, c.event) {
				continue
			}
			if err := d.claimCandidate(ctx, tx, &c, now); err != nil {
				return err
			}
			claimed = append(claimed, c.claimedEvent)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

func (d *Dispatcher) claimCandidate(ctx context.Context, tx pgx.Tx, c *claimCandidate, now time.Time) error {
	token := randToken()
	if c.state == StateClaimed {
		if err := insertAttempt(ctx, tx, deliveryAttempt{
			deliveryID: c.deliveryID, destination: c.destination, eventID: c.eventID,
			attempt: c.attempt, outcome: OutcomeAbandoned, errMsg: "lease expired",
			at: now, next: &now,
		}); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx,
		`UPDATE event_delivery
		 SET state = 'claimed', attempts = attempts + 1, next_attempt_at = NULL,
		     lease_owner = $2, lease_token = $3, lease_expires_at = $4,
		     updated_at = $1
		 WHERE id = $5`,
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

func selectCandidates(ctx context.Context, tx pgx.Tx, destinations []string, now time.Time) ([]claimCandidate, error) {
	rows, err := tx.Query(ctx,
		`SELECT d.id, d.destination, d.event_id, d.subject, d.revision, d.sequence,
		        d.state, d.attempts, o.envelope
		 FROM event_delivery d
		 JOIN domain_events_outbox o ON o.event_id = d.event_id
		 WHERE d.destination = ANY($1)
		   AND ((d.state = 'pending' AND d.next_attempt_at <= $2)
		     OR (d.state = 'claimed' AND d.lease_expires_at <= $2))
		   AND NOT EXISTS (
		       SELECT 1 FROM event_delivery earlier
		       WHERE earlier.destination = d.destination
		         AND earlier.subject = d.subject
		         AND earlier.state <> 'acknowledged'
		         AND earlier.id <> d.id
		         AND (earlier.revision, earlier.sequence, earlier.outbox_id)
		             < (d.revision, d.sequence, d.outbox_id)
		   )
		 ORDER BY d.destination, d.subject, d.revision, d.sequence, d.outbox_id
		 FOR UPDATE OF d SKIP LOCKED`, destinations, now)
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
		if err := c.decodeEnvelope(envelope); err != nil {
			return nil, fmt.Errorf("decode event envelope %s: %w", c.eventID, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due event deliveries: %w", err)
	}
	return out, nil
}

// Keep a bad data field on its own delivery attempt. Corrupt transport
// envelopes still fail the claim because there is no decodable event.
func (c *claimedEvent) decodeEnvelope(raw []byte) error {
	var envelope struct {
		*outbox.Event
		Data json.RawMessage `json:"data"`
	}
	envelope.Event = &c.event
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	if err := json.Unmarshal(envelope.Data, &c.event.Data); err != nil || string(envelope.Data) == "null" {
		c.payloadError = domain.ErrMalformedPayload
		return nil
	}
	c.payloadError = c.event.ValidatePayload()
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

func insertAttempt(ctx context.Context, tx pgx.Tx, a deliveryAttempt) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO event_delivery_attempt
		 (delivery_id, destination, event_id, attempt_number, outcome, error,
		  attempted_at, next_attempt_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		a.deliveryID, a.destination, a.eventID, a.attempt, a.outcome, a.errMsg, a.at, a.next,
	)
	if err != nil {
		return fmt.Errorf("record event delivery attempt: %w", err)
	}
	return nil
}

func (d *Dispatcher) acknowledge(ctx context.Context, c claimedEvent) error {
	now := d.clock.Now().UTC()
	return d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`UPDATE event_delivery
			 SET state = 'acknowledged', acknowledged_at = $2, next_attempt_at = NULL,
			     lease_owner = '', lease_token = '', lease_expires_at = NULL,
			     last_error = '', updated_at = $2
			 WHERE id = $1 AND state = 'claimed' AND lease_token = $3`,
			c.deliveryID, now, c.token,
		)
		if err != nil {
			return fmt.Errorf("acknowledge event delivery: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		return insertAttempt(ctx, tx, deliveryAttempt{
			deliveryID: c.deliveryID, destination: c.destination, eventID: c.eventID,
			attempt: c.attempt, outcome: OutcomeAcknowledged, at: now,
		})
	})
}

func (d *Dispatcher) fail(ctx context.Context, c claimedEvent, errMsg string) (string, *time.Time, error) {
	now := d.clock.Now().UTC()
	outcome := OutcomeFailed
	var next *time.Time
	if c.attempt >= d.cfg.MaxAttempts {
		outcome = OutcomeDeadLettered
	} else {
		deadline := now.Add(d.cfg.RetryDelay(c.attempt))
		next = &deadline
	}
	err := d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := d.recordFailure(ctx, tx, c, errMsg, outcome, now, next); err != nil {
			return err
		}
		return insertAttempt(ctx, tx, deliveryAttempt{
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
			`UPDATE event_delivery
			 SET state = 'dead_lettered', dead_lettered_at = $2, next_attempt_at = NULL,
			     lease_owner = '', lease_token = '', lease_expires_at = NULL,
			     last_error = $4, updated_at = $2
			 WHERE id = $1 AND state = 'claimed' AND lease_token = $3`,
			c.deliveryID, now, c.token, errMsg,
		)
		if err != nil {
			return fmt.Errorf("dead-letter event delivery: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO event_dead_letter
			 (delivery_id, destination, event_id, subject, revision, sequence,
			  attempts, last_error, dead_lettered_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			c.deliveryID, c.destination, c.eventID, c.subject, c.revision,
			c.sequence, c.attempt, errMsg, now,
		)
		if err != nil {
			return fmt.Errorf("record dead letter: %w", err)
		}
		return nil
	}
	tag, err := tx.Exec(ctx,
		`UPDATE event_delivery
		 SET state = 'pending', next_attempt_at = $2,
		     lease_owner = '', lease_token = '', lease_expires_at = NULL,
		     last_error = $4, updated_at = $5
		 WHERE id = $1 AND state = 'claimed' AND lease_token = $3`,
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
	row, err := scanDelivery(d.store.QueryRow(ctx,
		`SELECT `+deliveryColumns+` FROM event_delivery
		 WHERE destination = $1 AND event_id = $2`, destination, eventID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Delivery{}, false, nil
	}
	if err != nil {
		return Delivery{}, false, fmt.Errorf("load event delivery: %w", err)
	}
	return row, true, nil
}

// ListDeliveries returns all delivery records for destination in order-key and
// revision order. An empty destination lists every destination.
func (d *Dispatcher) ListDeliveries(ctx context.Context, destination string) ([]Delivery, error) {
	if d.store == nil {
		return nil, fmt.Errorf("delivery store unavailable")
	}
	rows, err := d.store.Query(ctx,
		`SELECT `+deliveryColumns+` FROM event_delivery
		 WHERE ($1 = '' OR destination = $1)
		 ORDER BY destination, subject, revision, sequence, outbox_id`, destination)
	if err != nil {
		return nil, fmt.Errorf("list event deliveries: %w", err)
	}
	defer rows.Close()
	out := make([]Delivery, 0)
	for rows.Next() {
		row, scanErr := scanDelivery(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan event delivery: %w", scanErr)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate event deliveries: %w", err)
	}
	return out, nil
}

// Attempts returns all recorded attempts for one destination and event.
func (d *Dispatcher) Attempts(ctx context.Context, destination, eventID string) ([]Attempt, error) {
	if d.store == nil {
		return nil, fmt.Errorf("delivery store unavailable")
	}
	rows, err := d.store.Query(ctx,
		`SELECT a.id, a.delivery_id, a.destination, a.event_id, a.attempt_number,
		        a.outcome, a.error, a.attempted_at, a.next_attempt_at
		 FROM event_delivery_attempt a
		 JOIN event_delivery d ON d.id = a.delivery_id
		 WHERE d.destination = $1 AND d.event_id = $2
		 ORDER BY a.attempt_number, a.id`, destination, eventID)
	if err != nil {
		return nil, fmt.Errorf("list event delivery attempts: %w", err)
	}
	defer rows.Close()
	out := make([]Attempt, 0)
	for rows.Next() {
		row, scanErr := scanAttempt(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan event delivery attempt: %w", scanErr)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate event delivery attempts: %w", err)
	}
	return out, nil
}

// ListDeadLetters returns unresolved dead-letter records, optionally filtered
// by destination. An empty destination lists every destination.
func (d *Dispatcher) ListDeadLetters(ctx context.Context, destination string) ([]DeadLetter, error) {
	if d.store == nil {
		return nil, fmt.Errorf("delivery store unavailable")
	}
	rows, err := d.store.Query(ctx,
		`SELECT id, delivery_id, destination, event_id, subject, revision, sequence,
		        attempts, last_error, dead_lettered_at, recovered_at, recovery_action
		 FROM event_dead_letter
		 WHERE recovered_at IS NULL AND ($1 = '' OR destination = $1)
		 ORDER BY dead_lettered_at, id`, destination)
	if err != nil {
		return nil, fmt.Errorf("list dead letters: %w", err)
	}
	defer rows.Close()
	out := make([]DeadLetter, 0)
	for rows.Next() {
		row, scanErr := scanDeadLetter(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan dead letter: %w", scanErr)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dead letters: %w", err)
	}
	return out, nil
}

// LookupDeadLetter returns the most recent dead-letter record for one
// destination and event, including a resolved one.
func (d *Dispatcher) LookupDeadLetter(ctx context.Context, destination, eventID string) (DeadLetter, bool, error) {
	if d.store == nil {
		return DeadLetter{}, false, fmt.Errorf("delivery store unavailable")
	}
	row, err := scanDeadLetter(d.store.QueryRow(ctx,
		`SELECT id, delivery_id, destination, event_id, subject, revision, sequence,
		        attempts, last_error, dead_lettered_at, recovered_at, recovery_action
		 FROM event_dead_letter
		 WHERE destination = $1 AND event_id = $2
		 ORDER BY id DESC LIMIT 1`, destination, eventID))
	if errors.Is(err, pgx.ErrNoRows) {
		return DeadLetter{}, false, nil
	}
	if err != nil {
		return DeadLetter{}, false, fmt.Errorf("load dead letter: %w", err)
	}
	return row, true, nil
}

type recoveryKey struct {
	id                   int64
	destination, eventID string
}

func lockLetter(ctx context.Context, tx pgx.Tx, key recoveryKey, office string) (DeadLetter, error) {
	var l DeadLetter
	err := tx.QueryRow(ctx, `
 SELECT l.id,l.delivery_id,l.destination,l.event_id,l.subject,l.revision,l.sequence
 FROM event_dead_letter l JOIN domain_events_outbox o ON o.event_id=l.event_id
 WHERE l.recovered_at IS NULL AND
 (($1>0 AND l.id=$1 AND o.data->>'office'=$2) OR
 ($1=0 AND l.destination=$3 AND l.event_id=$4))
 FOR UPDATE OF l`, key.id, office, key.destination, key.eventID).Scan(&l.ID, &l.DeliveryID, &l.Destination, &l.EventID, &l.Subject, &l.Revision, &l.Sequence)
	if err != nil {
		return DeadLetter{}, fmt.Errorf("load unresolved dead letter: %w", err)
	}
	return l, nil
}

func resolveLetter(ctx context.Context, tx pgx.Tx, l DeadLetter, now time.Time) error {
	if _, err := tx.Exec(ctx,
		`UPDATE event_dead_letter
			 SET recovered_at = $2, recovery_action = 'requeued'
			 WHERE id = $1`, l.ID, now,
	); err != nil {
		return fmt.Errorf("resolve dead letter: %w", err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE event_delivery
			 SET state = 'pending', next_attempt_at = $2,
			     lease_owner = '', lease_token = '', lease_expires_at = NULL,
			     last_error = '', dead_lettered_at = NULL, updated_at = $2
			 WHERE id = $1 AND state = 'dead_lettered'`, l.DeliveryID, now,
	)
	if err != nil {
		return fmt.Errorf("requeue dead-lettered delivery: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("requeue dead-lettered delivery: row not dead-lettered")
	}
	return nil
}
