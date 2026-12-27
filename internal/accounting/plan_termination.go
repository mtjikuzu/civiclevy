package accounting

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	planTerminated          = "plan_terminated"
	planStateUnwound        = "unwound"
	planCapitalReversalKind = "plan_capital_reversal"
	planInterestReversal    = "plan_interest_reversal"
	planUnknown             = "plan_unknown"
	planNotActive           = "plan_not_active"
	// The accelerated liability is not an instalment, so statutory charges run on it.
	planAccelerationOrigin = "plan_acceleration"
)

// Receive applies one of the plan instructions that Payments sends.
func (s PlanActivations) Receive(ctx context.Context, service *Service, eventID string, in paymentcontract.Instruction) error {
	switch msg := in.(type) {
	case *paymentcontract.PlanActivated:
		return s.Activate(ctx, service, eventID, msg)
	case *paymentcontract.PlanTerminated:
		return s.Terminate(ctx, service, eventID, msg)
	}
	return domain.ErrMalformedPayload
}

// Terminate unwinds a plan that Payments has decided to end. In one journal it
// reverses what is unpaid of every instalment, raises one liability for the
// unpaid capital and adds the termination penalty, then lifts the plan hold,
// marks the plan unwound and publishes plan_unwound. A refusal commits with
// its reply and posts nothing.
func (s PlanActivations) Terminate(ctx context.Context, service *Service, eventID string, in *paymentcontract.PlanTerminated) error {
	if eventID == "" || in == nil || !paymentcontract.Valid(in) {
		return domain.ErrMalformedPayload
	}
	return s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.unwind(ctx, tx, service, eventID, in)
	})
}

func (s PlanActivations) unwind(ctx context.Context, tx pgx.Tx, service *Service, eventID string, in *paymentcontract.PlanTerminated) error {
	at := s.Clock.Now().UTC().Truncate(time.Microsecond)
	key := instructionKey{paymentcontract.Source, planTerminated, in.PlanReference}
	var penalty int64
	reason := ""
	if in.Penalty != nil {
		var err error
		if _, penalty, err = domain.ParseMoneyInput(*in.Penalty, s.Pack.FractionalDigits); err != nil {
			reason = handoffRefusalAmountScaleInvalid
		}
	}
	var admitted planUnwinding
	if reason == "" {
		var err error
		if admitted, reason, err = s.admitUnwind(ctx, tx, key); err != nil {
			return err
		}
	}
	if reason != "" {
		return key.refuse(ctx, tx, eventID, reason, planMarkerKind, at, s.PublishRefusal)
	}
	admitted.poster = journalPoster{service, s.Pack, clock.NewFixedClock(at)}
	admitted.tx, admitted.eventID, admitted.reference, admitted.penalty = tx, eventID, in.PlanReference, penalty
	err := service.DispatchMovement(ctx, MovementInstruction{Kind: planCapitalReversalKind, Source: paymentcontract.Source, unwind: &admitted})
	if err == nil {
		err = s.finish(ctx, tx, admitted, key, at)
	}
	if err != nil {
		return err
	}
	return s.PublishUnwound(ctx, tx, eventID, at, PlanJournal{PaymentReply: PaymentReply{domain.VersionOne("PlanUnwound")},
		PlanReference: in.PlanReference, JournalReference: admitted.journal.Reference,
		AcceleratedAmount: admitted.money(admitted.capital).String()})
}

