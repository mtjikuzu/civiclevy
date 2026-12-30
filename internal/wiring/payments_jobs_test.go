package wiring

import (
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type bankStatementLoadedWireEvent struct {
	SpecVersion string          `json:"specversion"`
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Type        string          `json:"type"`
	Subject     string          `json:"subject"`
	Time        time.Time       `json:"time"`
	Sequence    int             `json:"sequence"`
	Revision    int             `json:"revision"`
	Data        json.RawMessage `json:"data"`
}

func insertBankStatementLoadedEvent(t *testing.T, st *store.Store, at time.Time) {
	t.Helper()
	ctx := t.Context()
	var sequence int
	if err := st.QueryRow(ctx, `SELECT nextval('accounting.outbox_sequence_seq')`).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"schema_id":           bankStatementSchema,
		"schema_version":      bankStatementVersion,
		"statement_reference": "STMT-1",
		"bank_account":        "collections",
		"kind":                "statement",
		"line_count":          2,
	})
	if err != nil {
		t.Fatal(err)
	}
	event := bankStatementLoadedWireEvent{
		SpecVersion: "1.0", ID: "bank-statement-loaded:STMT-1",
		Source: accountingcontract.Source, Type: paymentsmodule.BankStatementLoadedEventType,
		Subject: "STMT-1", Time: at, Sequence: sequence, Revision: 1, Data: payload,
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(ctx, `INSERT INTO accounting.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		event.Revision, event.Sequence, event.Time, string(payload), string(envelope))
	if err != nil {
		t.Fatal(err)
	}
}

func paymentJobServices(t *testing.T) (*Services, *store.Store) {
	t.Helper()
	ctx := t.Context()
	base, registry, filing, accounting := openAccountingModuleStores(t)
	paymentsStore, err := OpenPaymentsStore(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	env := fullEnvironment(t)
	services, err := BuildContext(ctx, registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(accounting),
		WithPaymentsStore(paymentsStore))
	if err != nil {
		t.Fatal(err)
	}
	if services.PaymentsJobs == nil {
		t.Fatal("Payments jobs were not registered in wiring")
	}
	return services, accounting
}

func TestPaymentsJobEventStartsBankLineMatchingOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	services, accounting := paymentJobServices(t)
	paymentsStore := services.PaymentsStore
	insertBankStatementLoadedEvent(t, accounting, services.Clock.Now())
	if _, err := services.Dispatcher.DispatchDue(ctx); err != nil {
		t.Fatalf("dispatch bank statement event: %v", err)
	}
	assertPaymentsJobRuns(t, paymentsStore, paymentsmodule.JobBankLineMatching, 1)
	if _, err := services.Dispatcher.DispatchDue(ctx); err != nil {
		t.Fatalf("repeat dispatch: %v", err)
	}
	assertPaymentsJobRuns(t, paymentsStore, paymentsmodule.JobBankLineMatching, 1)
}

func assertPaymentsJobRuns(t *testing.T, st *store.Store, kind string, want int) {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.job_run
		WHERE kind = $1 AND state = 'finished'`, kind).Scan(&count)
	if err != nil || count != want {
		t.Fatalf("%s job runs = %d, %v; want %d", kind, count, err, want)
	}
}

func TestPaymentJobEventPayloadValidation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	valid := delivery.Event{
		Source: accountingcontract.Source,
		Type:   paymentsmodule.BankStatementLoadedEventType,
		Time:   time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
		Data: []byte(`{"schema_id":"BankStatementLoaded","schema_version":1,
			"statement_reference":"STMT-1","bank_account":"collections","kind":"statement","line_count":2}`),
	}
	cases := []struct {
		name  string
		event func() delivery.Event
	}{
		{"wrong source", func() delivery.Event { e := valid; e.Source = "other"; return e }},
		{"wrong type", func() delivery.Event { e := valid; e.Type = "other"; return e }},
		{"bad json", func() delivery.Event { e := valid; e.Data = []byte("{"); return e }},
		{"wrong schema", func() delivery.Event {
			e := valid
			e.Data = []byte(`{"schema_id":"Other","schema_version":1,"statement_reference":"S","bank_account":"a","kind":"statement","line_count":1}`)
			return e
		}},
		{"incomplete", func() delivery.Event {
			e := valid
			e.Data = []byte(`{"schema_id":"BankStatementLoaded","schema_version":1}`)
			return e
		}},
		{"zero time", func() delivery.Event { e := valid; e.Time = time.Time{}; return e }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := receivePaymentJobEvent(ctx, &paymentsmodule.JobService{}, tc.event())
			if !errors.Is(err, domain.ErrMalformedPayload) {
				t.Fatalf("event error = %v, want malformed payload", err)
			}
		})
	}
	if jobs, err := buildPaymentsJobs(ctx, nil, nil); err != nil || jobs != nil {
		t.Fatalf("buildPaymentsJobs without store = %v, %v", jobs, err)
	}
	if routes := paymentsJobRoutes(nil, nil); routes != nil {
		t.Fatalf("paymentsJobRoutes without clock = %v", routes)
	}
}
