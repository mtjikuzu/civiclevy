package wiring

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	wiringOutcomeAccount = "ACC-WIRE-1"
	wiringOutcomeJournal = "JRN-WIRE-1"
)

func TestPaymentsLedgerOutcomesReachPaymentAndOrder(t *testing.T) {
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
	dispatchWiringOutcomes(t, services)
	var orderReference string
	if err := paymentsStore.QueryRow(ctx, `SELECT reference FROM payments.payment_order
		WHERE liability_reference = $1`, liabilityFactWireRef).Scan(&orderReference); err != nil {
		t.Fatal(err)
	}
	paymentService := paymentsmodule.NewPaymentService(paymentsmodule.PaymentDeps{
		Store: paymentsStore, Pack: pack, Clock: c,
	})
	allocatedPayment := recordClearedWiringPayment(t, paymentService, "400.00", orderReference, "E-WIRE-ALLOC")
	partReference := allocatedPayment.Reference + "-1"
	appendWiringAccountingEvent(t, accountingStore, wiringAccountingEvent{
		ID: "payment-allocated:" + partReference, Action: paymentsmodule.PaymentAllocatedAction,
		Subject: partReference, Revision: 1, At: c.Now(),
		Payload: accounting.PaymentAllocated{
			PaymentReply:     accounting.PaymentReply{PayloadSchema: domain.VersionOne("PaymentAllocated")},
			PaymentReference: partReference, AccountReference: "ACC-1",
			Allocations: []accounting.PaymentAllocation{{
				LiabilityReference: liabilityFactWireRef, Component: "TAXLB", Amount: "400.00",
			}},
			UnspentCredit: "0.00", JournalReference: wiringOutcomeJournal,
		},
	})
	appendWiringLiabilityFact(t, accountingStore, 2, "part_settled", "800.00", c.Now())
	dispatchWiringOutcomes(t, services)
	assertWiringPartPaidOrder(t, paymentsStore, orderReference)
	assertWiringAllocatedPayment(t, paymentService, allocatedPayment.Reference)
	heldPayment := recordClearedWiringPayment(t, paymentService, "25.00", "", "E-WIRE-HELD")
	heldPart := heldPayment.Reference + "-1"
	dispatchWiringOutcomes(t, services)
	dispatchWiringOutcomes(t, services)
	suspenseReference := assertWiringHeldPayment(t, paymentService,
		heldPayment.Reference, allocatedPayment.Reference, heldPart)
	appendWiringAccountingEvent(t, accountingStore, wiringAccountingEvent{
		ID: "suspense-cleared:" + suspenseReference, Action: paymentsmodule.SuspenseClearedAction,
		Subject: suspenseReference, Revision: 1, At: c.Now(),
		Payload: accounting.SuspenseCleared{
			PaymentReply:      accounting.PaymentReply{PayloadSchema: domain.VersionOne("SuspenseCleared")},
			SuspenseReference: suspenseReference, AccountReference: wiringOutcomeAccount,
			JournalReference: wiringOutcomeJournal,
		},
	})
	dispatchWiringOutcomes(t, services)
	assertWiringClearedPayment(t, paymentService, heldPayment.Reference)
}

func recordClearedWiringPayment(t *testing.T, svc *paymentsmodule.PaymentService,
	amount, paymentReference, entry string,
) paymentsmodule.Payment {
	t.Helper()
	actor := auth.Principal{ID: "wiring-payments", Roles: []auth.Role{paymentsmodule.RolePaymentsOfficer}}
	created, err := svc.Record(t.Context(), actor, "wire-record-"+entry,
		paymentsmodule.RecordPaymentRequest{
			Channel: "bank_transfer", BankAccount: "collections", ValueOn: "2026-12-15",
			Amount: amount, PayerReference: "Example payer", EntryReference: entry,
			PaymentReference: paymentReference,
		})
	if err != nil {
		t.Fatalf("record payment %s: %v", entry, err)
	}
	cleared, err := svc.Clear(t.Context(), actor, "wire-clear-"+entry, created.Reference)
	if err != nil {
		t.Fatalf("clear payment %s: %v", entry, err)
	}
	return cleared
}

type wiringAccountingEvent struct {
	ID       string
	Action   string
	Subject  string
	Revision int
	At       time.Time
	Payload  accountingcontract.Payload
}

