package accounting

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// DueDateReceiver matches assessed periods using Filing's stable reference
// function. The handoff supplies the inputs but not the obligation reference.
type DueDateReceiver struct {
	Store               *Store
	Clock               clock.Clock
	ObligationReference func(registration, returnType, periodStart string) string
}

type dueDateChange struct {
	domain.PayloadSchema
	Obligation      string `json:"obligation"`
	PreviousDueDate string `json:"previous_due_date"`
	NewDueDate      string `json:"new_due_date"`
	Cause           string `json:"cause"`
}

func (d dueDateChange) validate() error {
	if err := d.CheckSchema("ObligationDueDateChanged"); err != nil {
		return err
	}
	if d.SchemaID == "" || strings.TrimSpace(d.Obligation) == "" {
		return domain.ErrMalformedPayload
	}
	for _, date := range []string{d.PreviousDueDate, d.NewDueDate} {
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			return domain.ErrMalformedPayload
		}
	}
	switch d.Cause {
	case "calendar", "extension", "final_period", "restoration":
		return nil
	default:
		return domain.ErrMalformedPayload
	}
}

// Receive records the event and effective date together. Before the first
// assessment there is nothing to retain, as the handoff supplies both dates.
func (r DueDateReceiver) Receive(ctx context.Context, id, registration string, raw []byte) error {
	var change dueDateChange
	if id == "" || registration == "" || json.Unmarshal(raw, &change) != nil {
		return domain.ErrMalformedPayload
	}
	if err := change.validate(); err != nil {
		return err
	}
	return r.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		liabilityID, err := r.findLiability(ctx, tx, registration, change.Obligation)
		if err != nil || liabilityID == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT a.id FROM taxpayer_account a JOIN liability l ON l.account_id=a.id
			WHERE l.id=$1 FOR NO KEY UPDATE OF a`, liabilityID); err != nil {
			return err
		}
		at := r.Clock.Now()
		// A first handoff can already include the change by the time a
		// delivery retries. Compare only with Filing's history, even if a
		// payment extension has already granted the same date.
		tag, err := tx.Exec(ctx, `WITH claimed AS (
			INSERT INTO inbox_event (event_id) VALUES ($1) ON CONFLICT DO NOTHING RETURNING event_id
		), latest AS (
			SELECT liability_id,due_on,statutory_due_on FROM liability_due_date
			WHERE liability_id=$2 AND cause <> 'payment_extension'
			ORDER BY recorded_at DESC,id DESC LIMIT 1
		)
		INSERT INTO liability_due_date (liability_id,due_on,statutory_due_on,cause,recorded_at)
		SELECT liability_id,$3::text::date,statutory_due_on,$4,$5 FROM latest
		WHERE due_on<>$3::text::date AND EXISTS (SELECT FROM claimed)`,
			handoffSource+":"+id, liabilityID, change.NewDueDate, change.Cause, at)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return queueDueDateRecalculation(ctx, tx, liabilityID, at)
	})
}

func (r DueDateReceiver) findLiability(ctx context.Context, tx pgx.Tx, registration, obligation string) (int64, error) {
	rows, err := tx.Query(ctx, `SELECT l.id,l.origin_reference,l.period_start FROM taxpayer_account a
		JOIN liability l ON l.account_id=a.id
		WHERE a.registration_reference=$1 AND l.origin IN ('return','deemed')`, registration)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var returnType string
		var start time.Time
		if err := rows.Scan(&id, &returnType, &start); err != nil {
			return 0, err
		}
		if r.ObligationReference(registration, returnType, start.Format(time.DateOnly)) == obligation {
			return id, nil
		}
	}
	return 0, rows.Err()
}
