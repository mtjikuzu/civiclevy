package wiring

import (
	"context"
	"fmt"
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// BankStatementUploadLimitEnv names the deployment setting for the largest
// bank statement file in bytes. An unset value uses 64 MiB.
const BankStatementUploadLimitEnv = "CIVICLEVY_ACCOUNTING_BANK_STATEMENT_MAX_BYTES"

func bankStatementUploadLimit(getenv func(string) string) (int64, error) {
	raw := getenv(BankStatementUploadLimitEnv)
	if raw == "" {
		return accounting.DefaultBankStatementUploadLimit, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 1 {
		return 0, fmt.Errorf("%s must be a positive integer", BankStatementUploadLimitEnv)
	}
	return value, nil
}

// OpenAccountingStore opens a store on url whose connections switch to the
// Accounting runtime role and resolve accounting before core. Callers apply
// registry migrations first.
func OpenAccountingStore(ctx context.Context, url string, opts ...store.Option) (*store.Store, error) {
	return accounting.OpenStore(ctx, url, opts...)
}

func accountingJobRoutes(st *store.Store, c clock.Clock) []server.Option {
	if st == nil {
		return nil
	}
	h := accounting.NewJobHandler(st, c)
	return []server.Option{server.WithRoute(accounting.JobsPath, h), server.WithRoute(accounting.JobsPath+"/", h)}
}

func accountingImportRoutes(st *store.Store, c clock.Clock) []server.Option {
	if st == nil {
		return nil
	}
	return []server.Option{server.WithRoute(accounting.ImportPath, accounting.NewImportHandler(st, c))}
}

func accountingReconciliationRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil {
		return nil
	}
	h := accounting.NewReconciliationHandler(st, pack, c)
	return []server.Option{server.WithRoute(accounting.ReconciliationRunsPath, h)}
}

func accountingCreditSweepRoutes(st *store.Store, c clock.Clock, pack *countrypack.Pack) []server.Option {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	h := accounting.NewCreditSweepHandler(st, pack, c)
	return []server.Option{
		server.WithRoute(accounting.CreditSweepsPath, h),
		server.WithRoute(accounting.CreditSweepsPath+"/", h),
	}
}

func accountingReportRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	h := accounting.NewReportHandler(st, pack, c)
	return []server.Option{server.WithRoute(accounting.ReportsPath, h)}
}

func accountingChargeRunRoutes(st *store.Store, c clock.Clock) []server.Option {
	if st == nil || c == nil {
		return nil
	}
	h := accounting.NewChargeRunHandler(st, c)
	return []server.Option{
		server.WithRoute(accounting.ChargeRunsPath, h),
		server.WithRoute(accounting.ChargeRunsPath+"/", h),
	}
}

// accountingOutboxSource describes the accounting outbox to the shared
// delivery dispatcher.
func accountingOutboxSource(st, filingStore *store.Store) delivery.Source {
	return delivery.Source{
		OfficeScope:       currentOfficeScope(accountingSubjects(filingStore)),
		Name:              accountingcontract.SourceName,
		CloudEventsSource: accountingcontract.Source,
		Store:             st,
		Tables: delivery.TableNames{
			Outbox:      "accounting.outbox",
			Deliveries:  "accounting.event_delivery",
			Attempts:    "accounting.event_delivery_attempt",
			DeadLetters: "accounting.event_dead_letter",
		},
		Decode: decodeAccountingEnvelope,
	}
}

func decodeAccountingEnvelope(raw []byte) (delivery.Event, error) {
	event, err := accountingcontract.DecodeEvent(raw)
	if err != nil {
		return delivery.Event{}, err
	}
	return delivery.Event{
		SpecVersion:  event.SpecVersion,
		ID:           event.ID,
		Source:       event.Source,
		Type:         event.Type,
		Subject:      event.Subject,
		Time:         event.Time,
		Sequence:     event.Sequence,
		Data:         event.Data,
		Revision:     event.Revision,
		Action:       event.Action(),
		PayloadError: event.ValidatePayload(),
	}, nil
}