// admitUnwind decides whether the plan can be unwound now. It takes the
// account lock before it reads what is unpaid, so a payment cannot slip in
// afterwards. A plan with nothing unpaid has nothing to accelerate, which is
// no longer an active plan.
func (s PlanActivations) admitUnwind(ctx context.Context, tx pgx.Tx, key instructionKey) (planUnwinding, string, error) {
	if _, err := key.lookup(ctx, tx); err != nil { // Serialises two terminations of one plan.
		return planUnwinding{}, "", err
	}
	// Row locks follow the order of the tables, so the account is locked before the marker, as activation does.
	var admitted planUnwinding
	var state string
	err := tx.QueryRow(ctx, `SELECT a.id,a.taxpayer_reference,a.tax_type,a.account_reference,m.state
		FROM taxpayer_account a JOIN plan_marker m ON m.account_id=a.id WHERE m.plan_reference=$1
		FOR NO KEY UPDATE OF a FOR UPDATE OF m`, key.reference).
		Scan(&admitted.account.id, &admitted.account.taxpayer, &admitted.account.taxType, &admitted.account.accountReference, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return planUnwinding{}, planUnknown, nil
	}
	if err != nil {
		return planUnwinding{}, "", err
	}
	if state != planStateActive {
		return planUnwinding{}, planNotActive, nil
	}
	if open, err := openJournalRequest(ctx, tx, admitted.account.taxpayer, 0); err != nil || open != "" {
		return planUnwinding{}, string(domain.ReasonJournalLockActive), err
	}
	if admitted.instalments, err = unpaidInstalments(ctx, tx, admitted.account.id, key.reference); err != nil {
		return planUnwinding{}, "", err
	}
	for _, item := range admitted.instalments {
		admitted.capital += item.capital
	}
	if admitted.capital == 0 {
		return planUnwinding{}, planNotActive, nil
	}
	return admitted, "", nil
}

// finish records the applied instruction, lifts the plan hold and moves the
// marker to unwound.
func (s PlanActivations) finish(ctx context.Context, tx pgx.Tx, done planUnwinding, key instructionKey, at time.Time) error {
	digest, _ := json.Marshal([2]any{done.reference, done.penalty}) // A string and an integer always encode.
	for _, step := range []func() error{
		func() error {
			return key.recordApplied(ctx, tx, fmt.Sprintf("%x", sha256.Sum256(digest)), done.journal.ID, at)
		},
		func() error { return s.liftHold(ctx, tx, done, at) },
		func() error { return s.markUnwound(ctx, tx, done, at) },
	} {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

func (s PlanActivations) liftHold(ctx context.Context, tx pgx.Tx, done planUnwinding, at time.Time) error {
	hold, err := findHold(ctx, tx, s.Pack, paymentcontract.Source, done.reference)
	if err == nil && hold.State != holdStateLifted {
		_, err = hold.lift(ctx, tx, s.Pack, at, paymentcontract.Source, done.eventID, at)
	}
	return err
}

func (s PlanActivations) markUnwound(ctx context.Context, tx pgx.Tx, done planUnwinding, at time.Time) error {
	var revision int
	err := tx.QueryRow(ctx, `UPDATE plan_marker SET state=$2, revision=revision+1
		WHERE plan_reference=$1 AND state=$3 RETURNING revision`, done.reference, planStateUnwound, planStateActive).Scan(&revision)
	if err == nil {
		err = audit.NewWriter(clock.NewFixedClock(at)).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
			Target: done.reference, TargetKind: planMarkerKind, TargetRevision: revision, PreviousRevision: revision - 1,
			PreviousState: planStateActive, NextState: planStateUnwound, Action: planTerminated, Actor: paymentcontract.Source,
			Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess, CorrelationReference: done.eventID,
			BasisReference: done.journal.Reference,
		})
	}
	return err
}

// unpaidInstalment is what an instalment liability still owes.
type unpaidInstalment struct {
	id                int64
	capital, interest int64
}

// unpaidInstalments lists, in instalment order, every instalment of the plan
// that still owes capital or interest.
func unpaidInstalments(ctx context.Context, tx pgx.Tx, accountID int64, plan string) ([]unpaidInstalment, error) {
	rows, err := tx.Query(ctx, `SELECT l.id,
			coalesce(sum(b.debit_minor-b.credit_minor) FILTER (WHERE b.component=$3),0),
			coalesce(sum(b.debit_minor-b.credit_minor) FILTER (WHERE b.component=$4),0)
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		WHERE l.account_id=$1 AND l.origin='plan' AND l.origin_reference=$2 AND b.debit_minor>b.credit_minor
		GROUP BY l.id ORDER BY l.id`, accountID, plan, planCapitalComponent, planInterestComponent)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (unpaidInstalment, error) {
		var item unpaidInstalment
		return item, row.Scan(&item.id, &item.capital, &item.interest)
	})
}

