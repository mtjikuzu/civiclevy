package payments

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/delay"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	refundClockPauseOpenedAction = "refund_clock_pause_opened"
	refundClockPauseClosedAction = "refund_clock_pause_closed"
)

// RefundClockPause is one recorded pause on a refund claim's clock.
type RefundClockPause struct {
	Reason   string     `json:"reason"`
	OpenedAt time.Time  `json:"opened_at"`
	ClosedAt *time.Time `json:"closed_at,omitempty"`
}

// OpenRefundClockPause asks to record a pause on a claim. OpenedAt defaults to
// the service clock when zero. A known closing instant closes the pause at
// once; otherwise it stays open until its cause ends.
type OpenRefundClockPause struct {
	ClaimReference string
	Reason         string
	OpenedAt       time.Time
	ClosedAt       *time.Time
}

// RefundClockDeps are the dependencies of the refund clock pause service.
type RefundClockDeps struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// RefundClockService records refund claim clock pauses.
type RefundClockService struct {
	db    *Store
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewRefundClockService builds the refund clock pause service.
func NewRefundClockService(deps RefundClockDeps) *RefundClockService {
	c := deps.Clock
	if c == nil {
		c = clock.RealClock{}
	}
	return &RefundClockService{db: deps.Store, pack: deps.Pack, clock: c}
}

func (s *RefundClockService) ready() error {
	if s == nil || s.db == nil || s.pack == nil || s.clock == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// OpenPause records one pause. A second open pause for the same claim and
// reason returns the existing open pause without adding a row.
func (s *RefundClockService) OpenPause(ctx context.Context, input OpenRefundClockPause) (RefundClockPause, error) {
	if err := s.ready(); err != nil {
		return RefundClockPause{}, err
	}
	pause, err := s.validateOpen(input)
	if err != nil {
		return RefundClockPause{}, err
	}
	var saved savedPause
	err = s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		found, err := refundClaimExists(ctx, tx, pause.claimReference)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		saved, err = saveRefundClockPause(ctx, tx, pause)
		if err != nil {
			return err
		}
		if saved.inserted {
			return writeRefundClockPauseHistory(ctx, tx, refundClockHistoryChange{
				claim: pause.claimReference, action: refundClockPauseOpenedAction,
				pause: saved.pause, pack: s.pack.Edition, at: s.clock.Now().UTC().Truncate(time.Microsecond),
			})
		}
		return nil
	})
	return saved.pause, err
}

type validatedPause struct {
	claimReference string
	reason         string
	openedAt       time.Time
	closedAt       *time.Time
}

func (s *RefundClockService) validateOpen(input OpenRefundClockPause) (validatedPause, error) {
	claim := strings.TrimSpace(input.ClaimReference)
	if claim == "" {
		return validatedPause{}, domain.NewError(domain.CodeInvalid, "refund clock pause requires a claim reference")
	}
	reason := strings.TrimSpace(input.Reason)
	if !s.pack.HasRefundPauseReason(reason) {
		return validatedPause{}, domain.NewError(domain.CodeInvalid, "refund clock pause reason is not configured")
	}
	opened := input.OpenedAt
	if opened.IsZero() {
		opened = s.clock.Now()
	}
	opened = opened.UTC().Truncate(time.Microsecond)
	var closed *time.Time
	if input.ClosedAt != nil {
		value := input.ClosedAt.UTC().Truncate(time.Microsecond)
		if value.Before(opened) {
			return validatedPause{}, domain.NewError(domain.CodeInvalid, "refund clock pause cannot close before it opens")
		}
		closed = &value
	}
	return validatedPause{claimReference: claim, reason: reason, openedAt: opened, closedAt: closed}, nil
}

