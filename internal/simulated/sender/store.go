package sender

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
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
	var family string
	if s.FamilyOf != nil {
		var ok bool
		family, ok = s.FamilyOf(message)
		if !ok {
			return "", fmt.Errorf("%w: unknown sender family", domain.ErrMalformedPayload)
		}
	}
	return event.ID, s.Enqueue(ctx, s.st, family, event)
}
