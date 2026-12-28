package accounting

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/charge"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const refundInterestKind = "refund_interest"

// CreditInterest accepts the cumulative eligible delay from Payments. The
// event time anchors the dated rates even if delivery is retried later.
func (s RefundReservations) CreditInterest(ctx context.Context, service *Service, eventID string, at time.Time, in *paymentcontract.RefundInterestDue) error {
	if eventID == "" || at.IsZero() || in == nil || in.DaysOfDelay > math.MaxInt32 || !paymentcontract.Valid(in) {
		return domain.ErrMalformedPayload
	}
	return s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		root, err := lockRefund(ctx, tx, in.RefundReference)
		if err != nil {
			return err
		}
		now := s.Clock.Now()
		p := refundInterestPosting{
			poster: journalPoster{service, s.Pack, clock.NewFixedClock(now)},
			tx:     tx, reference: in.RefundReference, office: root.office, eventID: eventID,
			at: at, days: in.DaysOfDelay, publish: s.PublishInterest,
		}
		err = p.lockPayable(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			key := instructionKey{paymentcontract.Source, "refund_interest_due", p.reference}
			return key.refuse(ctx, tx, eventID, "reservation_unknown", refundKind, now, s.PublishRefusal)
		}
		if err != nil || p.days <= p.previousDays {
			return err
		}
		return service.DispatchMovement(ctx, MovementInstruction{Kind: refundInterestKind, Source: paymentcontract.Source, refundInterest: &p})
	})
}

type refundInterestPosting struct {
	poster                       journalPoster
	tx                           pgx.Tx
	publish                      func(context.Context, pgx.Tx, string, time.Time, RefundInterestCredited) error
	reference, office, eventID   string
	taxpayer                     string
	at                           time.Time
	days, previousDays, revision int
	accountID, principal, posted int64
	taxType                      string
	from                         *time.Time
}

// RefundInterestCredited answers an interest instruction with the cumulative
// delay, total interest credited on the refund and the current payable.
type RefundInterestCredited struct {
	PaymentReply
	RefundReference  string `json:"refund_reference"`
	DaysOfDelay      int    `json:"days_of_delay"`
	InterestCredited string `json:"interest_credited"`
	Payable          string `json:"payable"`
}

// RefundInterestHandler credits the taxpayer and immediately moves that same
// grant to the open payable so it cannot fund another refund or allocation.
func RefundInterestHandler() MovementHandler {
	return MovementHandler{Kind: refundInterestKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		if in.refundInterest == nil {
			return domain.ErrMalformedPayload
		}
		return in.refundInterest.apply(ctx)
	}}
}

func (p *refundInterestPosting) apply(ctx context.Context) error {
	pack := p.poster.pack
	if p.from == nil {
		// The first count ends on the instruction day, inclusive. Further
		// counts extend this same interval, preserving earlier rate slices.
		first := countrypack.StatutoryDayPlus(pack, p.at, 1-p.days)
		start, err := time.Parse(time.DateOnly, first)
		if err != nil {
			return err
		}
		p.from = &start
	}
	result, err := p.calculate()
	if err != nil {
		return err
	}
	credited, err := p.credit(ctx, result)
	if err != nil {
		return err
	}
	total := p.posted + credited
	fields := []string{"delay_days"}
	if p.previousDays == 0 {
		fields = append(fields, "interest_from")
	}
	if credited > 0 {
		amount, err := packMoney(pack, credited)
		if err != nil {
			return err
		}
		if err := p.post(ctx, result.CoversTo, amount); err != nil {
			return err
		}
		fields = append(fields, amountMinorKey, "interest_minor")
	}
	if err := p.update(ctx, total); err != nil {
		return err
	}
	reply, err := p.creditedReply(pack, total)
	if err != nil {
		return err
	}
	if err := p.publish(ctx, p.tx, p.eventID, p.poster.clock.Now(), reply); err != nil {
		return err
	}
	return audit.NewWriter(p.poster.clock).WriteLocalHistory(ctx, p.tx, audit.HistoryRecord{
		Target: p.reference, TargetKind: "refund_payable", TargetRevision: p.revision + 1, PreviousRevision: p.revision,
		ChangedFields: fields, Action: "refund_interest_credited",
		Actor: paymentcontract.Source, Office: p.office, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: p.eventID, Metadata: map[string]any{packVersionKey: pack.Edition,
			"days_of_delay": p.days, "interest_from": result.CoversFrom, "interest_minor": total,
			"credited_minor": credited, "principal_minor": p.principal},
	})
}

