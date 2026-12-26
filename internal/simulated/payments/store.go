package payments

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments/migrations"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// OpenStore uses the Payments role for dispatch as well as intake.
func OpenStore(ctx context.Context, url string, opts ...store.Option) (*store.Store, error) {
	options := []store.Option{
		store.WithSchema(migrations.Schema), store.WithSchemaBootstrap(migrations.Schema),
		store.WithMigrations(migrations.Files()), store.WithVersionTable("payments.goose_db_version"),
		store.WithRuntimeRole("civiclevy_payments_runtime"),
	}
	return store.New(ctx, url, append(options, opts...)...)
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
	st    *store.Store
	clock clock.Clock
	scale int
}

func (s sender) enqueue(ctx context.Context, payment PaymentCleared) (string, error) {
	data, err := json.Marshal(payment)
	if err != nil {
		return "", err
	}
	event := Event{SpecVersion: "1.0", ID: "payments-" + rand.Text(), Source: Source,
		Type: PaymentClearedType, Subject: payment.subject(), Time: s.clock.Now().UTC(), Data: data}
	err = s.st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT nextval('payments.outbox_sequence_seq')`).Scan(&event.Sequence); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO payments.outbox
            (event_id, specversion, event_type, source, subject, revision, sequence, event_time, data, envelope)
            VALUES ($1, $2, $3, $4, $5, 0, $6, $7, $8, $9)`,
			event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
			event.Sequence, event.Time, event.Data, event)
		return err
	})
	return event.ID, err
}
