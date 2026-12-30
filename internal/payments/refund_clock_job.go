package payments

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments/delay"
)

const claimCheckpointPrefix = "claim:"

// RefundClock closes open refund clock pauses whose cause has ended and
// reports cumulative delay interest for approved claims.
type RefundClock struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the scheduler and the Payments job history.
func (RefundClock) Name() string { return JobRefundClock }

// RunDaily closes pauses whose pack answer window has ended.
func (j RefundClock) RunDaily(ctx context.Context, _ string) error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil {
		return domain.ErrUnavailable
	}
	worker, err := NewJobWorker(ctx, j.Store, j.Clock)
	if err != nil {
		return err
	}
	now := j.Clock.Now().UTC().Truncate(time.Microsecond)
	run, err := worker.Start(ctx, j.Name(), now)
	if err != nil {
		return err
	}
	return worker.Run(ctx, j.Name(), run.ID, j.advance)
}

func (j RefundClock) advance(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	if after, claims := strings.CutPrefix(run.Checkpoint, claimCheckpointPrefix); claims {
		return j.sendNextInterest(ctx, tx, run, after)
	}
	next, err := j.closeEnded(ctx, tx, run)
	if err != nil || next != "" {
		return next, err
	}
	return j.sendNextInterest(ctx, tx, run, "")
}

func (j RefundClock) sendNextInterest(ctx context.Context, tx pgx.Tx, run JobRun, after string) (string, error) {
	claim, found, err := lockNextInterestClaim(ctx, tx, after)
	if err != nil || !found {
		return "", err
	}
	if err := j.sendInterest(ctx, tx, run, claim); err != nil {
		return "", err
	}
	return claimCheckpointPrefix + claim.Reference, nil
}

func (j RefundClock) sendInterest(ctx context.Context, tx pgx.Tx, run JobRun, claim interestClaim) error {
	noticeDay, err := j.Pack.LocalDay(run.Cutoff)
	if err != nil {
		return err
	}
	sent, err := refundInterestNoticeExists(ctx, tx, claim.Reference, noticeDay)
	if err != nil || sent {
		return err
	}
	summary, err := j.interestSummary(ctx, tx, claim, run.Cutoff)
	if err != nil || len(summary.Late) == 0 {
		return err
	}
	intervals, days := refundInterestIntervals(summary.Late)
	instruction, err := AppendInstruction(ctx, tx, run.Cutoff, InstructionRequest{
		Message:   paymentcontract.RefundInterestAction,
		Reference: claim.Reference + ":" + noticeDay,
		Payload:   refundInterestDuePayload(claim.Reference, intervals),
	})
	if err != nil {
		return err
	}
	return insertRefundInterestNotice(ctx, tx, refundInterestNotice{
		claim: claim.Reference, day: noticeDay, days: days,
		instructionID: instruction.ID, recordedAt: run.Cutoff,
	})
}

func (j RefundClock) interestSummary(ctx context.Context, tx pgx.Tx, claim interestClaim,
	asOf time.Time,
) (delay.Summary, error) {
	pauses, err := loadRefundClockPauses(ctx, tx, claim.Reference)
	if err != nil {
		return delay.Summary{}, err
	}
	policy, ok, err := RefundPolicyFor(j.Pack, claim.TaxType)
	if err != nil {
		return delay.Summary{}, err
	}
	if !ok {
		return delay.Summary{}, domain.ErrUnavailable
	}
	return refundClockSummary(j.Pack, policy, claim.CreatedAt, asOf, pauses)
}

func refundInterestIntervals(late []delay.Interval) ([]paymentcontract.RefundInterestInterval, int) {
	intervals := make([]paymentcontract.RefundInterestInterval, 0, len(late))
	days := 0
	for _, span := range late {
		days += int(span.To.Sub(span.From)/(24*time.Hour)) + 1
		intervals = append(intervals, paymentcontract.RefundInterestInterval{
			From: span.From.Format(time.DateOnly), To: span.To.Format(time.DateOnly),
		})
	}
	return intervals, days
}

func refundInterestDuePayload(reference string,
	intervals []paymentcontract.RefundInterestInterval,
) *paymentcontract.RefundInterestDueV2 {
	due := &paymentcontract.RefundInterestDueV2{
		Refund: paymentcontract.Refund{RefundReference: reference}, Intervals: intervals,
	}
	*due.Marker() = domain.PayloadSchema{SchemaID: paymentcontract.RefundInterestSchema, SchemaVersion: 2}
	return due
}

func (j RefundClock) closeEnded(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	afterID, err := pauseCheckpoint(run.Checkpoint)
	if err != nil {
		return "", err
	}
	row, found, err := lockNextOpenPause(ctx, tx, afterID)
	if err != nil || !found {
		return "", err
	}
	next := strconv.FormatInt(row.ID, 10)
	closing, err := pauseClosingInstant(j.Pack, row.OpenedAt, j.Pack.Payments.Refunds.InformationRequestDays)
	if err != nil {
		return "", err
	}
	if !run.Cutoff.After(closing) {
		return next, nil
	}
	updated, closed, err := closeRefundClockPause(ctx, tx, row.ID, closing)
	if err != nil {
		return "", err
	}
	if !closed {
		return next, nil
	}
	before := RefundClockPause{Reason: row.Reason, OpenedAt: row.OpenedAt}
	jobRun := strconv.FormatInt(run.ID, 10)
	return next, writeRefundClockPauseHistory(ctx, tx, refundClockHistoryChange{
		claim: row.ClaimReference, action: refundClockPauseClosedAction, pause: updated,
		previous: &before, pack: j.Pack.Edition, at: run.Cutoff, jobRun: jobRun,
		correlation: "payments-job-" + jobRun,
	})
}

func pauseCheckpoint(checkpoint string) (int64, error) {
	if checkpoint == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(checkpoint, 10, 64)
	if err != nil || id < 0 {
		return 0, fmt.Errorf("payments refund clock checkpoint %q is invalid", checkpoint)
	}
	return id, nil
}

func pauseClosingInstant(pack *countrypack.Pack, openedAt time.Time, days int) (time.Time, error) {
	if pack == nil || days < 1 {
		return time.Time{}, domain.ErrUnavailable
	}
	openedDay, err := pack.LocalDay(openedAt)
	if err != nil {
		return time.Time{}, err
	}
	date, err := time.Parse(time.DateOnly, openedDay)
	if err != nil {
		return time.Time{}, err
	}
	closingDay := date.AddDate(0, 0, days-1).Format(time.DateOnly)
	_, closingEnd, err := pack.LocalDayBounds(closingDay)
	return closingEnd, err
}
