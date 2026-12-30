package payments

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	outcomeTestReference     = "payment-outcome-1"
	outcomeTestPayment       = "payment-1"
	outcomeTestSuspense      = "SUS-1"
	outcomeTestAccount       = "ACC-1"
	outcomeTestJournal       = "JRN-1"
	outcomeTestReason        = "fx_rate_missing"
	outcomeAllocatedJSON     = `{"schema_id":"PaymentAllocated","schema_version":1,"payment_reference":"payment-outcome-1","account_reference":"ACC-1","allocations":[{"liability_reference":"LIAB-1","component":"TAXLB","amount":"400.00"}],"unspent_credit":"0.00","journal_reference":"JRN-1"}`
	outcomeHeldJSON          = `{"schema_id":"PaymentHeldInSuspense","schema_version":1,"payment_reference":"payment-outcome-1","suspense_reference":"SUS-1"}`
	outcomeClearedJSON       = `{"schema_id":"SuspenseCleared","schema_version":1,"suspense_reference":"SUS-1","account_reference":"ACC-1","journal_reference":"JRN-1"}`
	outcomeInvalidAmountJSON = `{"schema_id":"PaymentAllocated","schema_version":1,"payment_reference":"payment-outcome-1","account_reference":"ACC-1","allocations":[{"liability_reference":"LIAB-1","component":"TAXLB","amount":"bad"}],"unspent_credit":"0.00","journal_reference":"JRN-1"}`
)

func outcomeTestTime() time.Time {
	return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
}

func pendingOutcomeFixture() storedPaymentPartOutcome {
	return storedPaymentPartOutcome{
		Reference: outcomeTestReference, PaymentReference: outcomeTestPayment,
		PartNumber: 1, AmountMinor: 40000, State: PaymentPartStatePending,
		Revision: 1, UpdatedAt: outcomeTestTime(),
	}
}

func outcomeAllocationFixture() []storedPaymentPartAllocation {
	return []storedPaymentPartAllocation{{
		PartNumber: 1, LineNumber: 1, LiabilityReference: "LIAB-1",
		Component: "TAXLB", AmountMinor: 40000,
	}}
}

func outcomeAllocatedEventFixture() paymentAllocatedEvent {
	return paymentAllocatedEvent{
		PaymentReference: outcomeTestReference, AccountReference: outcomeTestAccount,
		JournalReference: outcomeTestJournal, UnspentCreditMinor: 0,
		Allocations: outcomeAllocationFixture(),
	}
}

type allocatedOutcomeCase struct {
	name      string
	existing  storedPaymentPartOutcome
	event     paymentAllocatedEvent
	wantState string
	changed   bool
	wantErr   bool
}

func TestApplyAllocatedPartOutcome(t *testing.T) {
	t.Parallel()
	at := outcomeTestTime().Add(time.Minute)
	base := pendingOutcomeFixture()
	held := base
	held.State, held.SuspenseReference = PaymentPartStateHeld, outcomeTestSuspense
	event := outcomeAllocatedEventFixture()
	cases := []allocatedOutcomeCase{
		{"pending to allocated", base, event, PaymentPartStateAllocated, true, false},
		{"held to allocated keeps suspense", held, event, PaymentPartStateAllocated, true, false},
		{"duplicate allocated", allocatedOutcomeFixture(base, event), event, PaymentPartStateAllocated, false, false},
		{"allocated conflict", allocatedOutcomeFixture(base, event), mutatedAllocatedEvent(event, "ACC-2"), "", false, true},
		{"allocation line conflict", allocatedOutcomeFixture(base, event), mutatedAllocationEvent(event), "", false, true},
		{"allocated unspent missing", allocatedWithoutUnspent(base, event), event, "", false, true},
		{"refused cannot allocate", refusedOutcomeFixture(base), event, "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertAllocatedOutcomeCase(t, tc, at)
		})
	}
}

func assertAllocatedOutcomeCase(t *testing.T, tc allocatedOutcomeCase, at time.Time) {
	t.Helper()
	got, changed, err := applyAllocatedPartOutcome(tc.existing, tc.event, at)
	if tc.wantErr {
		if !errors.Is(err, domain.ErrMalformedPayload) || changed {
			t.Fatalf("allocated error = %v changed=%t, want malformed", err, changed)
		}
		return
	}
	if err != nil || changed != tc.changed || got.State != tc.wantState {
		t.Fatalf("allocated = %+v changed=%t err=%v; want state %s changed=%t",
			got, changed, err, tc.wantState, tc.changed)
	}
	if tc.changed {
		assertAllocatedOutcome(t, got, tc.existing)
	}
}

