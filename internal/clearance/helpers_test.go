package clearance

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

var testInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func newStepClock(at time.Time) *stepClock {
	return &stepClock{now: at}
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func testPack(t *testing.T, c clock.Clock) *countrypack.Pack {
	t.Helper()
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return pack
}

func newTestService(t *testing.T, c clock.Clock, opts ...Option) (*Service, *store.Store, *countrypack.Pack) {
	t.Helper()
	st := storetest.New(t)
	pack := testPack(t, c)
	return NewService(st, pack, c, opts...), st, pack
}

func refundCase(reference, retryKey string) CaseCommand {
	return CaseCommand{
		Reference: reference,
		RetryKey:  retryKey,
		Tasks: []TaskRequest{
			{Destination: DestinationAccounting, Action: ActionRefund},
		},
	}
}

func scalarCount(t *testing.T, db store.DBTX, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := db.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("scalar count %q: %v", query, err)
	}
	return count
}

func readOutboxEvents(t *testing.T, db store.DBTX) []outbox.Event {
	t.Helper()
	rows, err := db.Query(t.Context(),
		`SELECT event_id, specversion, event_type, source, subject, revision, sequence,
		        event_time, data, envelope
		 FROM domain_events_outbox ORDER BY id`)
	if err != nil {
		t.Fatalf("query outbox: %v", err)
	}
	defer rows.Close()
	out := make([]outbox.Event, 0)
	for rows.Next() {
		var eventID, specVersion, eventType, source, subject string
		var revision, sequence int
		var eventTime time.Time
		var data, envelope []byte
		if err := rows.Scan(&eventID, &specVersion, &eventType, &source, &subject,
			&revision, &sequence, &eventTime, &data, &envelope); err != nil {
			t.Fatalf("scan outbox: %v", err)
		}
		var event outbox.Event
		if err := json.Unmarshal(envelope, &event); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		if event.ID != eventID || event.Type != eventType || event.Subject != subject ||
			event.Sequence != sequence || event.SpecVersion != specVersion || event.Source != source {
			t.Fatalf("outbox columns and envelope disagree: row=%s/%s/%s/%d envelope=%+v",
				eventID, eventType, subject, sequence, event)
		}
		out = append(out, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate outbox: %v", err)
	}
	return out
}

func outboxEventsOfType(t *testing.T, db store.DBTX, eventType string) []outbox.Event {
	t.Helper()
	all := readOutboxEvents(t, db)
	out := make([]outbox.Event, 0)
	for _, event := range all {
		if event.Type == eventType {
			out = append(out, event)
		}
	}
	return out
}

func escalationEvents(t *testing.T, db store.DBTX) []outbox.Event {
	t.Helper()
	return outboxEventsOfType(t, db, outbox.EventType(outbox.ActionTaskEscalated))
}

func captureLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}
