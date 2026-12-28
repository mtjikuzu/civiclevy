package accounting

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestRefundInterestRequiresPaymentsAndPayable(t *testing.T) {
	t.Parallel()
	handler := RefundInterestHandler()
	service, err := NewService(func(kind string) bool { return kind == refundInterestKind }, handler)
	if err != nil {
		t.Fatal(err)
	}
	in := MovementInstruction{Kind: refundInterestKind, Source: accountingSource}
	if err := service.DispatchMovement(t.Context(), in); !errors.Is(err, ErrSourceNotAuthorised) {
		t.Fatalf("internal interest instruction = %v", err)
	}
	in.Source = paymentcontract.Source
	if err := service.DispatchMovement(t.Context(), in); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("interest without a locked payable = %v", err)
	}
}

func TestRefundInterestCreditsOnlyTheRemainder(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -20000_00))
	refundDebt(t, p, "OTHER-TAX", 8000_00)
	var replies refundReplies
	s := replies.receiver(f.service)
	ctx := t.Context()
	in := reserveForSetOff(t, p, s)
	send := func(id string, days int) error {
		return s.CreditInterest(ctx, p.service, id, p.Clock.Now(),
			&paymentcontract.RefundInterestDue{Refund: in.Refund, DaysOfDelay: days})
	}
	if err := send("invalid", 0); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("zero days = %v", err)
	}
	replies.expectRefusal(t, send("early", 30), "reservation_unknown")
	if _, err := s.Approve(ctx, p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	assertReady(t, replies, "12000.00", 1)
	if err := send("outside-edition", 60); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("delay before the first rate = %v", err)
	}
	if err := send("first", 30); err != nil {
		t.Fatal(err)
	}
	assertInterestPayable(t, p, 12098_63, []int64{98_63})
	requireCredited(t, replies.credited, 1, "98.63", "12098.63", 30)

	// A missing posting rule must roll back the grant and payable together.
	broken := *s.Pack
	broken.Accounting.PostingRules = slices.DeleteFunc(slices.Clone(broken.Accounting.PostingRules), func(rule countrypack.PostingRule) bool {
		return rule.Kind == refundInterestKind
	})
	s.Pack = &broken
	if err := send("longer", 45); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("missing refund interest rule = %v", err)
	}
	assertInterestPayable(t, p, 12098_63, []int64{98_63})
	broken.Accounting.PostingRules = p.Pack.Accounting.PostingRules
	broken.Accounting.Refunds.InterestRates = slices.Clone(p.Pack.Accounting.Refunds.InterestRates)
	zero, err := domain.ParseDecimal("0", 2)
	if err != nil {
		t.Fatal(err)
	}
	broken.Accounting.Refunds.InterestRates[0].Value = zero
	if err := send("reduced", 45); err == nil {
		t.Fatal("lowered the payable without reversing posted interest")
	}
	s.Pack = p.Pack
	if err := send("longer", 45); err != nil {
		t.Fatal(err)
	}
	if err := send("stale", 30); err != nil {
		t.Fatal(err)
	}
	assertInterestPayable(t, p, 12147_95, []int64{98_63, 49_32})
	requireCredited(t, replies.credited, 2, "147.95", "12147.95", 45)
}

func requireCredited(t *testing.T, got []RefundInterestCredited, count int, interest, payable string, days int) {
	t.Helper()
	if len(got) != count {
		t.Fatalf("credited events = %+v, want %d", got, count)
	}
	reply := got[len(got)-1]
	if reply.RefundReference != refundReference || reply.DaysOfDelay != days ||
		reply.InterestCredited != interest || reply.Payable != payable ||
		reply.Schema() != domain.VersionOne("RefundInterestCredited") {
		t.Fatalf("credited event = %+v", reply)
	}
}

func TestRefundInterestCreditsExactAmountAndPublishesPayable(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -12500_00))
	var replies refundReplies
	s := replies.receiver(f.service)
	in := reserveRefundForSetOff(t, p, s, "12500.00")
	if _, err := s.Approve(t.Context(), p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, time.February, 10, 12, 0, 0, 0, time.UTC)
	err := s.CreditInterest(t.Context(), p.service, "credit-exact", at,
		&paymentcontract.RefundInterestDue{Refund: in.Refund, DaysOfDelay: 5})
	if err != nil {
		t.Fatal(err)
	}
	requireCredited(t, replies.credited, 1, "17.12", "12517.12", 5)
	assertPayableInterest(t, p, 12517_12, 17_12, 2, []int64{17_12})
}

