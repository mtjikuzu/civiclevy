package wiring

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func refundFlagEvent() delivery.Event {
	return delivery.Event{ID: "flag-ret-1", Source: filing.Source, Type: filing.EventType(filing.ActionRefundClaimFlagged),
		Data: []byte(`{"schema_id":"RefundClaimFlagged","schema_version":1,"return":"RET-1","version":1,"amount":"-150.00"}`)}
}

func TestRefundFlagContract(t *testing.T) {
	t.Parallel()
	valid := refundFlagEvent()
	for _, tc := range []struct {
		from, to string
		want     error
	}{
		{"1", "1", nil},
		{`"schema_version":1`, `"schema_version":2`, domain.ErrUnknownVersion},
		{"-150.00", "150.00", domain.ErrMalformedPayload},
		{"-150.00", "-0.00", domain.ErrMalformedPayload},
		{"RET-1", "", domain.ErrMalformedPayload},
		{"{", "", domain.ErrMalformedPayload},
	} {
		event := valid
		event.Data = []byte(strings.Replace(string(event.Data), tc.from, tc.to, 1))
		got, err := decodeRefundFlag(event, 2)
		if !errors.Is(err, tc.want) || err == nil && got.ReturnReference != "RET-1" {
			t.Errorf("flag %s = %+v, %v", event.Data, got, err)
		}
	}
}

func TestRefundFlagDestinationUsesReturnVersion(t *testing.T) {
	t.Parallel()
	base, _, _, ledger := openAccountingModuleStores(t)
	db, err := OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	destination := refundFlagDestination(db, pack, c, NewLedgerFacts(ledger, pack))
	event := refundFlagEvent()
	for range 2 {
		if err := destination.EventSender.SendEvent(t.Context(), destination.ID, event); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	err = db.QueryRow(t.Context(), `SELECT count(*) FROM payments.refund_verification
		WHERE state='awaiting_credit' AND return_reference='RET-1' AND version=1 AND flagged_amount='-150.00'`).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("waiting verifications = %d, %v", count, err)
	}
}