func refundClaimExists(ctx context.Context, tx pgx.Tx, reference string) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payments.refund_claim WHERE reference=$1)`, reference).Scan(&found)
	return found, err
}

type refundClockHistoryChange struct {
	claim       string
	action      string
	pause       RefundClockPause
	previous    *RefundClockPause
	jobRun      string
	pack        string
	at          time.Time
	correlation string
}

func writeRefundClockPauseHistory(ctx context.Context, tx pgx.Tx, input refundClockHistoryChange) error {
	actor, channel := refundClockActor(ctx)
	fields := []string{"reason", "opened_at"}
	if input.pause.ClosedAt != nil {
		fields = append(fields, "closed_at")
	}
	record := audit.HistoryRecord{
		Target: input.claim, TargetKind: refundClaimKind, Action: input.action,
		Actor: actor, Channel: channel, ChangedFields: fields,
		BasisReference: input.pack, CorrelationReference: input.correlation,
	}
	return WriteHistory(ctx, tx, audit.NewWriter(clock.NewFixedClock(input.at)), HistoryChange{
		Record: record, Before: input.previous, After: input.pause, JobRun: input.jobRun,
	})
}

func refundClockActor(ctx context.Context) (domain.PrincipalID, string) {
	if principal, ok := auth.PrincipalFrom(ctx); ok && principal.ID != "" {
		return principal.ID, channelForPaymentActor(principal)
	}
	return domain.PrincipalID(Source), audit.ChannelService
}

func refundClockSummary(pack *countrypack.Pack, policy RefundPolicy, accepted, asOf time.Time,
	pauses []RefundClockPause,
) (delay.Summary, error) {
	if pack == nil {
		return delay.Summary{}, domain.ErrUnavailable
	}
	converted, err := delayPauses(pack, pauses)
	if err != nil {
		return delay.Summary{}, err
	}
	acceptedDay, asOfDay, err := clockRange(pack, accepted, asOf)
	if err != nil {
		return delay.Summary{}, err
	}
	count := func(start, end time.Time) int { return policy.DaysBetween(pack, start, end) }
	return delay.Compute(delay.Input{
		AcceptedAt: acceptedDay, AsOf: asOfDay, LimitDays: policy.LimitDays,
		Pauses: converted, Count: count,
	}), nil
}

func clockRange(pack *countrypack.Pack, accepted, asOf time.Time) (time.Time, time.Time, error) {
	var days [2]time.Time
	for index, at := range [2]time.Time{accepted, asOf} {
		value, err := statutoryDate(pack, at)
		if err != nil {
			return time.Time{}, time.Time{}, domain.ErrUnavailable
		}
		days[index] = value
	}
	return days[0], days[1], nil
}

func delayPauses(pack *countrypack.Pack, pauses []RefundClockPause) ([]delay.Pause, error) {
	converted := make([]delay.Pause, 0, len(pauses))
	for _, pause := range pauses {
		times := []time.Time{pause.OpenedAt}
		if pause.ClosedAt != nil {
			times = append(times, *pause.ClosedAt)
		}
		days := make([]time.Time, len(times))
		for index, at := range times {
			value, err := statutoryDate(pack, at)
			if err != nil {
				return nil, domain.ErrUnavailable
			}
			days[index] = value
		}
		var closed *time.Time
		if len(days) == 2 {
			closed = &days[1]
		}
		converted = append(converted, delay.Pause{Reason: pause.Reason, OpenedAt: days[0], ClosedAt: closed})
	}
	return converted, nil
}

func statutoryDate(pack *countrypack.Pack, at time.Time) (time.Time, error) {
	value, err := pack.LocalDay(at)
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.DateOnly, value)
}

func loadRefundClockView(ctx context.Context, db store.DBTX, pack *countrypack.Pack,
	claim RefundClaim, asOf time.Time,
) (RefundClaim, error) {
	pauses, err := loadRefundClockPauses(ctx, db, claim.Reference)
	if err != nil {
		return claim, err
	}
	return refundClockView(pack, claim, pauses, asOf)
}

func refundClockView(pack *countrypack.Pack, claim RefundClaim, pauses []RefundClockPause, asOf time.Time) (RefundClaim, error) {
	policy, ok, err := RefundPolicyFor(pack, claim.TaxType)
	if err != nil {
		return claim, err
	}
	if !ok {
		return claim, domain.ErrUnavailable
	}
	summary, err := refundClockSummary(pack, policy, claim.CreatedAt, asOf, pauses)
	if err != nil {
		return claim, err
	}
	claim.DueDay = summary.DueDay.Format(time.DateOnly)
	claim.NetAgeDays = summary.NetAge
	claim.Pauses = pauses
	if claim.Pauses == nil {
		claim.Pauses = []RefundClockPause{}
	}
	return claim, nil
}
