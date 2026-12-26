package accounting

import (
	"time"

	"github.com/jackc/pgx/v5"
)

const accountingSource = "urn:civiclevy:accounting"

type accountingEvent[T any] struct {
	SpecVersion string    `json:"specversion"`
	ID          string    `json:"id"`
	Source      string    `json:"source"`
	Type        string    `json:"type"`
	Subject     string    `json:"subject"`
	Time        time.Time `json:"time"`
	Sequence    int       `json:"sequence"`
	Revision    int       `json:"revision"`
	Data        T         `json:"data"`
}

func (event accountingEvent[T]) enqueue(batch *pgx.Batch) {
	batch.Queue(`INSERT INTO accounting.outbox
			(event_id, specversion, event_type, source, subject, revision, sequence, event_time, data, envelope)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, event.ID, event.SpecVersion, event.Type, event.Source,
		event.Subject, event.Revision, event.Sequence, event.Time, event.Data, event)
}
