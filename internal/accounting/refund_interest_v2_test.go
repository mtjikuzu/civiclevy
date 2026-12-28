package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func datedRefundInterest(in *paymentcontract.RefundAmount, intervals ...paymentcontract.RefundInterestInterval) *paymentcontract.RefundInterestDueV2 {
	due := &paymentcontract.RefundInterestDueV2{Refund: in.Refund, Intervals: intervals}
	due.SchemaID, due.SchemaVersion = "RefundInterestDue", 2
	return due
}

func approvedInterestRefund(t *testing.T, amount int64, configure func(*RefundReservations)) (assessmentFixture, RefundReservations, *refundReplies, *paymentcontract.RefundAmount) {
	t.Helper()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -amount))
	var replies refundReplies
	s := replies.receiver(f.service)
	if configure != nil {
		configure(&s)
	}
	in := reserveRefundForSetOff(t, p, s, packAmount(t, p.Pack, amount))
	if _, err := s.Approve(t.Context(), p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	return p, s, &replies, in
}

func packAmount(t *testing.T, pack *countrypack.Pack, minor int64) string {
	t.Helper()
	amount, err := packMoney(pack, minor)
	if err != nil {
		t.Fatal(err)
	}
	return amount.String()
}

func TestRefundInterestDatedRequiresDeliveryIdentity(t *testing.T) {
	t.Parallel()
	dated := &paymentcontract.RefundInterestDueV2{
		Refund: paymentcontract.Refund{RefundReference: "REF-1"},
		Intervals: []paymentcontract.RefundInterestInterval{
			interestInterval("2026-02-06", "2026-02-10"),
		},
	}
	dated.SchemaID, dated.SchemaVersion = "RefundInterestDue", 2
	at := time.Date(2026, 2, 10, 12, 0, 0, 0, time.UTC)
	var nilV1 *paymentcontract.RefundInterestDue
	var nilV2 *paymentcontract.RefundInterestDueV2
	var s RefundReservations
	for _, tc := range []struct {
		name, eventID string
		at            time.Time
		in            paymentcontract.Instruction
	}{
		{"no event", "", at, dated},
		{"no instant", "event", time.Time{}, dated},
		{"no message", "event", at, nil},
		{"nil version one", "event", at, nilV1},
		{"nil version two", "event", at, nilV2},
		{"wrong instruction", "event", at, &paymentcontract.Refund{RefundReference: "REF-1"}},
	} {
		if err := s.CreditInterest(t.Context(), nil, tc.eventID, tc.at, tc.in); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestRefundInterestDatedNeverTakesBackCreditedInterest(t *testing.T) {
	t.Parallel()
	pack := datedInterestPack(t)
	result := ChargeRequest{
		CoversFrom: "2026-02-06", CoversTo: "2026-02-10",
		Basis: chargeMoney(t, pack, 12500_00), Due: chargeMoney(t, pack, 17_12),
	}
	posting := refundInterestPosting{
		poster: journalPoster{pack: pack}, posted: 20_00,
		intervals: []paymentcontract.RefundInterestInterval{interestInterval("2026-02-06", "2026-02-10")},
	}
	credited, err := posting.credit(context.Background(), result)
	if err != nil || credited != 0 {
		t.Fatalf("credited = %d, err=%v", credited, err)
	}
}

func TestRefundInterestV2CreditsDatedIntervalsAndExtends(t *testing.T) {
	t.Parallel()
	p, s, replies, in := approvedInterestRefund(t, 12500_00, nil)
	ctx := t.Context()
	at := time.Date(2026, time.February, 10, 12, 0, 0, 0, time.UTC)
	err := s.CreditInterest(ctx, p.service, "dated-first", at,
		datedRefundInterest(in, interestInterval("2026-02-06", "2026-02-10")))
	if err != nil {
		t.Fatal(err)
	}
	requireCredited(t, replies.credited, 1, "17.12", "12517.12", 5)
	assertPayableInterest(t, p, 12517_12, 17_12, 2, []int64{17_12})

	err = s.CreditInterest(ctx, p.service, "dated-extend", at,
		datedRefundInterest(in, interestInterval("2026-02-04", "2026-02-10")))
	if err != nil {
		t.Fatal(err)
	}
	requireCredited(t, replies.credited, 2, "23.97", "12523.97", 7)
	assertPayableInterest(t, p, 12523_97, 23_97, 3, []int64{17_12, 6_85})
	var stored []string
	err = p.store.QueryRow(ctx, `SELECT array_agg(from_day::text || '/' || to_day::text ORDER BY revision, position)
		FROM refund_interest_interval WHERE refund_reference=$1`, refundReference).Scan(&stored)
	if err != nil || len(stored) != 2 || stored[0] != "2026-02-06/2026-02-10" || stored[1] != "2026-02-04/2026-02-10" {
		t.Fatalf("stored intervals = %v, %v", stored, err)
	}
}

func TestRefundInterestV2RateChangeAndOverlapRefusal(t *testing.T) {
	t.Parallel()
	p, s, replies, in := approvedInterestRefund(t, 12500_00, func(s *RefundReservations) {
		s.Pack = interestPack(s.Pack, func(r *countrypack.RefundPolicy) {
			r.InterestRates = countrypack.DatedTable[domain.Decimal]{
				{ID: "early", From: "2026-01-01", Until: "2026-02-08", Value: rateDecimal(t, "0.10")},
				{ID: "late", From: "2026-02-08", Value: rateDecimal(t, "0.12")},
			}
		})
	})
	ctx := t.Context()
	at := time.Date(2026, time.February, 10, 12, 0, 0, 0, time.UTC)
	overlap := datedRefundInterest(in,
		interestInterval("2026-02-06", "2026-02-08"), interestInterval("2026-02-08", "2026-02-09"))
	if err := s.CreditInterest(ctx, p.service, "dated-overlap", at, overlap); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("overlapping intervals = %v", err)
	}
	if len(replies.credited) != 0 {
		t.Fatalf("overlap published credited reply: %+v", replies.credited)
	}
	assertPayableInterest(t, p, 12500_00, 0, 1, []int64{})

	valid := datedRefundInterest(in,
		interestInterval("2026-02-06", "2026-02-07"), interestInterval("2026-02-08", "2026-02-09"))
	if err := s.CreditInterest(ctx, p.service, "dated-rate-change", at, valid); err != nil {
		t.Fatal(err)
	}
	requireCredited(t, replies.credited, 1, "15.07", "12515.07", 4)
	assertPayableInterest(t, p, 12515_07, 15_07, 2, []int64{15_07})
}
