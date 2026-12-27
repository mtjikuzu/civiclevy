package sender

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Outgoing carries the fields selected by the simulator before the outbox
// assigns a delivery identity, sequence and recording instant.
type Outgoing struct {
	EventType, Subject string
	Payload            any
}

// Event is the CloudEvents envelope stored before delivery.
type Event struct {
	SpecVersion string          `json:"specversion"`
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Type        string          `json:"type"`
	Subject     string          `json:"subject"`
	Time        time.Time       `json:"time"`
	Sequence    int             `json:"sequence"`
	Data        json.RawMessage `json:"data"`
}

type sender struct {
	Config
	st    *store.Store
	clock clock.Clock
	scale int
}

func (s sender) enqueue(ctx context.Context, message Outgoing) (string, error) {
	data, err := json.Marshal(message.Payload)
	if err != nil {
		return "", err
	}
	event := Event{SpecVersion: "1.0", ID: s.Prefix + "-" + rand.Text(), Source: s.Source,
		Type: message.EventType, Subject: message.Subject, Time: s.clock.Now().UTC(), Data: data}
	err = s.st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&event.Sequence); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO outbox
            (event_id, specversion, event_type, source, subject, revision, sequence, event_time, data, envelope)
            VALUES ($1, $2, $3, $4, $5, 0, $6, $7, $8, $9)`,
			event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
			event.Sequence, event.Time, event.Data, event)
		return err
	})
	return event.ID, err
}