func allocatedOutcomeFixture(base storedPaymentPartOutcome, event paymentAllocatedEvent) storedPaymentPartOutcome {
	unspent := event.UnspentCreditMinor
	base.State = PaymentPartStateAllocated
	base.AccountReference = event.AccountReference
	base.JournalReference = event.JournalReference
	base.UnspentCreditMinor = &unspent
	base.Allocations = event.Allocations
	return base
}

func mutatedAllocatedEvent(event paymentAllocatedEvent, account string) paymentAllocatedEvent {
	event.AccountReference = account
	return event
}

func mutatedAllocationEvent(event paymentAllocatedEvent) paymentAllocatedEvent {
	event.Allocations = append([]storedPaymentPartAllocation(nil), event.Allocations...)
	event.Allocations[0].AmountMinor = 1
	return event
}

func allocatedWithoutUnspent(base storedPaymentPartOutcome,
	event paymentAllocatedEvent,
) storedPaymentPartOutcome {
	outcome := allocatedOutcomeFixture(base, event)
	outcome.UnspentCreditMinor = nil
	return outcome
}

func assertAllocatedOutcome(t *testing.T, got, before storedPaymentPartOutcome) {
	t.Helper()
	if got.AccountReference != outcomeTestAccount || got.JournalReference != outcomeTestJournal ||
		got.Revision != before.Revision+1 || len(got.Allocations) != 1 ||
		got.Allocations[0].AmountMinor != 40000 || got.UnspentCreditMinor == nil ||
		*got.UnspentCreditMinor != 0 || got.Reason != "" {
		t.Fatalf("allocated outcome = %+v", got)
	}
	if before.SuspenseReference != "" && got.SuspenseReference != before.SuspenseReference {
		t.Fatalf("allocated suspense = %q, want %q", got.SuspenseReference, before.SuspenseReference)
	}
}

func TestApplyHeldPartOutcome(t *testing.T) {
	t.Parallel()
	at := outcomeTestTime().Add(time.Minute)
	base := pendingOutcomeFixture()
	event := paymentHeldEvent{PaymentReference: outcomeTestReference, SuspenseReference: outcomeTestSuspense}
	clearance := storedSuspenseClearance{
		SuspenseReference: outcomeTestSuspense, AccountReference: outcomeTestAccount,
		JournalReference: outcomeTestJournal,
	}
	held := base
	held.State, held.SuspenseReference = PaymentPartStateHeld, outcomeTestSuspense
	allocated := base
	allocated.State, allocated.AccountReference = PaymentPartStateAllocated, outcomeTestAccount
	allocated.SuspenseReference = outcomeTestSuspense
	cases := []struct {
		name      string
		existing  storedPaymentPartOutcome
		event     paymentHeldEvent
		clearance *storedSuspenseClearance
		wantState string
		changed   bool
		wantErr   bool
	}{
		{"pending to held", base, event, nil, PaymentPartStateHeld, true, false},
		{"duplicate held", held, event, nil, PaymentPartStateHeld, false, false},
		{"held with clearance", base, event, &clearance, PaymentPartStateCleared, true, false},
		{"already held with clearance", held, event, &clearance, PaymentPartStateCleared, true, false},
		{"allocated ignores held", allocated, event, nil, PaymentPartStateAllocated, false, false},
		{"different suspense", held, paymentHeldEvent{PaymentReference: outcomeTestPayment, SuspenseReference: "SUS-2"}, nil, "", false, true},
		{"refused cannot be held", refusedOutcomeFixture(base), event, nil, "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, changed, err := applyHeldPartOutcome(tc.existing, tc.event, tc.clearance, at)
			assertOutcomeChange(t, got, changed, err, tc.wantErr)
			if tc.wantErr {
				return
			}
			if changed != tc.changed || got.State != tc.wantState {
				t.Fatalf("held = %+v changed=%t; want %s changed=%t", got, changed, tc.wantState, tc.changed)
			}
			assertHeldOutcome(t, got, tc.clearance)
		})
	}
}

