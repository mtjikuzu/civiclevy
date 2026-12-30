package payments

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments/delay"
)

func TestRefundInterestIntervalsShapeAndDays(t *testing.T) {
	t.Parallel()
	date := func(day int) time.Time {
		return time.Date(2026, time.April, day, 0, 0, 0, 0, time.UTC)
	}
	interval := func(from, to string) paymentcontract.RefundInterestInterval {
		return paymentcontract.RefundInterestInterval{From: from, To: to}
	}
	for _, tc := range []struct {
		name string
		late []delay.Interval
		want []paymentcontract.RefundInterestInterval
		days int
	}{
		{"none", nil, []paymentcontract.RefundInterestInterval{}, 0},
		{"single day", []delay.Interval{{From: date(11), To: date(11)}},
			[]paymentcontract.RefundInterestInterval{interval(interestDayFirst, interestDayFirst)}, 1},
		{"merged run", []delay.Interval{{From: date(11), To: date(15)}},
			[]paymentcontract.RefundInterestInterval{interval(interestDayFirst, interestDayThird)}, 5},
		{"two runs", []delay.Interval{
			{From: date(11), To: date(12)},
			{From: date(15), To: date(17)},
		}, []paymentcontract.RefundInterestInterval{
			interval(interestDayFirst, interestDaySecond),
			interval(interestDayThird, interestDayLast),
		}, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, days := refundInterestIntervals(tc.late)
			if !slices.Equal(got, tc.want) || days != tc.days {
				t.Fatalf("intervals = %v, days = %d; want %v, %d", got, days, tc.want, tc.days)
			}
		})
	}
}

func TestRefundInterestDuePayloadIsVersionTwo(t *testing.T) {
	t.Parallel()
	intervals := []paymentcontract.RefundInterestInterval{
		{From: interestDayFirst, To: interestDayThird},
	}
	due := refundInterestDuePayload("RFC-1", intervals)
	if due.Subject() != "RFC-1" || !paymentcontract.Valid(due) ||
		*due.Marker() != (domain.PayloadSchema{SchemaID: paymentcontract.RefundInterestSchema, SchemaVersion: 2}) {
		t.Fatalf("payload = %+v, marker = %+v", due, due.Marker())
	}
	raw, err := json.Marshal(due)
	if err != nil {
		t.Fatal(err)
	}
	read, err := paymentcontract.Read(paymentcontract.RefundInterestAction, raw)
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := read.(*paymentcontract.RefundInterestDueV2)
	if !ok || stored.SchemaVersion != 2 || !slices.Equal(stored.Intervals, intervals) {
		t.Fatalf("read = %T %+v", read, read)
	}
}
