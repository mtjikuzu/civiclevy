package payments

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func outcomeEvent(action, subject, data string) delivery.Event {
	return delivery.Event{
		ID: "evt-" + action + ":" + subject, Source: accountingcontract.Source,
		Type: accountingcontract.EventType(action), Action: action,
		Subject: subject, Data: []byte(data),
	}
}

func consumeOutcome(t *testing.T, consumer *PaymentOutcomeConsumer, event delivery.Event) {
	t.Helper()
	if err := consumer.Consume(t.Context(), event); err != nil {
		t.Fatalf("consume %s %s: %v", event.Action, event.Subject, err)
	}
}

func outcomeAllocatedData(part, amount string) string {
	return fmt.Sprintf(`{"schema_id":"PaymentAllocated","schema_version":1,
		"payment_reference":%q,"account_reference":%q,
		"allocations":[{"liability_reference":%q,"component":%q,"amount":%q}],
		"unspent_credit":"0.00","journal_reference":"JRN-1"}`,
		part, liabilityTestAccount, liabilityTestRef, liabilityTestComponent, amount)
}

func outcomeHeldData(part, suspense string) string {
	return fmt.Sprintf(`{"schema_id":"PaymentHeldInSuspense","schema_version":1,
		"payment_reference":%q,"suspense_reference":%q}`, part, suspense)
}

func outcomeClearedData(suspense, account, journal string) string {
	return fmt.Sprintf(`{"schema_id":"SuspenseCleared","schema_version":1,
		"suspense_reference":%q,"account_reference":%q,"journal_reference":%q}`,
		suspense, account, journal)
}

func clearedOutcomePart(t *testing.T, svc *PaymentService, amount, paymentRef string) Payment {
	t.Helper()
	req := bankPaymentRequest()
	req.EntryReference = "E-OUTCOME-" + paymentRef
	req.Amount = amount
	req.PaymentReference = paymentRef
	created := recordPayment(t, svc, req)
	cleared, err := svc.Clear(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference)
	if err != nil {
		t.Fatalf("clear payment: %v", err)
	}
	return cleared
}

func TestPaymentPartOutcomeAllocatesPartAndUpdatesOrder(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack := paymentTestService(t, st)
	receiver, _, _ := orderReceiver(t, st)
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: liabilityTestRef, Account: liabilityTestAccount, Registration: liabilityTestReg,
		TaxType: orderTestVAT, Due: "2026-04-24", Settlement: "open", Amount: "1200.00",
	})
	order := orderByLiability(t, st, liabilityTestRef)
	cleared := clearedOutcomePart(t, svc, "400.00", order.Reference)
	if cleared.State != PaymentStateCleared || len(cleared.Parts) != 1 ||
		cleared.Parts[0].State != PaymentPartStatePending || cleared.Parts[0].Amount != "400.00" {
		t.Fatalf("cleared payment = %+v", cleared)
	}
	part := cleared.Parts[0]
	consumer := NewPaymentOutcomeConsumer(st, pack, clock.NewFixedClock(historyInstant), receiptTestSigner(t, pack), nil)
	event := outcomeEvent(PaymentAllocatedAction, part.Reference,
		outcomeAllocatedData(part.Reference, "400.00"))
	consumeOutcome(t, consumer, event)
	read := readOutcomePayment(t, svc, cleared.Reference)
	assertAllocatedPart(t, read.Parts)
	revision, updated := storedOutcomeRevision(t, st, part.Reference)
	consumeOutcome(t, consumer, event)
	assertOutcomeUnchanged(t, st, cleared.Reference, part.Reference, revision, updated, "1")
	assertInstructionAnswered(t, st, part.Reference)
	receiveOrderFact(t, receiver, orderFactJSON(t, liabilityTestRef, 2, "part_settled", "800.00"))
	assertPartPaidOrder(t, st, pack)
}

func readOutcomePayment(t *testing.T, svc *PaymentService, reference string) Payment {
	t.Helper()
	read, err := svc.Get(t.Context(), paymentTestReader(), paymentTestRequest, reference)
	if err != nil {
		t.Fatalf("read payment %s: %v", reference, err)
	}
	return read
}

