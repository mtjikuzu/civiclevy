package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type reservationLedger struct {
	*refundTestLedger
	lock JournalLock
}

func (l *reservationLedger) JournalLock(context.Context, string) (JournalLock, error) {
	return l.lock, nil
}

func reservationRefusal(ref, reason string) delivery.Event {
	return answerTestEvent(accountingcontract.ActionInstructionRefused, "refusal-"+ref,
		fmt.Sprintf(`{"schema_id":"InstructionRefused","schema_version":1,"source":%q,"message":%q,"reference":%q,"reason":%q}`,
			Source, reservationRequested, ref, reason))
}

func TestRefundAnswersRollBackOnMissingFactsAndIgnoreReplays(t *testing.T) {
	t.Parallel()
	registry := payoutRegistry()
	svc := payoutTestService(t, registry, payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	verifyRefundDestination(t, svc, account.Reference)
	ledger := &reservationLedger{refundTestLedger: refundLedger(svc.pack.Currency)}
	h := NewRefundClaimHandler(svc.store, svc.pack, svc.clock, registry, ledger)
	open := func() RefundClaim {
		t.Helper()
		rec := payoutHTTP(t, h, payoutOwner(), http.MethodPost, refundTestPath, refundTestBody(account.Reference))
		var claim RefundClaim
		if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &claim) != nil {
			t.Fatalf("open = %d %s", rec.Code, rec.Body)
		}
		return claim
	}
	consumer := NewAnswerConsumer(svc.store, svc.clock, RefundAnswerHandlers(ledger, svc.clock, svc.pack, registry, &stubFilingFacts{}))
	first := open()
	locked := reservationRefusal(first.Reference, string(domain.ReasonJournalLockActive))
	if err := consumer.Consume(t.Context(), locked); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unknown taxpayer lock = %v", err)
	}
	ledger.lock = JournalLock{Taxpayer: payoutTestTaxpayer, Held: true, Request: "AR-1"}
	if err := consumer.Consume(t.Context(), locked); err != nil {
		t.Fatal(err)
	}
	read := payoutHTTP(t, h, payoutOwner(), http.MethodGet, "/api/v1/refund-claims/"+first.Reference, "")
	if read.Code != 409 || !strings.Contains(read.Body.String(), ledger.lock.Request) {
		t.Fatalf("read refusal = %d %s", read.Code, read.Body)
	}
	claim := open()
	hold := reservationRefusal(claim.Reference, holdActive)
	if err := consumer.Consume(t.Context(), hold); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing held credit = %v", err)
	}
	ledger.credit.Credits = []ReservableCreditLot{{Held: true, CreditReference: holdRef}}
	if err := consumer.Consume(t.Context(), hold); err != nil {
		t.Fatal(err)
	}
	assertReservationResumed(t, svc, consumer, claim, hold)
}

func assertReservationResumed(t *testing.T, svc *PayoutAccountService, consumer *AnswerConsumer, claim RefundClaim, hold delivery.Event) {
	t.Helper()
	ctx := t.Context()
	appendInstructionInTx(ctx, t, svc.store, svc.clock.Now(), InstructionRequest{
		Message: holdReleased, Reference: holdRef, Payload: buildContractInstruction(t, holdBody),
	})
	if counts := loadInstructionCounts(ctx, t, svc.store); counts.outbox != 3 {
		t.Fatalf("reservation escaped before hold release: %+v", counts)
	}
	consumeAnswer(ctx, t, consumer, "released", accountingcontract.ActionInstructionApplied,
		`{"schema_id":"InstructionApplied","schema_version":1,"message":"refund_hold_released","reference":"CR-2","subject":"CR-2"}`)
	if err := consumer.Consume(ctx, hold); err != nil {
		t.Fatal(err)
	}
	confirm := func(amount string) error {
		event := answerTestEvent(RefundReservedAction, "confirmation", fmt.Sprintf(
			`{"schema_id":"RefundReserved","schema_version":1,"refund_reference":%q,"account_reference":%q,"amount":%q}`,
			claim.Reference, claim.AccountReference, amount))
		event.Subject = claim.Reference
		return consumer.Consume(ctx, event)
	}
	if err := confirm("1.00"); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("mismatched amount = %v", err)
	}
	for range 2 {
		if err := confirm(claim.Amount); err != nil {
			t.Fatal(err)
		}
	}
	entries := instructionHistoryEntries(ctx, t, svc.store, claim.Reference)
	if len(entries) != 7 || entries[1].Action != refundClockPauseOpenedAction || entries[2].NextState != refundVerifying ||
		entries[3].Action != refundClockPauseClosedAction || entries[4].NextState != refundSubmitted ||
		entries[5].NextState != refundReserved || entries[6].NextState != refundApproved {
		t.Fatalf("claim history = %+v", entries)
	}
}

func TestWaitingRefundDoesNotReserveOnRefusedRelease(t *testing.T) {
	t.Parallel()
	registry := payoutRegistry()
	svc := payoutTestService(t, registry, payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	verifyRefundDestination(t, svc, account.Reference)
	ledger := refundLedger(svc.pack.Currency)
	ledger.credit.Free, ledger.credit.Held = "0.00", ledger.credit.Reservable
	ledger.credit.Credits = []ReservableCreditLot{{Held: true, CreditReference: holdRef}}
	h := NewRefundClaimHandler(svc.store, svc.pack, svc.clock, registry, ledger)
	rec := payoutHTTP(t, h, payoutOwner(), http.MethodPost, refundTestPath, refundTestBody(account.Reference))
	if rec.Code != 201 || !strings.Contains(rec.Body.String(), refundVerifying) {
		t.Fatalf("held claim = %d %s", rec.Code, rec.Body)
	}
	ctx := t.Context()
	consumer := NewAnswerConsumer(svc.store, svc.clock, RefundAnswerHandlers(ledger, svc.clock, svc.pack, registry, &stubFilingFacts{}))
	appendInstructionInTx(ctx, t, svc.store, svc.clock.Now(), InstructionRequest{
		Message: holdReleased, Reference: holdRef, Payload: buildContractInstruction(t, holdBody),
	})
	consumeAnswer(ctx, t, consumer, "release-refused", accountingcontract.ActionInstructionRefused,
		`{"schema_id":"InstructionRefused","schema_version":1,"source":"urn:civiclevy:payments","message":"refund_hold_released","reference":"CR-2","reason":"credit_unknown"}`)
	var waiting bool
	err := svc.store.QueryRow(ctx, `SELECT EXISTS(SELECT FROM payments.refund_claim WHERE state='verifying')
		AND NOT EXISTS(SELECT FROM payments.refund_reservation)
		AND NOT EXISTS(SELECT FROM payments.instruction WHERE message=$1)`, reservationRequested).Scan(&waiting)
	if err != nil || !waiting {
		t.Fatalf("waiting after refusal = %t, %v", waiting, err)
	}
}
