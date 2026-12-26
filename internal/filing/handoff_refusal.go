package filing

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// HandoffStateRefused is the state of a handoff Accounting refused. The
// standing line stops for that return until an officer retries it.
const HandoffStateRefused = "refused"

// HandoffRefusals applies Accounting's handoff refusals in Filing's inbox
// transaction. A refusal moves the handoff from requested to refused and
// releases nothing.
type HandoffRefusals struct{}

// NewHandoffRefusals builds the handoff refusal applier.
func NewHandoffRefusals() *HandoffRefusals {
	return &HandoffRefusals{}
}

// Apply validates and applies one Accounting refusal to the handoff named by
// its payload. An unknown handoff or a refusal that conflicts with the current
// state returns an error so the delivery is retried and dead-lettered without
// changing state.
func (h *HandoffRefusals) Apply(ctx context.Context, tx pgx.Tx, event Event) error {
	if tx == nil {
		return errors.New("filing handoff refusal requires a transaction")
	}
	if h == nil {
		return errors.New("filing handoff refusal applier unavailable")
	}
	if event.Source != AccountingSource || event.Type != EventTypeLiabilityHandoffRefused {
		return malformed("unsupported accounting event %q from %q", event.Type, event.Source)
	}
	payload, err := ReadLiabilityHandoffRefused(event.Data)
	if err != nil {
		return err
	}
	return h.apply(ctx, tx, payload)
}

func (h *HandoffRefusals) apply(ctx context.Context, tx pgx.Tx,
	payload LiabilityHandoffRefused,
) error {
	var state, reason string
	err := tx.QueryRow(ctx,
		`SELECT state, refusal_reason FROM liability_handoff
		 WHERE reference = $1 FOR UPDATE`, payload.HandoffReference).
		Scan(&state, &reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("handoff refusal %q names no handoff", payload.HandoffReference)
	}
	if err != nil {
		return fmt.Errorf("lock handoff %s for refusal: %w", payload.HandoffReference, err)
	}
	switch state {
	case HandoffStateRequested:
		return markHandoffRefused(ctx, tx, payload)
	case HandoffStateRefused:
		if reason != payload.Reason {
			return fmt.Errorf("handoff %s refusal reason %q conflicts with %q",
				payload.HandoffReference, payload.Reason, reason)
		}
		return nil
	default:
		return fmt.Errorf("handoff %s is %s and cannot be refused",
			payload.HandoffReference, state)
	}
}

func markHandoffRefused(ctx context.Context, tx pgx.Tx,
	payload LiabilityHandoffRefused,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE liability_handoff
		 SET state = $2, refusal_reason = $3, revision = revision + 1
		 WHERE reference = $1 AND state = $4`,
		payload.HandoffReference, HandoffStateRefused, payload.Reason,
		HandoffStateRequested)
	if err != nil {
		return fmt.Errorf("mark handoff %s refused: %w", payload.HandoffReference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("mark handoff %s refused: state changed concurrently",
			payload.HandoffReference)
	}
	return nil
}
