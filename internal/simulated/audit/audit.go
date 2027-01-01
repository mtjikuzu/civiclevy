// Package audit simulates dispute instructions from Audit and Appeals.
package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/disputecontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/simulated/audit/migrations"
	"github.com/mtjikuzu/civiclevy/internal/simulated/sender"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Only explicit simulation enables intake.
const (
	Path          = "/api/v1/simulated-audit/messages"
	ModeEnv       = "CIVICLEVY_AUDIT_MODE"
	ModeSimulated = "simulated"
	SourceName    = migrations.Schema
)

// OpenStore isolates intake and dispatch from the Accounting schema.
func OpenStore(ctx context.Context, url string, opts ...store.Option) (*store.Store, error) {
	options := []store.Option{store.WithSchema(SourceName), store.WithSchemaBootstrap(SourceName),
		store.WithMigrations(migrations.Files()), store.WithVersionTable("audit.goose_db_version"),
		store.WithRuntimeRole("civiclevy_audit_runtime")}
	return store.New(ctx, url, append(options, opts...)...)
}

// NewHandler accepts only dispute changes. The sender supplies the envelope and version.
func NewHandler(st *store.Store, c clock.Clock, currency string, scale int, mode string) http.Handler {
	cfg := sender.Config{Path: Path, Name: "Audit", Prefix: SourceName, Source: disputecontract.Source, Enqueue: enqueue,
		Build: func(raw []byte, scale int) (sender.Outgoing, []api.FieldError, error) {
			return buildMessage(raw, currency, scale)
		}}
	return cfg.Handler(st, c, scale, mode)
}

func buildMessage(raw []byte, currency string, scale int) (sender.Outgoing, []api.FieldError, error) {
	var in struct {
		Message string `json:"message"`
		disputecontract.Change
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return sender.Outgoing{}, nil, api.ErrBadJSON
	}
	schema := disputecontract.Schema(in.Message)
	if schema == "" {
		return sender.Outgoing{}, []api.FieldError{{Pointer: "/message", Reason: "message_unknown", Detail: "Unknown Audit message."}}, nil
	}
	var issues []api.FieldError
	required := func(pointer string, missing bool) {
		if missing {
			issues = append(issues, api.FieldError{Pointer: pointer, Reason: "required", Detail: "A value is required."})
		}
	}
	required("/hold_reference", strings.TrimSpace(in.HoldReference) == "")
	required("/liability_reference", strings.TrimSpace(in.LiabilityReference) == "")
	required("/effective_at", in.EffectiveAt.IsZero())
	_, minor, err := domain.ParseMoneyInput(in.Amount, scale)
	if err != nil || minor <= 0 {
		issues = append(issues, api.FieldError{Pointer: "/amount", Reason: "amount_scale_invalid", Detail: "Supply a positive decimal within the pack scale."})
	}
	if len(issues) > 0 {
		return sender.Outgoing{}, issues, nil
	}
	amount, err := domain.NewMoney(currency, scale, minor)
	if err != nil {
		return sender.Outgoing{}, nil, err
	}
	in.Amount = amount.String()
	payload := disputecontract.Payload{PayloadSchema: domain.VersionOne(schema), Change: in.Change}
	return sender.Outgoing{EventType: disputecontract.TypePrefix + in.Message, Subject: in.LiabilityReference, Payload: payload}, nil, nil
}

func enqueue(ctx context.Context, st *store.Store, _ string, event sender.Event) error {
	return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT nextval('audit.outbox_sequence_seq')`).Scan(&event.Sequence); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO audit.outbox
            (event_id, specversion, event_type, source, subject, revision, sequence, event_time, data, envelope)
            VALUES ($1, $2, $3, $4, $5, 0, $6, $7, $8, $9)`,
			event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
			event.Sequence, event.Time, event.Data, event)
		return err
	})
}