func TestRefundInterestBelowFloorCreditsNothing(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -1460_00))
	var replies refundReplies
	s := replies.receiver(f.service)
	s.Pack = interestPack(s.Pack, func(r *countrypack.RefundPolicy) { r.InterestFloor = "1.00" })
	in := reserveRefundForSetOff(t, p, s, "1460.00")
	if _, err := s.Approve(t.Context(), p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, time.February, 10, 12, 0, 0, 0, time.UTC)
	err := s.CreditInterest(t.Context(), p.service, "credit-floor", at,
		&paymentcontract.RefundInterestDue{Refund: in.Refund, DaysOfDelay: 1})
	if err != nil {
		t.Fatal(err)
	}
	requireCredited(t, replies.credited, 1, "0.00", "1460.00", 1)
	assertPayableInterest(t, p, 1460_00, 0, 2, []int64{})
}

func TestRefundInterestStopsAtAnnualCap(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -12500_00))
	var replies refundReplies
	s := replies.receiver(f.service)
	s.Pack = interestPack(s.Pack, func(r *countrypack.RefundPolicy) {
		r.AnnualCap = "100.00"
		r.InterestRates = countrypack.DatedTable[domain.Decimal]{
			{ID: "early", From: "2026-01-01", Until: "2026-01-21", Value: rateDecimal(t, "0.1387")},
			{ID: "late", From: "2026-01-21", Value: rateDecimal(t, "0.10")},
		}
	})
	in := reserveRefundForSetOff(t, p, s, "12500.00")
	if _, err := s.Approve(t.Context(), p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	err := s.CreditInterest(ctx, p.service, "credit-95", time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC),
		&paymentcontract.RefundInterestDue{Refund: in.Refund, DaysOfDelay: 20})
	if err != nil {
		t.Fatal(err)
	}
	requireCredited(t, replies.credited, 1, "95.00", "12595.00", 20)
	err = s.CreditInterest(ctx, p.service, "credit-cap", time.Date(2026, 1, 25, 12, 0, 0, 0, time.UTC),
		&paymentcontract.RefundInterestDue{Refund: in.Refund, DaysOfDelay: 25})
	if err != nil {
		t.Fatal(err)
	}
	requireCredited(t, replies.credited, 2, "100.00", "12600.00", 25)
	assertPayableInterest(t, p, 12600_00, 100_00, 3, []int64{95_00, 5_00})
}

func interestPack(pack *countrypack.Pack, mutate func(*countrypack.RefundPolicy)) *countrypack.Pack {
	copied := *pack
	copied.Accounting.Refunds.InterestRates = slices.Clone(pack.Accounting.Refunds.InterestRates)
	mutate(&copied.Accounting.Refunds)
	return &copied
}

func rateDecimal(t *testing.T, value string) domain.Decimal {
	t.Helper()
	d, err := domain.ParseDecimal(value, 9)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func assertPayableInterest(t *testing.T, p assessmentFixture, amount, interest int64, revision int, credits []int64) {
	t.Helper()
	var gotAmount, gotInterest int64
	var gotRevision, delay int
	var gotCredits []int64
	err := p.store.QueryRow(t.Context(), `SELECT f.amount_minor,f.interest_minor,f.revision,f.delay_days,
		coalesce((SELECT array_agg(b.granted_minor ORDER BY c.id) FROM credit c
			JOIN credit_balance b ON b.credit_id=c.id
			WHERE c.origin='refund_interest' AND c.origin_reference=f.refund_reference), ARRAY[]::bigint[])
		FROM refund_payable f WHERE f.refund_reference=$1 AND f.state='raised'`, refundReference).
		Scan(&gotAmount, &gotInterest, &gotRevision, &delay, &gotCredits)
	if err != nil || gotAmount != amount || gotInterest != interest || gotRevision != revision ||
		!slices.Equal(gotCredits, credits) {
		t.Fatalf("payable=%d interest=%d revision=%d delay=%d credits=%v, %v",
			gotAmount, gotInterest, gotRevision, delay, gotCredits, err)
	}
}

func TestRefundInterestPostingCreditRefusesInvalidInputs(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	basis := chargeMoney(t, pack, 1250_00)
	due := chargeMoney(t, pack, 17_12)
	valid := ChargeRequest{CoversFrom: "2026-02-06", CoversTo: "2026-02-10", Basis: basis, Due: due}
	for _, tc := range []struct {
		name    string
		mutate  func(*countrypack.Pack)
		posted  int64
		request ChargeRequest
	}{
		{"missing dates", nil, 0, ChargeRequest{Basis: basis, Due: due}},
		{"lowered due", nil, 20_00, valid},
		{"invalid floor", func(p *countrypack.Pack) { p.Accounting.Refunds.InterestFloor = "invalid" }, 0, valid},
		{"invalid annual cap", func(p *countrypack.Pack) { p.Accounting.Refunds.AnnualCap = "invalid" }, 0, valid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			copied := *pack
			if tc.mutate != nil {
				tc.mutate(&copied)
			}
			posting := refundInterestPosting{poster: journalPoster{pack: &copied}, posted: tc.posted}
			if _, err := posting.credit(t.Context(), tc.request); err == nil {
				t.Fatal("invalid credit input was accepted")
			}
		})
	}
}

