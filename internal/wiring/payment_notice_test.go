package wiring

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const paymentNoticeReceipt = "RCT-W1"

type paymentNoticeWireEvent struct {
	SpecVersion string          `json:"specversion"`
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Type        string          `json:"type"`
	Subject     string          `json:"subject"`
	Time        time.Time       `json:"time"`
	Sequence    int             `json:"sequence"`
	Revision    int             `json:"revision,omitempty"`
	Data        json.RawMessage `json:"data"`
}

func insertPaymentReceiptedEvent(t *testing.T, st *store.Store, at time.Time) string {
	t.Helper()
	ctx := t.Context()
	var sequence int
	if err := st.QueryRow(ctx, `SELECT nextval('payments.outbox_sequence_seq')`).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(paymentsmodule.PaymentReceipted{
		SchemaID: paymentsmodule.SchemaPaymentReceipted, SchemaVersion: 1,
		ReceiptReference: paymentNoticeReceipt, PaymentReference: "PAY-W1",
		TaxpayerReference: wiringTaxpayer, Amount: "12.50", Currency: "example",
	})
	if err != nil {
		t.Fatal(err)
	}
	event := paymentNoticeWireEvent{
		SpecVersion: "1.0", ID: "payment-receipted:" + paymentNoticeReceipt,
		Source: paymentsmodule.Source, Type: paymentsmodule.PaymentReceiptedType,
		Subject: paymentNoticeReceipt, Time: at, Sequence: sequence, Data: payload,
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(ctx, `INSERT INTO payments.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		event.Revision, event.Sequence, event.Time, string(payload), string(envelope))
	if err != nil {
		t.Fatal(err)
	}
	return event.ID
}

func TestPaymentReceiptedEventDeliversOneOwnerNotice(t *testing.T) {
	t.Parallel()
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
	seedAccountingOwner(t, registry, c.Now())
	env := fullEnvironment(t)
	services, err := BuildContext(ctx, registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(accounting),
		WithPaymentsStore(paymentsStore))
	if err != nil {
		t.Fatal(err)
	}
	eventID := insertPaymentReceiptedEvent(t, paymentsStore, c.Now())
	result, err := services.Dispatcher.DispatchDue(ctx)
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("DispatchDue = %+v, %v", result, err)
	}
	assertPaymentReceiptedNotice(t, registry, eventID)
	if _, err := services.Dispatcher.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	assertPaymentReceiptedNotice(t, registry, eventID)
}

func assertPaymentReceiptedNotice(t *testing.T, registry *store.Store, eventID string) {
	t.Helper()
	var count int
	var language, body, recipient string
	err := registry.QueryRow(t.Context(),
		`SELECT count(*), coalesce(min(language),''), coalesce(min(body),''), coalesce(min(recipient),'')
		 FROM owner_notice WHERE event_id=$1 AND family=$2`,
		eventID, countrypack.NoticePaymentReceipted).Scan(&count, &language, &body, &recipient)
	if err != nil || count != 1 || language != "en" || recipient == "" ||
		!strings.Contains(body, paymentNoticeReceipt) {
		t.Fatalf("notice count=%d language=%q recipient=%q body=%q err=%v",
			count, language, recipient, body, err)
	}
}
