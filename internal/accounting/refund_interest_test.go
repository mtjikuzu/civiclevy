package accounting

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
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
	pack, err := countrypack.Default(clock.NewFixedClock(start.AddDate(0, 1, 0)))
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
