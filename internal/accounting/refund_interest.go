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

type refundInterestRequest struct {
	reference string
	days      int
	intervals []paymentcontract.RefundInterestInterval
}

func readRefundInterest(eventID string, at time.Time, in paymentcontract.Instruction) (refundInterestRequest, error) {
	if eventID == "" || at.IsZero() || in == nil {
		return refundInterestRequest{}, domain.ErrMalformedPayload
	}
	switch msg := in.(type) {
	case *paymentcontract.RefundInterestDue:
		if msg == nil || msg.DaysOfDelay > math.MaxInt32 || !paymentcontract.Valid(msg) {
			return refundInterestRequest{}, domain.ErrMalformedPayload
		}
		return refundInterestRequest{reference: msg.RefundReference, days: msg.DaysOfDelay}, nil
	case *paymentcontract.RefundInterestDueV2:
		if msg == nil || !paymentcontract.Valid(msg) {
			return refundInterestRequest{}, domain.ErrMalformedPayload
		}
		ordered, days, _, _, err := refundInterestSpan(msg.Intervals)
		if err != nil {
			return refundInterestRequest{}, err
		}
		return refundInterestRequest{reference: msg.RefundReference, days: days, intervals: ordered}, nil
	default:
		return refundInterestRequest{}, domain.ErrMalformedPayload
	}
}

// CreditInterest accepts the cumulative eligible delay from Payments. Version
// 1 names days of delay; version 2 names dated intervals. The event time
// anchors version 1 rates even if delivery is retried later.
func (s RefundReservations) CreditInterest(ctx context.Context, service *Service, eventID string, at time.Time, in paymentcontract.Instruction) error {
	request, err := readRefundInterest(eventID, at, in)
	if err != nil {
		return err
	}
	return s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		root, err := lockRefund(ctx, tx, request.reference)
		if err != nil {
			return err
		}
		now := s.Clock.Now()
		p := refundInterestPosting{
			poster: journalPoster{service, s.Pack, clock.NewFixedClock(now)},
			tx:     tx, reference: request.reference, office: root.office, eventID: eventID,
			at: at, days: request.days, intervals: request.intervals, publish: s.PublishInterest,
		}
		err = p.lockPayable(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			key := instructionKey{paymentcontract.Source, paymentcontract.RefundInterestAction, p.reference}
			return key.refuse(ctx, tx, eventID, "reservation_unknown", refundKind, now, s.PublishRefusal)
		}
		if err != nil || (len(p.intervals) == 0 && p.days <= p.previousDays) {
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
	intervals                    []paymentcontract.RefundInterestInterval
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
	if err := p.prepare(); err != nil {
		return err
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
	fields, err := p.recordCredit(ctx, result, credited)
	if err != nil {
		return err
	}
	if err := p.update(ctx, total); err != nil {
		return err
	}
	if err := p.recordDatedIntervals(ctx); err != nil {
		return err
	}
	return p.replyAndAudit(ctx, result, total, credited, fields)
}

func (p *refundInterestPosting) prepare() error {
	if len(p.intervals) > 0 {
		ordered, days, first, _, err := refundInterestSpan(p.intervals)
		if err != nil {
			return err
		}
		start, err := time.Parse(time.DateOnly, first)
		if err != nil {
			return err
		}
		p.intervals, p.days, p.from = ordered, days, &start
		return nil
	}
	if p.from != nil {
		return nil
	}
	// The first count ends on the instruction day, inclusive. Further
	// counts extend this same interval, preserving earlier rate slices.
	first := countrypack.StatutoryDayPlus(p.poster.pack, p.at, 1-p.days)
	start, err := time.Parse(time.DateOnly, first)
	if err != nil {
		return err
	}
	p.from = &start
	return nil
}

func (p *refundInterestPosting) recordCredit(ctx context.Context, result ChargeRequest, credited int64) ([]string, error) {
	fields := []string{"delay_days"}
	if p.previousDays == 0 {
		fields = append(fields, "interest_from")
	}
	if credited <= 0 {
		return fields, nil
	}
	amount, err := packMoney(p.poster.pack, credited)
	if err != nil {
		return nil, err
	}
	if err := p.post(ctx, result.CoversTo, amount); err != nil {
		return nil, err
	}
	return append(fields, amountMinorKey, "interest_minor"), nil
}

func (p *refundInterestPosting) recordDatedIntervals(ctx context.Context) error {
	if len(p.intervals) == 0 {
		return nil
	}
	return p.recordIntervals(ctx, p.revision+1)
}

func (p *refundInterestPosting) replyAndAudit(ctx context.Context, result ChargeRequest, total, credited int64, fields []string) error {
	pack := p.poster.pack
	reply, err := p.creditedReply(pack, total)
	if err != nil {
		return err
	}
	if err := p.publish(ctx, p.tx, p.eventID, p.poster.clock.Now(), reply); err != nil {
		return err
	}
	return audit.NewWriter(p.poster.clock).WriteLocalHistory(ctx, p.tx, audit.HistoryRecord{
		Target: p.reference, TargetKind: refundPayableTarget, TargetRevision: p.revision + 1, PreviousRevision: p.revision,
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
	// Extending version 1 at nonnegative rates cannot reduce accrued
	// interest. Dated instructions never take already credited interest back.
	if delta.MinorUnits() < 0 && len(p.intervals) == 0 {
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
		day, _ := time.Parse(time.DateOnly, result.CoversTo)
		creditedThisYear, err = p.creditedThisYear(ctx, day.Year())
		if err != nil {
			return 0, err
		}
	}
	return refundInterestCredit(result.Due.MinorUnits(), p.posted, floor, yearlyCap, creditedThisYear), nil
}

func (p refundInterestPosting) creditedReply(pack *countrypack.Pack, total int64) (RefundInterestCredited, error) {
	credited, creditedErr := packMoney(pack, total)
	payable, payableErr := packMoney(pack, p.principal+total)
	if err := errors.Join(creditedErr, payableErr); err != nil {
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
	if len(p.intervals) > 0 {
		return p.calculateDated()
	}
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

func (p refundInterestPosting) calculateDated() (ChargeRequest, error) {
	pack := p.poster.pack
	basis, err := packMoney(pack, p.principal)
	if err != nil {
		return ChargeRequest{}, err
	}
	ordered, _, first, last, err := refundInterestSpan(p.intervals)
	if err != nil {
		return ChargeRequest{}, err
	}
	due, err := refundInterestAmount(pack, p.principal, ordered)
	return ChargeRequest{CoversFrom: first, CoversTo: last, Basis: basis, Due: due}, err
}

func (p refundInterestPosting) post(ctx context.Context, day string, amount domain.Money) error {
	target, err := p.grant(ctx, day)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%s/%d", p.reference, p.days)
	if len(p.intervals) > 0 {
		key = fmt.Sprintf("%s/%d/%d", p.reference, p.days, p.revision+1)
	}
	ref := refundEntryReference("refund_interest_due", key)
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
