package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
)

func refundSettledEvent(reference, eventID string) delivery.Event {
	return delivery.Event{
		ID: eventID, Source: accountingcontract.Source,
		Type:   accountingcontract.EventType(RefundSettledAction),
		Action: RefundSettledAction, Subject: reference,
		Data: []byte(fmt.Sprintf(
			`{"schema_id":"RefundSettled","schema_version":1,"refund_reference":%q,"journal_reference":"JRN-1"}`,
			reference)),
	}
}

func TestPaidRefundAuditPublishesForSampledGreenClaim(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, func(pack *countrypack.Pack) {
		pack.Payments.Risk.AuditSampleRate = "1"
	})
	env.seedEarlierClaim(t, "RFC-OLDER-AUDIT", env.svc.clock.Now().Add(-48*time.Hour))
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)
	if got := env.count(t, `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, RefundAuditSampledType, claim.Reference); got != 0 {
		t.Fatalf("audit sample before payment = %d, want 0", got)
	}
	audit := NewPaidRefundAudit(env.svc.store, env.svc.pack, env.svc.clock)
	if err := audit.Consume(context.Background(), refundSettledEvent(claim.Reference, "settled-1")); err != nil {
		t.Fatalf("consume settlement: %v", err)
	}
	if err := audit.Consume(context.Background(), refundSettledEvent(claim.Reference, "settled-1")); err != nil {
		t.Fatalf("redeliver settlement: %v", err)
	}
	var data []byte
	var eventID string
	err := env.svc.store.QueryRow(context.Background(), `SELECT event_id, data FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, RefundAuditSampledType, claim.Reference).Scan(&eventID, &data)
	if err != nil || eventID != RefundAuditSampledAction+":"+claim.Reference {
		t.Fatalf("audit sample event = %q, %v", eventID, err)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, RefundAuditSampledType, claim.Reference); got != 1 {
		t.Fatalf("audit sample events = %d, want 1", got)
	}
	var payload RefundAuditSampled
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("decode audit sample payload: %v", err)
	}
	if payload.SchemaID != SchemaRefundAuditSampled || payload.SchemaVersion != 1 ||
		payload.RefundReference != claim.Reference || payload.Lane != "green" ||
		payload.PackVersion != env.svc.pack.Edition || payload.Score <= 0 || payload.Score > 100 {
		t.Fatalf("audit sample payload = %+v", payload)
	}
	if err := audit.Consume(context.Background(),
		refundSettledEvent("RFC-MISSING", "settled-missing")); err != nil {
		t.Fatalf("missing claim settlement: %v", err)
	}
	if err := audit.Consume(context.Background(), delivery.Event{Source: "urn:other"}); err == nil {
		t.Fatal("unsupported settlement source succeeded")
	}
}

func TestPaidRefundAuditSkipsUnsampledAndNonGreenClaims(t *testing.T) {
	t.Parallel()
	t.Run("rate zero", func(t *testing.T) {
		t.Parallel()
		env := newRiskClaimEnv(t, func(pack *countrypack.Pack) {
			pack.Payments.Risk.AuditSampleRate = "0"
		})
		env.seedEarlierClaim(t, "RFC-OLDER-ZERO", env.svc.clock.Now().Add(-48*time.Hour))
		claim := env.openClaim(t)
		env.confirmReservation(t, claim)
		audit := NewPaidRefundAudit(env.svc.store, env.svc.pack, env.svc.clock)
		if err := audit.Consume(context.Background(), refundSettledEvent(claim.Reference, "settled-zero")); err != nil {
			t.Fatal(err)
		}
		if got := env.count(t, `SELECT count(*) FROM payments.outbox
			WHERE event_type=$1`, RefundAuditSampledType); got != 0 {
			t.Fatalf("disabled sampling events = %d, want 0", got)
		}
	})
	t.Run("red claim", func(t *testing.T) {
		t.Parallel()
		env := newRiskClaimEnv(t, func(pack *countrypack.Pack) {
			pack.Payments.Risk.AuditSampleRate = "1"
		})
		if _, err := env.svc.Create(context.Background(), payoutOwner(), "req-shared", CreatePayoutAccountRequest{
			TaxpayerReference: "other-taxpayer", AccountIdentifier: payoutTestIdentifier,
			HolderName: payoutTestHolder, StepUpProof: payoutTestCode,
		}); err != nil {
			t.Fatalf("create shared account: %v", err)
		}
		claim := env.openClaim(t)
		env.confirmReservation(t, claim)
		audit := NewPaidRefundAudit(env.svc.store, env.svc.pack, env.svc.clock)
		if err := audit.Consume(context.Background(), refundSettledEvent(claim.Reference, "settled-red")); err != nil {
			t.Fatal(err)
		}
		if got := env.count(t, `SELECT count(*) FROM payments.outbox
			WHERE event_type=$1`, RefundAuditSampledType); got != 0 {
			t.Fatalf("non-green sampling events = %d, want 0", got)
		}
	})
}