func TestRefundInterestPublishFailureRollsBackPayable(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -12500_00))
	var replies refundReplies
	s := replies.receiver(f.service)
	s.PublishInterest = func(context.Context, pgx.Tx, string, time.Time, RefundInterestCredited) error {
		return domain.ErrUnavailable
	}
	in := reserveRefundForSetOff(t, p, s, "12500.00")
	if _, err := s.Approve(t.Context(), p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, time.February, 10, 12, 0, 0, 0, time.UTC)
	err := s.CreditInterest(t.Context(), p.service, "credit-publish-fail", at,
		&paymentcontract.RefundInterestDue{Refund: in.Refund, DaysOfDelay: 5})
	if !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("publish failure = %v", err)
	}
	assertPayableInterest(t, p, 12500_00, 0, 1, []int64{})
}

func assertInterestPayable(t *testing.T, p assessmentFixture, want int64, amounts []int64) {
	t.Helper()
	var payable, control int64
	var credits []int64
	var changes int
	err := p.store.QueryRow(t.Context(), `SELECT f.amount_minor,
		(SELECT sum(amount_minor) FROM ledger_line WHERE ledger_account='2300' AND side='credit'),
		(SELECT array_agg(b.spent_minor ORDER BY c.id) FROM credit c
			LEFT JOIN credit_balance b ON b.credit_id=c.id AND b.available_minor=0
			WHERE c.origin='refund_interest' AND c.origin_reference=f.refund_reference),
		(SELECT count(*) FROM ledger_entry e JOIN ledger_journal j ON j.id=e.journal_id
			JOIN ledger_line d ON d.entry_id=e.id AND d.ledger_account='5120' AND d.side='debit'
			JOIN ledger_line l ON l.entry_id=e.id AND l.ledger_account='2100' AND l.side='credit'
			JOIN outbox o ON o.data->>'journal_reference'=j.journal_reference
			WHERE e.kind='refund_interest' AND l.account_id=f.account_id AND d.amount_minor=l.amount_minor
			AND o.event_type='io.civiclevy.accounting.account_balance_changed')
		FROM refund_payable f WHERE f.refund_reference=$1 AND f.state='raised'`, refundReference).
		Scan(&payable, &control, &credits, &changes)
	if err != nil || payable != want || control != want || !slices.Equal(credits, amounts) || changes != len(amounts) {
		t.Fatalf("payable=%d control=%d credits=%v balance changes=%d, %v", payable, control, credits, changes, err)
	}
}

func TestRefundInterestSplitsEligibleDaysAtRateChange(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(start.AddDate(0, 1, 0)))
	if err != nil {
		t.Fatal(err)
	}
	pack.Accounting.Interest.DayCount = "act_360"
	early := pack.Accounting.Refunds.InterestRates[0]
	early.Until = "2026-01-16"
	late := pack.Accounting.Interest.Rates[0]
	late.From = early.Until
	pack.Accounting.Refunds.InterestRates = countrypack.DatedTable[domain.Decimal]{late, early}
	post := refundInterestPosting{poster: journalPoster{pack: pack}, from: &start, principal: 12000_00, days: 30}
	result, err := post.calculate()
	// Fifteen days at 10% and fifteen at 12%, with no late-payment grace.
	if err != nil || result.Due.String() != "110.00" || result.CoversTo != "2026-01-30" {
		t.Fatalf("interest across rate change = %+v, %v", result, err)
	}
}
