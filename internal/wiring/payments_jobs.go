package wiring

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	paymentsJobDestinationID = "payments-jobs"
	bankStatementSchema      = "BankStatementLoaded"
	bankStatementVersion     = 1
)

type bankStatementLoadedPayload struct {
	SchemaID           string `json:"schema_id"`
	SchemaVersion      int    `json:"schema_version"`
	StatementReference string `json:"statement_reference"`
	BankAccount        string `json:"bank_account"`
	Kind               string `json:"kind"`
	LineCount          int    `json:"line_count"`
}

func buildPaymentsJobs(ctx context.Context, st *store.Store, c clock.Clock) (*paymentsmodule.JobService, error) {
	if st == nil || c == nil {
		return nil, nil
	}
	jobs, err := paymentsmodule.NewJobService(ctx, st, c)
	if err != nil {
		return nil, fmt.Errorf("configure Payments jobs: %w", err)
	}
	return jobs, nil
}

func paymentsJobRoutes(st *store.Store, c clock.Clock) []server.Option {
	if c == nil {
		return nil
	}
	handler := paymentsmodule.NewJobHandler(st, c)
	return []server.Option{
		server.WithRoute(paymentsmodule.JobsPath, handler),
		server.WithRoute(paymentsmodule.JobsPath+"/", handler),
	}
}

func paymentsJobDestination(jobs *paymentsmodule.JobService) delivery.Destination {
	subscriptions := make([]delivery.Subscription, 0)
	for _, registration := range paymentsmodule.Registrations() {
		if registration.Trigger != paymentsmodule.TriggerEvent {
			continue
		}
		subscriptions = append(subscriptions, delivery.Subscription{
			Source: accountingcontract.SourceName, EventType: registration.EventType,
		})
	}
	return delivery.Destination{
		ID:            paymentsJobDestinationID,
		Subscriptions: subscriptions,
		Grant:         auth.Principal{Fields: []string{"*"}},
		EventSender: delivery.EventSenderFunc(func(ctx context.Context, _ string, event delivery.Event) error {
			return receivePaymentJobEvent(ctx, jobs, event)
		}),
	}
}

func receivePaymentJobEvent(ctx context.Context, jobs *paymentsmodule.JobService, event delivery.Event) error {
	if event.Source != accountingcontract.Source || event.Type != paymentsmodule.BankStatementLoadedEventType {
		return fmt.Errorf("%w: unsupported Payments job event %q from %q",
			domain.ErrMalformedPayload, event.Type, event.Source)
	}
	var payload bankStatementLoadedPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return fmt.Errorf("%w: decode bank_statement_loaded: %w", domain.ErrMalformedPayload, err)
	}
	if payload.SchemaID != bankStatementSchema || payload.SchemaVersion != bankStatementVersion ||
		payload.StatementReference == "" || payload.BankAccount == "" || payload.Kind == "" ||
		payload.LineCount < 0 || event.Time.IsZero() {
		return fmt.Errorf("%w: invalid bank_statement_loaded payload", domain.ErrMalformedPayload)
	}
	return jobs.RunEvent(ctx, paymentsmodule.BankStatementLoadedEventType, event.Time)
}