func (p refundInterestPosting) credit(ctx context.Context, result ChargeRequest) (int64, error) {
	pack := p.poster.pack
	delta, err := result.remainder(pack, p.posted)
	if err != nil {
		return 0, err
	}
	// Extending the same principal at nonnegative rates cannot reduce
	// accrued interest. Never lower a payable without an inverse posting.
	if delta.MinorUnits() < 0 {
		return 0, errors.New("refund interest decreased for a longer delay")
	}
	floor, err := pack.Accounting.Refunds.InterestFloorMinor(pack)
	if err != nil {
		return 0, err
	}
	yearlyCap, err := pack.Accounting.Refunds.AnnualCapMinor(pack)
	if err != nil {
		return 0, err
	}
	var creditedThisYear int64
	if yearlyCap > 0 {
		day, err := time.Parse(time.DateOnly, result.CoversTo)
		if err != nil {
			return 0, err
		}
		creditedThisYear, err = p.creditedThisYear(ctx, day.Year())
		if err != nil {
			return 0, err
		}
	}
	return refundInterestCredit(result.Due.MinorUnits(), p.posted, floor, yearlyCap, creditedThisYear), nil
}

func (p refundInterestPosting) creditedReply(pack *countrypack.Pack, total int64) (RefundInterestCredited, error) {
	credited, err := packMoney(pack, total)
	if err != nil {
		return RefundInterestCredited{}, err
	}
	payable, err := packMoney(pack, p.principal+total)
	if err != nil {
		return RefundInterestCredited{}, err
	}
	return RefundInterestCredited{
		PaymentReply:     PaymentReply{domain.VersionOne("RefundInterestCredited")},
		RefundReference:  p.reference,
		DaysOfDelay:      p.days,
		InterestCredited: credited.String(),
		Payable:          payable.String(),
	}, nil
}

func (p refundInterestPosting) calculate() (ChargeRequest, error) {
	pack := p.poster.pack
	basis, err := packMoney(pack, p.principal)
	if err != nil {
		return ChargeRequest{}, err
	}
	from := p.from.Format(time.DateOnly)
	end := p.from.AddDate(0, 0, p.days)
	to := end.AddDate(0, 0, -1).Format(time.DateOnly)
	if from < pack.ValidFrom || end.Year() > 9999 || to > pack.ValidUntil {
		return ChargeRequest{}, countrypack.ErrMissingPolicy
	}
	period := charge.PrincipalPeriod{From: from, Until: end.Format(time.DateOnly), Unpaid: basis}
	rates := interestRates(pack.Accounting.Refunds.InterestRates)
	due, err := charge.SimpleInterest([]charge.PrincipalPeriod{period}, rates, charge.DayCount(pack.Accounting.Interest.DayCount), pack.Rounding)
	return ChargeRequest{CoversFrom: from, CoversTo: to, Basis: basis, Due: due}, err
}

func (p refundInterestPosting) post(ctx context.Context, day string, amount domain.Money) error {
	target, err := p.grant(ctx, day)
	if err != nil {
		return err
	}
	ref := refundEntryReference("refund_interest_due", fmt.Sprintf("%s/%d", p.reference, p.days))
	credit := postingEntry{
		MovementInstruction: MovementInstruction{Kind: refundInterestKind, Source: paymentcontract.Source},
		BusinessReference:   ref, EffectiveOn: day,
		Parts: []postingPart{{Amount: amount, TaxType: p.taxType, Credit: target}},
	}
	transfer := postingEntry{
		MovementInstruction: MovementInstruction{Kind: refundKind, Source: paymentcontract.Source},
		BusinessReference:   ref, EffectiveOn: day,
		Parts: []postingPart{{Amount: amount, TaxType: p.taxType, Debit: target}},
	}
	_, err = p.poster.postJournal(ctx, p.tx, journalRequest{Actor: paymentcontract.Source,
		Office: p.office, Correlation: p.eventID, Entries: []postingEntry{credit, transfer}})
	return err
}
