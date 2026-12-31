package payments

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func insertNoticeAgencyOffset(t *testing.T, env payoutBatchTestEnv, reference string,
	minor int64, applied bool,
) {
	t.Helper()
	ctx := t.Context()
	now := env.clock.Now().UTC().Truncate(time.Microsecond)
	_, err := env.store.Exec(ctx, `INSERT INTO payments.agency_claim
		(reference,agency,taxpayer,amount_outstanding_minor,basis,evidence_sha256,state,
		 maker,pack_version,revision,created_at,updated_at)
		VALUES ($1,'agency-one',$2,$3,'notice basis',$4,'active','maker-one',$5,1,$6,$6)`,
		reference, env.account.TaxpayerReference, minor+minor, strings.Repeat("a", 64),
		env.pack.Edition, now)
	if err != nil {
		t.Fatalf("insert agency claim %s: %v", reference, err)
	}
	var instructionID int64
	err = env.store.QueryRow(ctx, `INSERT INTO payments.instruction
		(source,message,reference,content_sha256,state,sent_at)
		VALUES ($1,$2,$3,$4,'sent',$5) RETURNING id`,
		Source, "refund_agency_offset", reference, strings.Repeat("b", 64), now).
		Scan(&instructionID)
	if err != nil {
		t.Fatalf("insert agency instruction %s: %v", reference, err)
	}
	var appliedAt *time.Time
	if applied {
		appliedAt = &now
	}
	_, err = env.store.Exec(ctx, `INSERT INTO payments.agency_offset
		(refund_reference,agency_claim_reference,instruction_id,amount_minor,applied_at)
		VALUES ($1,$2,$3,$4,$5)`, payoutBatchTestClaimOne, reference, instructionID, minor, appliedAt)
	if err != nil {
		t.Fatalf("insert agency offset %s: %v", reference, err)
	}
}

func seedNoticeSettlementClaim(t *testing.T, env payoutBatchTestEnv) {
	t.Helper()
	seed := defaultPayoutBatchClaim(env)
	seed.AmountMinor = 2000000
	seed.ResidualMinor = 1000000
	seedPayoutBatchQueuedClaim(t, env, seed)
	for index, line := range []struct {
		reference string
		minor     int64
	}{{"LIA-NOTICE-A", 300000}, {"LIA-NOTICE-B", 200000}} {
		_, err := env.store.Exec(t.Context(), `INSERT INTO payments.refund_set_off
			(claim_reference,line_number,liability_reference,amount_minor)
			VALUES ($1,$2,$3,$4)`, seed.Reference, index+1, line.reference, line.minor)
		if err != nil {
			t.Fatalf("insert refund set-off %d: %v", index+1, err)
		}
	}
	insertNoticeAgencyOffset(t, env, "AG-NOTICE-APPLIED", 500000, true)
	insertNoticeAgencyOffset(t, env, "AG-NOTICE-PENDING", 10000, false)
}

func assertRefundSettlementNotice(t *testing.T, env payoutBatchTestEnv) {
	t.Helper()
	var raw []byte
	err := env.store.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`,
		RefundSettledNotifiedType, payoutBatchTestClaimOne).Scan(&raw)
	if err != nil {
		t.Fatalf("read settlement notice: %v", err)
	}
	var notice RefundSettledNotified
	if err := json.Unmarshal(raw, &notice); err != nil {
		t.Fatalf("decode settlement notice: %v", err)
	}
	if notice.SchemaID != SchemaRefundSettledNotified || notice.SchemaVersion != 1 ||
		notice.ClaimReference != payoutBatchTestClaimOne ||
		notice.TaxpayerReference != env.account.TaxpayerReference ||
		notice.RefundReference != payoutBatchTestClaimOne ||
		notice.ApprovedAmount != "20000.00" || notice.Interest != "0.00" ||
		notice.AmountPaid != "10000.00" || len(notice.SetOffs) != 2 ||
		len(notice.AgencyOffsets) != 1 || notice.AgencyOffsets[0].AgencyClaimReference != "AG-NOTICE-APPLIED" {
		t.Fatalf("settlement notice = %+v", notice)
	}
	approved, _ := refundNoticeAmountMinor(notice.ApprovedAmount, env.pack.FractionalDigits)
	paid, _ := refundNoticeAmountMinor(notice.AmountPaid, env.pack.FractionalDigits)
	interest, _ := refundNoticeAmountMinor(notice.Interest, env.pack.FractionalDigits)
	net := approved + interest - paid
	for _, line := range notice.SetOffs {
		minor, err := refundNoticeAmountMinor(line.Amount, env.pack.FractionalDigits)
		if err != nil {
			t.Fatal(err)
		}
		net -= minor
	}
	for _, line := range notice.AgencyOffsets {
		minor, err := refundNoticeAmountMinor(line.Amount, env.pack.FractionalDigits)
		if err != nil {
			t.Fatal(err)
		}
		net -= minor
	}
	if net != 0 {
		t.Fatalf("settlement lines leave %d minor unaccounted", net)
	}
}

func TestRefundSettlementNoticeLinesSumToAmountPaid(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	seedNoticeSettlementClaim(t, env)
	consumer := NewRefundSettlementConsumer(env.store, env.clock)
	event := refundSettledEvent(payoutBatchTestClaimOne, "settled-notice")
	for range 2 {
		if err := consumer.Consume(context.Background(), event); err != nil {
			t.Fatal(err)
		}
	}
	assertRefundSettlementNotice(t, env)
	var notices int
	if err := env.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, RefundSettledNotifiedType,
		payoutBatchTestClaimOne).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("settlement notices = %d, err %v", notices, err)
	}
}