func assertHeldOutcome(t *testing.T, got storedPaymentPartOutcome,
	clearance *storedSuspenseClearance,
) {
	t.Helper()
	if got.SuspenseReference != outcomeTestSuspense {
		t.Fatalf("held suspense = %q", got.SuspenseReference)
	}
	wantAccount, wantJournal := "", ""
	if got.State == PaymentPartStateCleared && clearance != nil {
		wantAccount, wantJournal = outcomeTestAccount, outcomeTestJournal
	}
	if got.State == PaymentPartStateAllocated {
		return
	}
	if got.AccountReference != wantAccount || got.JournalReference != wantJournal {
		t.Fatalf("held account/journal = %q/%q, want %q/%q",
			got.AccountReference, got.JournalReference, wantAccount, wantJournal)
	}
}

type clearedOutcomeCase struct {
	name     string
	existing storedPaymentPartOutcome
	event    suspenseClearedEvent
	want     string
	changed  bool
	wantErr  bool
}

type refusedOutcomeCase struct {
	name     string
	existing storedPaymentPartOutcome
	reason   string
	want     string
	changed  bool
	wantErr  bool
}

func TestApplyClearedPartOutcome(t *testing.T) {
	t.Parallel()
	at := outcomeTestTime().Add(time.Minute)
	held := pendingOutcomeFixture()
	held.State, held.SuspenseReference = PaymentPartStateHeld, outcomeTestSuspense
	event := suspenseClearedEvent{
		SuspenseReference: outcomeTestSuspense, AccountReference: outcomeTestAccount,
		JournalReference: outcomeTestJournal,
	}
	cleared := held
	cleared.State, cleared.AccountReference, cleared.JournalReference =
		PaymentPartStateCleared, outcomeTestAccount, outcomeTestJournal
	cases := []clearedOutcomeCase{
		{"held to cleared", held, event, PaymentPartStateCleared, true, false},
		{"duplicate cleared", cleared, event, PaymentPartStateCleared, false, false},
		{"cleared conflict", cleared, mutatedClearedEvent(event, "ACC-2"), "", false, true},
		{"allocated same", allocatedClearedFixture(held), event, PaymentPartStateAllocated, false, false},
		{"allocated conflict", allocatedClearedFixture(held), mutatedClearedEvent(event, "ACC-2"), "", false, true},
		{"pending cannot clear", pendingOutcomeFixture(), event, "", false, true},
		{"pending suspense cannot clear", pendingSuspenseFixture(), event, "", false, true},
		{"suspense mismatch", held, mutatedSuspenseCleared(event, "SUS-2"), "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertClearedOutcomeCase(t, tc, at)
		})
	}
}

func assertClearedOutcomeCase(t *testing.T, tc clearedOutcomeCase, at time.Time) {
	t.Helper()
	got, changed, err := applyClearedPartOutcome(tc.existing, tc.event, at)
	assertOutcomeChange(t, got, changed, err, tc.wantErr)
	if tc.wantErr {
		return
	}
	if changed != tc.changed || got.State != tc.want {
		t.Fatalf("cleared = %+v changed=%t; want %s changed=%t", got, changed, tc.want, tc.changed)
	}
	if tc.changed {
		assertClearedOutcomeFields(t, got)
	}
}

func assertClearedOutcomeFields(t *testing.T, got storedPaymentPartOutcome) {
	t.Helper()
	if got.AccountReference != outcomeTestAccount || got.JournalReference != outcomeTestJournal {
		t.Fatalf("cleared account/journal = %q/%q", got.AccountReference, got.JournalReference)
	}
}

func TestApplyRefusedPartOutcome(t *testing.T) {
	t.Parallel()
	at := outcomeTestTime().Add(time.Minute)
	held := pendingOutcomeFixture()
	held.State, held.SuspenseReference = PaymentPartStateHeld, outcomeTestSuspense
	refused := pendingOutcomeFixture()
	refused.State, refused.Reason = PaymentPartStateRefused, outcomeTestReason
	cases := []refusedOutcomeCase{
		{"pending to refused", pendingOutcomeFixture(), outcomeTestReason, PaymentPartStateRefused, true, false},
		{"duplicate refused", refused, outcomeTestReason, PaymentPartStateRefused, false, false},
		{"refused other reason", refused, "other", "", false, true},
		{"held cannot be refused", held, outcomeTestReason, "", false, true},
		{"blank reason", pendingOutcomeFixture(), " ", "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertRefusedOutcomeCase(t, tc, at)
		})
	}
}

