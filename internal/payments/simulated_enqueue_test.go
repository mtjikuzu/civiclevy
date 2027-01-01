package payments

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func TestSimulatedEnqueueUsesCurrentFamilyAndCanonicalEnvelope(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	ctx := t.Context()
	event := Event{ID: "test-simulated", Subject: "PAY-1", Type: paymentcontract.PaymentClearedType, Time: time.Unix(1, 0), Data: []byte(`{"payment_reference":"PAY-1"}`)}
	if err := EnqueueSimulated(ctx, st, paymentcontract.FamilyRefund, event); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("wrong family: %v", err)
	}
	if err := EnqueueSimulated(ctx, st, paymentcontract.FamilyClearing, event); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(ctx, `UPDATE payments.sender_family SET state='real',switched_at=$1,revision=revision+1 WHERE family=$2`, event.Time, paymentcontract.FamilyClearing); err != nil {
		t.Fatal(err)
	}
	event.ID = "after-takeover"
	if err := EnqueueSimulated(ctx, st, paymentcontract.FamilyClearing, event); err == nil {
		t.Fatal("simulated event after takeover")
	}
	var ok bool
	if err := st.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(event_id='test-simulated'
	AND source=$1 AND envelope->>'source'=source AND envelope->>'id'=event_id
	AND (envelope->>'sequence')::int=sequence AND envelope->'data'=data)
	FROM payments.outbox`, Source).Scan(&ok); err != nil || !ok {
		t.Fatalf("outbox mismatch: %v", err)
	}
}
