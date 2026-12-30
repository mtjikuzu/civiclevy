package wiring

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

func TestPaymentsRefundAuditDestinationSubscribesSettlement(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	destination := paymentsRefundAuditDestination(nil, c, pack)
	if destination.ID != paymentsRefundAuditDestinationID ||
		len(destination.Subscriptions) != 1 ||
		destination.Subscriptions[0].Source != accountingcontract.SourceName ||
		destination.Subscriptions[0].EventType != accountingcontract.EventType(paymentsmodule.RefundSettledAction) ||
		destination.EventSender == nil {
		t.Fatalf("payments refund audit destination = %+v", destination)
	}
	if err := destination.EventSender.SendEvent(t.Context(), "", delivery.Event{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable refund audit sender = %v, want unavailable", err)
	}
}

func TestPaymentsRefundAuditEnvelopeAccepted(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"specversion":"1.0","id":"event-1","source":"urn:civiclevy:payments",` +
		`"type":"io.civiclevy.payments.refund_audit_sampled","subject":"RFC-1",` +
		`"time":"2026-12-15T12:00:00Z","sequence":1,` +
		`"data":{"schema_id":"RefundAuditSampled","schema_version":1,"refund_reference":"RFC-1",` +
		`"score":25,"lane":"green","pack_version":"EXAMPLE-1"}}`)
	event, err := decodePaymentEnvelope(raw)
	if err != nil || event.PayloadError != nil ||
		event.Action != paymentsmodule.RefundAuditSampledAction {
		t.Fatalf("refund audit envelope = %+v, %v", event, err)
	}
}