func assertRefusedOutcomeCase(t *testing.T, tc refusedOutcomeCase, at time.Time) {
	t.Helper()
	got, changed, err := applyRefusedPartOutcome(tc.existing, tc.reason, at)
	assertOutcomeChange(t, got, changed, err, tc.wantErr)
	if tc.wantErr {
		return
	}
	if changed != tc.changed || got.State != tc.want {
		t.Fatalf("refused = %+v changed=%t; want %s changed=%t", got, changed, tc.want, tc.changed)
	}
	if tc.changed {
		assertRefusedOutcomeFields(t, got)
	}
}

func assertRefusedOutcomeFields(t *testing.T, got storedPaymentPartOutcome) {
	t.Helper()
	if got.Reason != outcomeTestReason || got.AccountReference != "" ||
		got.SuspenseReference != "" || got.Allocations != nil {
		t.Fatalf("refused outcome = %+v", got)
	}
}

func pendingSuspenseFixture() storedPaymentPartOutcome {
	outcome := pendingOutcomeFixture()
	outcome.SuspenseReference = outcomeTestSuspense
	return outcome
}

func mutatedClearedEvent(event suspenseClearedEvent, account string) suspenseClearedEvent {
	event.AccountReference = account
	return event
}

func mutatedSuspenseCleared(event suspenseClearedEvent, suspense string) suspenseClearedEvent {
	event.SuspenseReference = suspense
	return event
}

func allocatedClearedFixture(base storedPaymentPartOutcome) storedPaymentPartOutcome {
	base.State = PaymentPartStateAllocated
	base.SuspenseReference = outcomeTestSuspense
	base.AccountReference, base.JournalReference = outcomeTestAccount, outcomeTestJournal
	return base
}

func refusedOutcomeFixture(base storedPaymentPartOutcome) storedPaymentPartOutcome {
	base.State, base.Reason = PaymentPartStateRefused, outcomeTestReason
	return base
}

func assertOutcomeChange(t *testing.T, got storedPaymentPartOutcome, changed bool, err error, wantErr bool) {
	t.Helper()
	if wantErr {
		if !errors.Is(err, domain.ErrMalformedPayload) || changed {
			t.Fatalf("outcome error = %v changed=%t, want malformed", err, changed)
		}
		return
	}
	if err != nil {
		t.Fatalf("outcome error = %v", err)
	}
	if !changed && !got.UpdatedAt.Equal(outcomeTestTime()) {
		t.Fatalf("unchanged outcome updated_at = %v", got.UpdatedAt)
	}
}

