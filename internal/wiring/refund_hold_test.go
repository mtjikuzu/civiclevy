package wiring

import (
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

func TestPaymentsReleasesFilingRefundHold(t *testing.T) {
	t.Parallel()
	_, _, filingStore, st := openAccountingModuleStores(t)
	c, pack := wiringPack(t)
	ctx := t.Context()
	if err := accounting.LoadChart(ctx, st, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	finishHandoffImport(t, &Stores{Filing: filingStore, Accounting: st}, pack, c)
	receiver, err := newAccountingReceiver(deliveryModuleStores{accounting: st}, c, pack)
	if err != nil {
		t.Fatal(err)
	}
	input := accountingHandoffRequest(t)
	input.RefundVerifyHold = true
	input.Entries[0].Amount = "-60000.00"
	handoff, err := filing.BuildLiabilityHandoffRequested(input)
	if err != nil {
		t.Fatal(err)
	}
	send := func(source, kind string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		event := delivery.Event{ID: "event-" + kind, Source: source, Type: kind, Data: raw}
		if err := receiver.SendEvent(ctx, "accounting", event); err != nil {
			t.Fatal(err)
		}
	}
	send(filing.Source, filing.EventType(filing.ActionLiabilityHandoffRequested), handoff)
	release, issues, err := payments.BuildMessage([]byte(`{"message":"refund_hold_released","credit_reference":"CR-1"}`), pack.FractionalDigits)
	if err != nil || len(issues) != 0 {
		t.Fatalf("release = %v, %v", issues, err)
	}
	send(payments.Source, release.EventType, release.Payload)
	send(payments.Source, release.EventType, release.Payload)
	if countRows(t, st, `SELECT count(*) FROM accounting.hold WHERE kind='refund_verify' AND state='lifted'`) != 1 {
		t.Fatal("Payments release did not lift the Filing hold")
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='CR-1'
		AND event_type='io.civiclevy.accounting.instruction_applied'
		AND data->>'message'='refund_hold_released' AND data->>'reference'='CR-1'
		AND data->>'subject'='CR-1'`) != 1 {
		t.Fatal("repeat release must publish one instruction_applied")
	}
}
