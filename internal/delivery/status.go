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
// the detail to a single destination. Destination-only lists have no roll-up.
type StatusView struct {
	Status     string `json:"status,omitempty"`
	Deliveries []View `json:"deliveries"`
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

func (d *Dispatcher) status(ctx context.Context, p auth.Principal, requestID, subject, destination string) (StatusView, error) {
	writer := audit.NewWriter(d.clock)
	event := accessEvent(p, requestID, "read_deliveries")
	var view StatusView
	var refused error
	err := d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !p.HasAnyRole(auth.RoleAuditor, auth.RoleSupervisor) || p.Office == "" || !p.OfficeAssigned() {
			refused = domain.ErrForbidden
			event.Reason = "delivery_access_denied"
			return writer.RecordReadDenied(ctx, tx, event)
		}
		if subject == "" && destination == "" {
			refused = domain.ErrInvalid
			event.Reason = "missing_delivery_filter"
			return writer.RecordActionFailed(ctx, tx, event)
		}
		rows, err := d.deliveryViews(ctx, tx, event.Office, subject, destination)
		if err != nil {
			return err
		}
		view = buildView(rows, subject, destination)
		if subject != "" {
			event.Target = subject
		}
		return writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return StatusView{}, err
	}
	return view, refused
}

func buildView(rows []View, subject, destination string) StatusView {
	view := StatusView{Deliveries: make([]View, 0, len(rows))}
	// Ordering is local to one source, destination and subject.
	states := make(map[string]string)
	for _, row := range rows {
		key := row.source + ":" + row.Destination
		if state := states[key]; state == "" || state == StateAcknowledged {
			states[key] = row.State
		}
		if destination == "" || row.Destination == destination {
			view.Deliveries = append(view.Deliveries, row)
		}
	}
	if subject != "" {
		view.Status = rollup(states)
	}
	return view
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