func TestDecodePaymentOutcomeEvents(t *testing.T) {
	t.Parallel()
	t.Run("allocated", func(t *testing.T) {
		t.Parallel()
		event := delivery.Event{Subject: outcomeTestReference, Data: []byte(outcomeAllocatedJSON)}
		got, err := decodePaymentAllocated(event, 2)
		if err != nil || got.PaymentReference != outcomeTestReference ||
			got.AccountReference != outcomeTestAccount || got.JournalReference != outcomeTestJournal ||
			got.UnspentCreditMinor != 0 || len(got.Allocations) != 1 ||
			got.Allocations[0].LineNumber != 1 ||
			got.Allocations[0].LiabilityReference != "LIAB-1" ||
			got.Allocations[0].Component != "TAXLB" ||
			got.Allocations[0].AmountMinor != 40000 {
			t.Fatalf("allocated decode = %+v, %v", got, err)
		}
		assertDecodePaymentOutcomeErrors(t, []outcomeDecodeCase{
			{"bad json", delivery.Event{Subject: outcomeTestReference, Data: []byte(`{`)}, domain.ErrMalformedPayload},
			{"missing schema", eventWithData(`{}`), domain.ErrMalformedPayload},
			{"unknown version", eventWithData(`{"schema_id":"PaymentAllocated","schema_version":2}`), domain.ErrUnknownVersion},
			{"wrong subject", delivery.Event{Subject: "other", Data: []byte(outcomeAllocatedJSON)}, domain.ErrMalformedPayload},
			{"missing allocations", eventWithData(`{"schema_id":"PaymentAllocated","schema_version":1,"payment_reference":"payment-outcome-1","account_reference":"ACC-1","unspent_credit":"0.00","journal_reference":"JRN-1"}`), domain.ErrMalformedPayload},
			{"bad unspent", eventWithData(`{"schema_id":"PaymentAllocated","schema_version":1,"payment_reference":"payment-outcome-1","account_reference":"ACC-1","allocations":[],"unspent_credit":"bad","journal_reference":"JRN-1"}`), domain.ErrMalformedPayload},
			{"bad allocation", eventWithData(outcomeInvalidAmountJSON), domain.ErrMalformedPayload},
			{"incomplete allocation", eventWithData(`{"schema_id":"PaymentAllocated","schema_version":1,"payment_reference":"payment-outcome-1","account_reference":"ACC-1","allocations":[{"liability_reference":" ","component":"TAXLB","amount":"1.00"}],"unspent_credit":"0.00","journal_reference":"JRN-1"}`), domain.ErrMalformedPayload},
		})
	})
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		event := delivery.Event{Subject: outcomeTestReference, Data: []byte(outcomeHeldJSON)}
		got, err := decodePaymentHeld(event)
		if err != nil || got.PaymentReference != outcomeTestReference ||
			got.SuspenseReference != outcomeTestSuspense {
			t.Fatalf("held decode = %+v, %v", got, err)
		}
		assertDecodePaymentHeldErrors(t, event)
	})
	t.Run("suspense cleared", func(t *testing.T) {
		t.Parallel()
		event := delivery.Event{Subject: outcomeTestSuspense, Data: []byte(outcomeClearedJSON)}
		got, err := decodeSuspenseCleared(event)
		if err != nil || got.SuspenseReference != outcomeTestSuspense ||
			got.AccountReference != outcomeTestAccount || got.JournalReference != outcomeTestJournal {
			t.Fatalf("suspense cleared decode = %+v, %v", got, err)
		}
		assertDecodeSuspenseClearedErrors(t, event)
	})
}

type outcomeDecodeCase struct {
	name    string
	event   delivery.Event
	wantErr error
}

func eventWithData(data string) delivery.Event {
	return delivery.Event{Subject: outcomeTestReference, Data: []byte(data)}
}

func assertDecodePaymentOutcomeErrors(t *testing.T, cases []outcomeDecodeCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := decodePaymentAllocated(tc.event, 2); !errors.Is(err, tc.wantErr) {
				t.Fatalf("decode error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func assertDecodePaymentHeldErrors(t *testing.T, valid delivery.Event) {
	t.Helper()
	cases := []outcomeDecodeCase{
		{"bad json", eventWithData(`{`), domain.ErrMalformedPayload},
		{"missing schema", eventWithData(`{}`), domain.ErrMalformedPayload},
		{"wrong subject", mutatedSubject(valid, "other"), domain.ErrMalformedPayload},
		{"missing suspense", eventWithData(`{"schema_id":"PaymentHeldInSuspense","schema_version":1,"payment_reference":"payment-outcome-1"}`), domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := decodePaymentHeld(tc.event); !errors.Is(err, tc.wantErr) {
				t.Fatalf("held decode error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func mutatedSubject(event delivery.Event, subject string) delivery.Event {
	event.Subject = subject
	return event
}

func assertDecodeSuspenseClearedErrors(t *testing.T, valid delivery.Event) {
	t.Helper()
	cases := []outcomeDecodeCase{
		{"bad json", eventWithData(`{`), domain.ErrMalformedPayload},
		{"missing schema", eventWithData(`{}`), domain.ErrMalformedPayload},
		{"wrong subject", mutatedSubject(valid, "other"), domain.ErrMalformedPayload},
		{"missing account", eventWithData(`{"schema_id":"SuspenseCleared","schema_version":1,"suspense_reference":"SUS-1","journal_reference":"JRN-1"}`), domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := decodeSuspenseCleared(tc.event); !errors.Is(err, tc.wantErr) {
				t.Fatalf("suspense cleared decode error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