func appendWiringAccountingEvent(t *testing.T, st *store.Store,
	input wiringAccountingEvent,
) {
	t.Helper()
	var sequence int
	if err := st.QueryRow(t.Context(), `SELECT nextval('accounting.outbox_sequence_seq')`).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	event, err := accountingcontract.NewEvent(input.ID, input.Action, input.Subject,
		input.Revision, sequence, input.At, input.Payload)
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

func appendWiringLiabilityFact(t *testing.T, st *store.Store, revision int,
	settlement, amount string, at time.Time,
) {
	t.Helper()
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
		Settlement:            settlement,
		OpenByComponent:       map[string]string{"TAXLB": amount},
		Revision:              revision,
	}
	appendWiringAccountingEvent(t, st, wiringAccountingEvent{
		ID:      fmt.Sprintf("liability-settlement-changed:%s:%d", liabilityFactWireRef, revision),
		Action:  paymentsmodule.LiabilitySettlementChangedAction,
		Subject: liabilityFactWireRef, Revision: revision, At: at, Payload: payload,
	})
}

func dispatchWiringOutcomes(t *testing.T, services *Services) {
	t.Helper()
	result, err := services.Dispatcher.DispatchDue(t.Context())
	if err != nil || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("dispatch outcomes = %+v, %v", result, err)
	}
}

func assertWiringPartPaidOrder(t *testing.T, st *store.Store, reference string) {
	t.Helper()
	var state, open string
	var amount int64
	err := st.QueryRow(t.Context(), `SELECT state, amount_minor, open_by_component->>'TAXLB'
		FROM payments.payment_order WHERE reference = $1`, reference).
		Scan(&state, &amount, &open)
	if err != nil || state != paymentsmodule.PaymentOrderStatePartPaid ||
		amount != 80000 || open != "800.00" {
		t.Fatalf("order = %s/%d/%s, %v", state, amount, open, err)
	}
}

func assertWiringAllocatedPayment(t *testing.T, svc *paymentsmodule.PaymentService,
	reference string,
) {
	t.Helper()
	part := wiringPaymentPart(t, svc, reference)
	if part.State != paymentsmodule.PaymentPartStateAllocated || part.AccountReference != "ACC-1" ||
		part.JournalReference != wiringOutcomeJournal || part.UnspentCredit != "0.00" ||
		len(part.Allocations) != 1 || part.Allocations[0].Amount != "400.00" {
		t.Fatalf("allocated part = %+v", part)
	}
}

func wiringPaymentPart(t *testing.T, svc *paymentsmodule.PaymentService,
	reference string,
) paymentsmodule.PaymentPart {
	t.Helper()
	actor := auth.Principal{ID: "wiring-reader", Roles: []auth.Role{paymentsmodule.RolePaymentsOfficer}}
	payment, err := svc.Get(t.Context(), actor, "wire-read", reference)
	if err != nil || len(payment.Parts) == 0 {
		t.Fatalf("read payment %s = %+v, %v", reference, payment, err)
	}
	return payment.Parts[0]
}

func assertWiringHeldPayment(t *testing.T, svc *paymentsmodule.PaymentService,
	heldReference, allocatedReference, heldPart string,
) string {
	t.Helper()
	part := wiringPaymentPart(t, svc, heldReference)
	if part.Reference != heldPart || part.State != paymentsmodule.PaymentPartStateHeld ||
		part.AccountReference != "" || part.SuspenseReference == "" {
		t.Fatalf("held part = %+v", part)
	}
	allocated := wiringPaymentPart(t, svc, allocatedReference)
	if allocated.State != paymentsmodule.PaymentPartStateAllocated {
		t.Fatalf("allocated part changed to %+v", allocated)
	}
	return part.SuspenseReference
}

func assertWiringClearedPayment(t *testing.T, svc *paymentsmodule.PaymentService,
	reference string,
) {
	t.Helper()
	part := wiringPaymentPart(t, svc, reference)
	if part.State != paymentsmodule.PaymentPartStateCleared ||
		part.AccountReference != wiringOutcomeAccount ||
		part.JournalReference != wiringOutcomeJournal {
		t.Fatalf("cleared part = %+v", part)
	}
}
