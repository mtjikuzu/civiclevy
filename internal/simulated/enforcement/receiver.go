package enforcement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Receipt reports whether one case request was newly recorded or already held.
type Receipt struct {
	RequestReference string `json:"request_reference"`
	Recorded         bool   `json:"recorded"`
}

// Receiver records non-filer case requests and publishes relief hold events.
type Receiver struct {
	store *store.Store
	clock clock.Clock
}

// NewReceiver builds a receiver backed by st and c.
func NewReceiver(st *store.Store, c clock.Clock) *Receiver {
	if c == nil {
		c = clock.RealClock{}
	}
	return &Receiver{store: st, clock: c}
}

// SendEvent implements delivery.EventSender for the enforcement destination.
func (r *Receiver) SendEvent(ctx context.Context, destination string, event delivery.Event) error {
	if destination != "" && destination != Destination {
		return fmt.Errorf("enforcement receiver received destination %q", destination)
	}
	if event.Source != FilingSource {
		return fmt.Errorf("enforcement receiver received source %q", event.Source)
	}
	if event.Type != FilingCaseRequestedType {
		return fmt.Errorf("enforcement receiver received event type %q", event.Type)
	}
	_, err := r.Apply(ctx, event.Source, event.Data)
	return err
}

// Apply validates and records one case request from source. An identical or
// repeated request reference keeps the first recorded case request and reports
// Recorded false.
func (r *Receiver) Apply(ctx context.Context, source string, payload []byte) (Receipt, error) {
	if r == nil || r.store == nil {
		return Receipt{}, errors.New("enforcement receiver store unavailable")
	}
	if strings.TrimSpace(source) == "" {
		return Receipt{}, errors.New("enforcement receiver source unavailable")
	}
	request, err := parseCaseRequest(payload)
	if err != nil {
		return Receipt{}, err
	}
	obligations, err := json.Marshal(request.Obligations)
	if err != nil {
		return Receipt{}, fmt.Errorf("encode case request obligations: %w", err)
	}
	tag, err := r.store.Exec(ctx, `INSERT INTO enforcement.case_request
		(request_reference, taxpayer_reference, registration_reference, tax_type,
		 obligations, collection_actions_blocked, requested_on, received_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (request_reference) DO NOTHING`,
		request.RequestReference, request.TaxpayerReference,
		request.RegistrationReference, request.TaxType, obligations,
		request.CollectionActionsBlocked, request.RequestedOn,
		r.clock.Now().UTC(),
	)
	if err != nil {
		return Receipt{}, fmt.Errorf("record case request: %w", err)
	}
	return Receipt{
		RequestReference: request.RequestReference,
		Recorded:         tag.RowsAffected() == 1,
	}, nil
}

// PlaceHold publishes one version 1 relief_hold_placed event into the
// enforcement outbox.
func (r *Receiver) PlaceHold(ctx context.Context, in ReliefHoldInput) (OutboxEvent, error) {
	payload, err := buildReliefHoldPlaced(in)
	if err != nil {
		return OutboxEvent{}, err
	}
	return r.publishHold(ctx, ActionReliefHoldPlaced, in, payload)
}

// LiftHold publishes one version 1 relief_hold_lifted event into the
// enforcement outbox.
func (r *Receiver) LiftHold(ctx context.Context, in ReliefHoldInput) (OutboxEvent, error) {
	payload, err := buildReliefHoldLifted(in)
	if err != nil {
		return OutboxEvent{}, err
	}
	return r.publishHold(ctx, ActionReliefHoldLifted, in, payload)
}

func (r *Receiver) publishHold(ctx context.Context, action string, in ReliefHoldInput,
	payload Payload,
) (OutboxEvent, error) {
	if r == nil || r.store == nil {
		return OutboxEvent{}, errors.New("enforcement receiver store unavailable")
	}
	now := r.clock.Now().UTC()
	subject := reliefHoldSubject(in)
	var event OutboxEvent
	err := r.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		sequence, err := nextOutboxSequence(ctx, tx)
		if err != nil {
			return err
		}
		event, err = NewEvent(fmt.Sprintf("enforcement-%s-%d", action, sequence),
			action, subject, 1, sequence, now, payload)
		if err != nil {
			return err
		}
		return appendOutbox(ctx, tx, event)
	})
	return event, err
}

func reliefHoldSubject(in ReliefHoldInput) string {
	if !blank(in.RegistrationReference) {
		return in.RegistrationReference
	}
	return in.TaxpayerReference + ":" + in.TaxType
}

func nextOutboxSequence(ctx context.Context, tx pgx.Tx) (int, error) {
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('enforcement.outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return 0, fmt.Errorf("next enforcement outbox sequence: %w", err)
	}
	return sequence, nil
}

func appendOutbox(ctx context.Context, tx pgx.Tx, event OutboxEvent) error {
	if err := event.Validate(); err != nil {
		return err
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode enforcement event envelope: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO enforcement.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		event.Revision, event.Sequence, event.Time, []byte(event.Data), envelope,
	); err != nil {
		return fmt.Errorf("append enforcement event: %w", err)
	}
	return nil
}