func assertAllocatedPart(t *testing.T, parts []PaymentPart) {
	t.Helper()
	if len(parts) != 1 {
		t.Fatalf("parts = %+v", parts)
	}
	part := parts[0]
	if part.State != PaymentPartStateAllocated || part.AccountReference != liabilityTestAccount ||
		part.JournalReference != "JRN-1" || part.UnspentCredit != "0.00" ||
		len(part.Allocations) != 1 || part.Allocations[0].LiabilityReference != liabilityTestRef ||
		part.Allocations[0].Component != liabilityTestComponent || part.Allocations[0].Amount != "400.00" {
		t.Fatalf("allocated part = %+v", part)
	}
}

func storedOutcomeRevision(t *testing.T, st *Store, reference string) (int, time.Time) {
	t.Helper()
	var revision int
	var updated time.Time
	err := st.QueryRow(t.Context(), `SELECT revision, updated_at FROM payments.payment_part_outcome
		WHERE reference = $1`, reference).Scan(&revision, &updated)
	if err != nil {
		t.Fatalf("read outcome revision %s: %v", reference, err)
	}
	return revision, updated
}

func assertOutcomeUnchanged(t *testing.T, st *Store, paymentRef, reference string,
	revision int, updated time.Time, allocationCount string,
) {
	t.Helper()
	gotRevision, gotUpdated := storedOutcomeRevision(t, st, reference)
	if gotRevision != revision || !gotUpdated.Equal(updated) {
		t.Fatalf("outcome changed to revision %d updated %v, want %d %v",
			gotRevision, gotUpdated, revision, updated)
	}
	var allocations, answered int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.payment_part_allocation WHERE payment_reference = $1),
		(SELECT count(*) FROM history_record WHERE target = $2 AND action = $3)`,
		paymentRef, instructionTarget(ActionPaymentCleared, reference),
		instructionAnsweredAction).Scan(&allocations, &answered)
	if err != nil || fmt.Sprint(allocations) != allocationCount || answered != 1 {
		t.Fatalf("allocations=%d want %s, answered history=%d, err=%v",
			allocations, allocationCount, answered, err)
	}
}

func assertInstructionAnswered(t *testing.T, st *Store, reference string) {
	t.Helper()
	var state string
	err := st.QueryRow(t.Context(), `SELECT state FROM payments.instruction
		WHERE message = $1 AND reference = $2`, ActionPaymentCleared, reference).Scan(&state)
	if err != nil || state != InstructionStateAnswered {
		t.Fatalf("instruction state = %q, %v; want answered", state, err)
	}
}

func assertPartPaidOrder(t *testing.T, st *Store, pack *countrypack.Pack) {
	t.Helper()
	row := orderByLiability(t, st, liabilityTestRef)
	view, err := row.view(pack.FractionalDigits)
	if err != nil || row.State != PaymentOrderStatePartPaid || view.Amount != "800.00" ||
		view.OpenByComponent[liabilityTestComponent] != "800.00" {
		t.Fatalf("order row=%+v view=%+v err=%v", row, view, err)
	}
}

func TestPaymentPartOutcomeHeldInSuspenseAndCleared(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack := paymentTestService(t, st)
	consumer := NewPaymentOutcomeConsumer(st, pack, clock.NewFixedClock(historyInstant), receiptTestSigner(t, pack), nil)
	cleared := clearedOutcomePart(t, svc, "125.25", "")
	part := cleared.Parts[0]
	held := outcomeHeldData(part.Reference, "SUS-1")
	consumeOutcome(t, consumer, outcomeEvent(PaymentHeldInSuspenseAction, part.Reference, held))
	read := readOutcomePayment(t, svc, cleared.Reference)
	if len(read.Parts) != 1 || read.Parts[0].State != PaymentPartStateHeld ||
		read.Parts[0].AccountReference != "" || read.Parts[0].SuspenseReference != "SUS-1" ||
		len(read.Parts[0].Allocations) != 0 || read.Parts[0].UnspentCredit != "" {
		t.Fatalf("held part = %+v", read.Parts)
	}
	revision, updated := storedOutcomeRevision(t, st, part.Reference)
	consumeOutcome(t, consumer, outcomeEvent(PaymentHeldInSuspenseAction, part.Reference, held))
	assertOutcomeUnchanged(t, st, cleared.Reference, part.Reference, revision, updated, "0")
	consumeOutcome(t, consumer, outcomeEvent(SuspenseClearedAction, "SUS-1",
		outcomeClearedData("SUS-1", "ACC-9", "JRN-9")))
	read = readOutcomePayment(t, svc, cleared.Reference)
	if read.Parts[0].State != PaymentPartStateCleared || read.Parts[0].AccountReference != "ACC-9" ||
		read.Parts[0].JournalReference != "JRN-9" || read.Parts[0].SuspenseReference != "SUS-1" {
		t.Fatalf("cleared part = %+v", read.Parts[0])
	}
	revision, updated = storedOutcomeRevision(t, st, part.Reference)
	consumeOutcome(t, consumer, outcomeEvent(SuspenseClearedAction, "SUS-1",
		outcomeClearedData("SUS-1", "ACC-9", "JRN-9")))
	assertOutcomeUnchanged(t, st, cleared.Reference, part.Reference, revision, updated, "0")
	consumed := fmt.Sprintf(`{"schema_id":"PaymentAllocated","schema_version":1,
		"payment_reference":%q,"account_reference":"ACC-9","allocations":[],
		"unspent_credit":"125.25","journal_reference":"JRN-9"}`, part.Reference)
	consumeOutcome(t, consumer, outcomeEvent(PaymentAllocatedAction, part.Reference, consumed))
	read = readOutcomePayment(t, svc, cleared.Reference)
	if read.Parts[0].State != PaymentPartStateAllocated ||
		read.Parts[0].AccountReference != "ACC-9" ||
		read.Parts[0].UnspentCredit != "125.25" ||
		len(read.Parts[0].Allocations) != 0 ||
		read.Parts[0].SuspenseReference != "SUS-1" {
		t.Fatalf("allocated cleared part = %+v", read.Parts[0])
	}
}

func TestPaymentPartOutcomeSuspenseClearedBeforeHeld(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack := paymentTestService(t, st)
	consumer := NewPaymentOutcomeConsumer(st, pack, clock.NewFixedClock(historyInstant), receiptTestSigner(t, pack), nil)
	cleared := clearedOutcomePart(t, svc, "50.00", "")
	part := cleared.Parts[0]
	consumeOutcome(t, consumer, outcomeEvent(SuspenseClearedAction, "SUS-2",
		outcomeClearedData("SUS-2", "ACC-2", "JRN-2")))
	consumeOutcome(t, consumer, outcomeEvent(PaymentHeldInSuspenseAction, part.Reference,
		outcomeHeldData(part.Reference, "SUS-2")))
	read := readOutcomePayment(t, svc, cleared.Reference)
	if read.Parts[0].State != PaymentPartStateCleared || read.Parts[0].AccountReference != "ACC-2" ||
		read.Parts[0].JournalReference != "JRN-2" || read.Parts[0].SuspenseReference != "SUS-2" {
		t.Fatalf("out-of-order cleared part = %+v", read.Parts[0])
	}
	consumeOutcome(t, consumer, outcomeEvent(PaymentHeldInSuspenseAction, part.Reference,
		outcomeHeldData(part.Reference, "SUS-2")))
	read = readOutcomePayment(t, svc, cleared.Reference)
	if read.Parts[0].State != PaymentPartStateCleared {
		t.Fatalf("repeated held regressed part = %+v", read.Parts[0])
	}
}

func TestPaymentPartOutcomeRefusal(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack := paymentTestService(t, st)
	cleared := clearedOutcomePart(t, svc, "60.00", "")
	part := cleared.Parts[0]
	c := clock.NewFixedClock(historyInstant.Add(time.Minute))
	consumer := NewAnswerConsumer(st, c, PaymentAnswerHandlers(c, pack, receiptTestSigner(t, pack), nil))
	data := fmt.Sprintf(`{"schema_id":"InstructionRefused","schema_version":1,
		"source":%q,"message":%q,"reference":%q,"reason":%q}`,
		Source, ActionPaymentCleared, part.Reference, "fx_rate_missing")
	event := delivery.Event{
		ID: "evt-refused:" + part.Reference, Source: accountingcontract.Source,
		Type:   accountingcontract.EventType(accountingcontract.ActionInstructionRefused),
		Action: accountingcontract.ActionInstructionRefused, Subject: part.Reference, Data: []byte(data),
	}
	for range 2 {
		if err := consumer.Consume(t.Context(), event); err != nil {
			t.Fatalf("consume refusal: %v", err)
		}
	}
	read := readOutcomePayment(t, svc, cleared.Reference)
	if len(read.Parts) != 1 || read.Parts[0].State != PaymentPartStateRefused ||
		read.Parts[0].Reason != "fx_rate_missing" || read.Parts[0].AccountReference != "" ||
		len(read.Parts[0].Allocations) != 0 || read.Parts[0].SuspenseReference != "" {
		t.Fatalf("refused part = %+v", read.Parts)
	}
	revision, updated := storedOutcomeRevision(t, st, part.Reference)
	assertOutcomeRefusalUnchanged(t, st, part.Reference, revision, updated)
}

func assertOutcomeRefusalUnchanged(t *testing.T, st *Store, reference string,
	revision int, updated time.Time,
) {
	t.Helper()
	gotRevision, gotUpdated := storedOutcomeRevision(t, st, reference)
	var state, reason string
	var rows int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT state FROM payments.instruction WHERE message = $1 AND reference = $2),
		(SELECT reason FROM payments.instruction WHERE message = $1 AND reference = $2),
		(SELECT count(*) FROM history_record WHERE target = $3 AND action = $4)`,
		ActionPaymentCleared, reference, instructionTarget(ActionPaymentCleared, reference),
		instructionRefusedAction).Scan(&state, &reason, &rows)
	if err != nil || gotRevision != revision || !gotUpdated.Equal(updated) ||
		state != InstructionStateRefused || reason != "fx_rate_missing" || rows != 1 {
		t.Fatalf("refusal unchanged state=%s reason=%s rows=%d rev=%d/%d updated=%v/%v err=%v",
			state, reason, rows, gotRevision, revision, gotUpdated, updated, err)
	}
}