// planUnwinding is one termination's single journal. Each instalment's
// unpaid capital moves to one liability raised on the termination day, and its
// unpaid interest leaves both the receivable and the deferred account.
type planUnwinding struct {
	poster      journalPoster
	tx          pgx.Tx
	eventID     string
	reference   string
	account     planAccount
	instalments []unpaidInstalment
	penalty     int64
	capital     int64
	journal     postedJournal
}

func (p *planUnwinding) post(ctx context.Context) error {
	day, err := p.poster.pack.LocalDay(p.poster.clock.Now())
	if err != nil {
		return err
	}
	accelerated := postingTarget{AccountID: p.account.id}
	if _, err = createOneOffLiability(ctx, p.tx, &accelerated, planAccelerationOrigin, p.reference, day); err != nil {
		return err
	}
	p.journal, err = p.poster.postJournal(ctx, p.tx, journalRequest{Actor: paymentcontract.Source, Correlation: p.eventID,
		Entries: p.entries(day, accelerated), NewLiabilities: []initialDueDate{{liabilityID: accelerated.LiabilityID, dueOn: day,
			statutoryDueOn: day, cause: planTerminated}}})
	return err
}

// entries are the capital reversal, which leads the journal, the interest
// reversal when interest is unpaid and the termination penalty when stated.
func (p *planUnwinding) entries(day string, accelerated postingTarget) []postingEntry {
	// Unpaid capital becomes tax owed on the accelerated liability.
	capital := p.parts(func(i unpaidInstalment) int64 { return i.capital }, planCapitalComponent,
		func(part *postingPart, i unpaidInstalment) {
			part.DebitComponent = planTaxComponent
			part.Debit, part.Credit = accelerated, postingTarget{AccountID: p.account.id, LiabilityID: i.id}
		})
	entries := []postingEntry{p.entry(planCapitalReversalKind, paymentcontract.Source, day, capital)}
	interest := p.parts(func(i unpaidInstalment) int64 { return i.interest }, planInterestComponent,
		func(part *postingPart, i unpaidInstalment) {
			part.Credit = postingTarget{AccountID: p.account.id, LiabilityID: i.id}
		})
	if len(interest) > 0 {
		entries = append(entries, p.entry(planInterestReversal, paymentcontract.Source, day, interest))
	}
	if p.penalty > 0 {
		penalty := p.entry(penaltyKind, accountingSource, day, []postingPart{{Amount: p.money(p.penalty),
			TaxType: p.account.taxType, Component: planPenaltyComponent, Debit: accelerated}})
		penalty.BusinessReference += "/termination-penalty"
		penalty.Reason = planTerminated
		entries = append(entries, penalty)
	}
	return entries
}

func (p *planUnwinding) entry(kind, source, day string, parts []postingPart) postingEntry {
	return postingEntry{MovementInstruction: MovementInstruction{Kind: kind, Source: source},
		BusinessReference: p.reference, EffectiveOn: day, Parts: parts}
}

// money states an amount in the pack's unit, which the pack fixed when it loaded.
func (p *planUnwinding) money(minor int64) domain.Money {
	amount, _ := packMoney(p.poster.pack, minor)
	return amount
}

// parts makes one posting part of the amount each unpaid instalment still owes.
func (p *planUnwinding) parts(owed func(unpaidInstalment) int64, component string, place func(*postingPart, unpaidInstalment)) []postingPart {
	var parts []postingPart
	for _, item := range p.instalments {
		if minor := owed(item); minor != 0 {
			part := postingPart{Amount: p.money(minor), TaxType: p.account.taxType, Component: component}
			place(&part, item)
			parts = append(parts, part)
		}
	}
	return parts
}
