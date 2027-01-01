package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// StatusView reports the whole subject's status even when the caller narrows
// the detail to a single destination. Counts cover all matching details.
type StatusView struct {
	Total      int            `json:"total"`
	Counts     map[string]int `json:"counts"`
	NextOffset *int           `json:"next_offset,omitempty"`
	Status     string         `json:"status,omitempty"`
	Deliveries []View         `json:"deliveries"`
}

// View deliberately excludes payloads, lease credentials and raw sender errors.
type View struct {
	source         string
	Subject        string        `json:"subject"`
	EventID        string        `json:"event_id"`
	Destination    string        `json:"destination"`
	Revision       int           `json:"revision"`
	Sequence       int           `json:"sequence"`
	State          string        `json:"state"`
	NextAttemptAt  *time.Time    `json:"next_attempt_at,omitempty"`
	AcknowledgedAt *time.Time    `json:"acknowledged_at,omitempty"`
	Attempts       []AttemptView `json:"attempts"`
	DeadLetter     *LetterView   `json:"dead_letter,omitempty"`
}

func (v *View) setSource(source string) {
	v.source = source
	if v.DeadLetter != nil {
		v.DeadLetter.setHandle(source)
	}
}

// AttemptView is one completed send or expired claim.
type AttemptView struct {
	Attempt       int        `json:"attempt"`
	Outcome       string     `json:"outcome"`
	AttemptedAt   time.Time  `json:"attempted_at"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
}

// LetterView identifies the specific unresolved failure eligible for recovery.
type LetterView struct {
	// Only Registry letters expose a legacy numeric ID.
	ID             int64     `json:"id,omitempty"`
	Handle         string    `json:"handle"`
	DeadLetteredAt time.Time `json:"dead_lettered_at"`
}

const deliveryKind = "event-delivery"

func accessEvent(p auth.Principal, requestID, purpose string) audit.Event {
	return audit.Event{Actor: p.ID, Office: string(p.Office), Correlation: requestID, Channel: audit.ChannelStaff,
		Target: deliveryKind, TargetKind: deliveryKind, Purpose: purpose, Reason: purpose}
}

func (d *Dispatcher) status(ctx context.Context, p auth.Principal, requestID, subject, destination string, bounds page) (StatusView, error) {
	writer := audit.NewWriter(d.clock)
	event := accessEvent(p, requestID, "read_deliveries")
	var view StatusView
	var refused error
	record := writer.RecordRead
	switch {
	case !p.HasAnyRole(auth.RoleAuditor, auth.RoleSupervisor) || p.Office == "" || !p.OfficeAssigned():
		refused = domain.ErrForbidden
		event.Reason = "delivery_access_denied"
		record = writer.RecordReadDenied
	case subject == "" && destination == "":
		refused = domain.ErrInvalid
		event.Reason = "missing_delivery_filter"
		record = writer.RecordActionFailed
	case bounds.limit < 1 || bounds.limit > 200 || bounds.offset < 0:
		refused = domain.ErrInvalid
		event.Reason = "invalid_delivery_page"
		record = writer.RecordActionFailed
	default:
		err := d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, scopeIsolation+", READ ONLY"); err != nil {
				return err
			}
			var err error
			view, err = d.deliveryViews(ctx, tx, event.Office, subject, destination, bounds)
			return err
		})
		if err != nil {
			return StatusView{}, err
		}
		if subject != "" {
			event.Target = subject
		}
	}
	// Append to the shared audit chain at read committed, after releasing
	// the read snapshot. Withhold the result unless the audit commits.
	err := d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return record(ctx, tx, event)
	})
	if err != nil {
		return StatusView{}, err
	}
	return view, refused
}

type page struct{ limit, offset int }

type statusPage struct {
	StatusView
	page
	destination string
	streams     map[string]string
}

// Select detail only after checking office and subscription. The offset is
// shared across sources. Nonmatching destinations still affect subject status.
func (p *statusPage) include(name string) bool {
	if p.destination != "" && p.destination != name {
		return false
	}
	pos := p.Total
	p.Total++
	if pos < p.offset {
		return false
	}
	if pos-p.offset < p.limit {
		return true
	}
	if p.NextOffset == nil {
		p.NextOffset = &pos
	}
	return false
}

func (p *statusPage) record(source, name, state string) {
	if p.destination == "" || p.destination == name {
		p.Counts[state]++
	}
	// Only the first unacknowledged event in a queue determines whether
	// the stream is blocked. Pending successors cannot hide a dead letter.
	key := source + ":" + name
	if current := p.streams[key]; current == "" || current == StateAcknowledged {
		p.streams[key] = state
	}
}

func rollup(states map[string]string) string {
	acknowledged := 0
	for _, state := range states {
		switch state {
		case StateAcknowledged:
			acknowledged++
		case StateDeadLettered:
		default:
			return "in_progress"
		}
	}
	switch {
	case len(states) == 0:
		return "in_progress"
	case acknowledged == len(states):
		return "complete"
	case acknowledged == 0:
		return "failed"
	default:
		return "partial"
	}
}
