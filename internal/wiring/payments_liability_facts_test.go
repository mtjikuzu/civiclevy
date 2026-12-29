package wiring

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	liabilityFactWireRef    = "LIAB-1"
	liabilityFactWireAmount = "1200.00"
	liabilityFactWireOpen   = "open"
)

func TestPaymentsLiabilityFactConsumesSettlementEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base, registry, filing, accountingStore := openAccountingModuleStores(t)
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
		slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(accountingStore),
		WithPaymentsStore(paymentsStore))
	if err != nil {
		t.Fatal(err)
	}
	insertLiabilitySettlementEvent(t, accountingStore, 1, liabilityFactWireAmount, c.Now())
	if _, err := services.Dispatcher.DispatchDue(ctx); err != nil {
		t.Fatalf("dispatch liability settlement event: %v", err)
	}
	var count int
	var open, settlement string
	var revision int
	err = paymentsStore.QueryRow(ctx, `
		SELECT count(*), max(open_by_component->>'TAXLB'), max(settlement), max(revision)
		  FROM payments.liability_fact WHERE liability_reference = $1`,
		liabilityFactWireRef).Scan(&count, &open, &settlement, &revision)
	if err != nil || count != 1 || open != liabilityFactWireAmount ||
		settlement != liabilityFactWireOpen || revision != 1 {
		t.Fatalf("liability fact = count=%d open=%q settlement=%q revision=%d, %v",
			count, open, settlement, revision, err)
	}
	if _, err := services.Dispatcher.DispatchDue(ctx); err != nil {
		t.Fatalf("repeat dispatch: %v", err)
	}
	if err := paymentsStore.QueryRow(ctx, `
		SELECT count(*), max(open_by_component->>'TAXLB'), max(revision)
		  FROM payments.liability_fact WHERE liability_reference = $1`,
		liabilityFactWireRef).Scan(&count, &open, &revision); err != nil {
		t.Fatal(err)
	}
	if count != 1 || open != liabilityFactWireAmount || revision != 1 {
		t.Fatalf("liability fact after repeat dispatch = count=%d open=%q revision=%d",
			count, open, revision)
	}
}

func insertLiabilitySettlementEvent(t *testing.T, st *store.Store, revision int, amount string, at time.Time) {
	t.Helper()
	var sequence int
	if err := st.QueryRow(t.Context(), `SELECT nextval('accounting.outbox_sequence_seq')`).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	payload := accounting.LiabilitySettlementChanged{
		PayloadSchema:         domain.VersionOne(paymentsmodule.LiabilitySettlementChangedSchema),
		LiabilityReference:    liabilityFactWireRef,
		AccountReference:      "ACC-1",
		RegistrationReference: "REG-1",
		TaxType:               "vat",
		Currency:              "example",
		Origin:                "return",
		PeriodStart:           "2026-01-01",
		PeriodEnd:             "2026-03-31",
		DueDate:               "2026-04-24",
		Settlement:            liabilityFactWireOpen,
		OpenByComponent:       map[string]string{"TAXLB": amount},
		Revision:              revision,
	}
	event, err := accountingcontract.NewEvent(
		fmt.Sprintf("liability-settlement-changed:%s:%d", liabilityFactWireRef, revision),
		paymentsmodule.LiabilitySettlementChangedAction, liabilityFactWireRef,
		revision, sequence, at, payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO accounting.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		event.Revision, event.Sequence, event.Time, []byte(event.Data), envelope); err != nil {
		t.Fatal(err)
	}
}

func TestLiabilityFactEventValidation(t *testing.T) {
	t.Parallel()
	valid := delivery.Event{
		Source: accountingcontract.Source,
		Type:   paymentsmodule.LiabilitySettlementChangedEventType,
		Data:   json.RawMessage(`{}`),
	}
	cases := []struct {
		name  string
		event delivery.Event
		want  error
	}{
		{"wrong source", func() delivery.Event { e := valid; e.Source = "other"; return e }(), domain.ErrMalformedPayload},
		{"wrong type", func() delivery.Event {
			e := valid
			e.Type = accountingcontract.EventType("other")
			return e
		}(), domain.ErrMalformedPayload},
		{"valid route without receiver store", valid, domain.ErrUnavailable},
	}
	for _, tc := range cases {
		err := receiveLiabilityFactEvent(t.Context(), paymentsmodule.NewLiabilityFactReceiver(nil, nil, nil), tc.event)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s error = %v, want %v", tc.name, err, tc.want)
		}
	}
}