func TestPaymentPartOutcomeErrorsAndIgnoredEvents(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack := paymentTestService(t, st)
	cleared := clearedOutcomePart(t, svc, "75.00", "")
	part := cleared.Parts[0]
	consumer := NewPaymentOutcomeConsumer(st, pack, clock.NewFixedClock(historyInstant), receiptTestSigner(t, pack), nil)
	for _, test := range []struct {
		event delivery.Event
		want  error
	}{
		{delivery.Event{Source: "other", Action: PaymentAllocatedAction}, domain.ErrMalformedPayload},
		{delivery.Event{Source: accountingcontract.Source, Action: "other"}, domain.ErrMalformedPayload},
		{delivery.Event{Source: accountingcontract.Source, Type: accountingcontract.EventType("other")}, domain.ErrMalformedPayload},
		{outcomeEvent(PaymentAllocatedAction, part.Reference, `{"schema_id":"PaymentAllocated"}`), domain.ErrMalformedPayload},
		{outcomeEvent(PaymentHeldInSuspenseAction, part.Reference, `{"schema_id":"PaymentHeldInSuspense"}`), domain.ErrMalformedPayload},
		{outcomeEvent(SuspenseClearedAction, part.Reference, `{"schema_id":"SuspenseCleared"}`), domain.ErrMalformedPayload},
	} {
		if err := consumer.Consume(t.Context(), test.event); !errors.Is(err, test.want) {
			t.Fatalf("consume %+v error = %v, want %v", test.event, err, test.want)
		}
	}
	for _, event := range []delivery.Event{
		outcomeEvent(PaymentAllocatedAction, "missing-part", outcomeAllocatedData("missing-part", "1.00")),
		outcomeEvent(PaymentHeldInSuspenseAction, "missing-part", outcomeHeldData("missing-part", "SUS-MISSING")),
		outcomeEvent(SuspenseClearedAction, "SUS-UNKNOWN", outcomeClearedData("SUS-UNKNOWN", "ACC-1", "JRN-1")),
	} {
		consumeOutcome(t, consumer, event)
	}
	consumeOutcome(t, consumer, outcomeEvent(PaymentHeldInSuspenseAction, part.Reference,
		outcomeHeldData(part.Reference, "SUS-E")))
	consumeOutcome(t, consumer, outcomeEvent(SuspenseClearedAction, "SUS-E",
		outcomeClearedData("SUS-E", "ACC-E", "JRN-E")))
	err := consumer.Consume(t.Context(), outcomeEvent(SuspenseClearedAction, "SUS-E",
		outcomeClearedData("SUS-E", "ACC-OTHER", "JRN-OTHER")))
	if !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("conflicting suspense clearance error = %v", err)
	}
	if err := NewPaymentOutcomeConsumer(nil, pack, clock.NewFixedClock(historyInstant),
		receiptTestSigner(t, pack), nil).Consume(
		t.Context(), delivery.Event{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable consumer error = %v", err)
	}
	handlers := PaymentAnswerHandlers(nil, pack, nil, nil)
	if err := handlers[ActionPaymentCleared](t.Context(), nil,
		InstructionAnswer{Outcome: InstructionStateRefused, Reference: part.Reference, Reason: "r"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("handler without clock error = %v", err)
	}
	handlers = PaymentAnswerHandlers(clock.NewFixedClock(historyInstant), pack, receiptTestSigner(t, pack), nil)
	if err := handlers[ActionPaymentCleared](t.Context(), nil,
		InstructionAnswer{Outcome: InstructionStateAnswered, Reference: "missing"}); err != nil {
		t.Fatalf("answered handler error = %v", err)
	}
}

func TestPaymentPartViewErrors(t *testing.T) {
	t.Parallel()
	row := storedPayment{
		Reference: "payment-1", Currency: "", FractionalDigits: 2,
		Outcomes: []storedPaymentPartOutcome{{PartNumber: 1, AmountMinor: 1, State: PaymentPartStatePending}},
	}
	if _, err := paymentPartViews(row); err == nil {
		t.Fatal("invalid part currency rendered")
	}
	row.Currency = "example"
	row.Outcomes[0].UnspentCreditMinor = new(int64)
	row.FractionalDigits = -1
	if _, err := paymentPartViews(row); err == nil {
		t.Fatal("invalid part scale rendered")
	}
	row.FractionalDigits = 2
	row.Outcomes[0].Allocations = []storedPaymentPartAllocation{{LineNumber: 1, AmountMinor: 1}}
	row.Outcomes[0].UnspentCreditMinor = nil
	row.Currency = ""
	if _, err := paymentPartViews(row); err == nil {
		t.Fatal("invalid allocation currency rendered")
	}
}

func TestPaymentPartOutcomeStoreErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	_, pack := paymentTestService(t, st)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return updatePartOutcome(ctx, tx,
			storedPaymentPartOutcome{Reference: "missing", Revision: 1},
			storedPaymentPartOutcome{Reference: "missing", Revision: 2})
	})
	if err == nil {
		t.Fatal("missing outcome revision updated")
	}
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return insertPendingPartOutcome(ctx, tx, storedPaymentPartOutcome{
			Reference: "payment-bad-1", PaymentReference: "missing-payment", PartNumber: 1,
			AmountMinor: 1, State: PaymentPartStatePending, Revision: 1, UpdatedAt: historyInstant,
		})
	})
	if err == nil {
		t.Fatal("outcome for missing payment inserted")
	}
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return insertOutcomeAllocations(ctx, tx, storedPaymentPartOutcome{
			Reference: "missing", PaymentReference: "missing", PartNumber: 1,
			Allocations: []storedPaymentPartAllocation{{
				LineNumber: 1, LiabilityReference: "LIAB-1", Component: "TAXLB", AmountMinor: 1,
			}},
		})
	})
	if err == nil {
		t.Fatal("allocation for missing outcome inserted")
	}
	handlers := PaymentAnswerHandlers(clock.NewFixedClock(historyInstant), pack, receiptTestSigner(t, pack), nil)
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return handlers[ActionPaymentCleared](ctx, tx, InstructionAnswer{
			Outcome: InstructionStateRefused, Reference: "missing", Reason: "reason",
		})
	})
	if err != nil {
		t.Fatalf("refusal for unknown part error = %v", err)
	}
}
