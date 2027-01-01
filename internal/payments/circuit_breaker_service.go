package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const circuitBreakerListTarget = "circuit_breakers"

// CircuitBreakerDeps supplies the dependencies for the circuit breaker service.
type CircuitBreakerDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// CircuitBreakerService raises, reads and lifts refund circuit breakers.
type CircuitBreakerService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewCircuitBreakerService builds the refund circuit breaker service.
func NewCircuitBreakerService(deps CircuitBreakerDeps) *CircuitBreakerService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &CircuitBreakerService{store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer}
}

func (s *CircuitBreakerService) ready() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func breakerCommissioner(actor auth.Principal) bool {
	return actor.HasRole(auth.RoleCommissioner)
}

func commissionerRequiredError() error {
	return domain.NewForbidden(domain.ReasonRoleMissing, circuitBreakerRolesPointer, circuitBreakerRoleDetail)
}

func liftOfficerRequiredError() error {
	return domain.NewForbidden(domain.ReasonRoleMissing, circuitBreakerRolesPointer, circuitBreakerLiftRoleDetail)
}

func (s *CircuitBreakerService) requireCommissioner(actor auth.Principal) error {
	if !breakerCommissioner(actor) {
		return commissionerRequiredError()
	}
	return nil
}

func breakerLiftOfficer(actor auth.Principal) bool {
	return breakerCommissioner(actor) || actor.HasRole(auth.Role(RoleRefundApprover))
}

func (s *CircuitBreakerService) requireLiftOfficer(actor auth.Principal) error {
	if !breakerLiftOfficer(actor) {
		return liftOfficerRequiredError()
	}
	return nil
}

// Raise creates one active breaker for a tax type or risk lane.
func (s *CircuitBreakerService) Raise(ctx context.Context, actor auth.Principal,
	req CircuitBreakerRequest,
) (CircuitBreaker, error) {
	if err := s.ready(); err != nil {
		return CircuitBreaker{}, err
	}
	if err := s.requireCommissioner(actor); err != nil {
		return CircuitBreaker{}, err
	}
	breaker, err := validateCircuitBreakerRequest(s.pack, req)
	if err != nil {
		return CircuitBreaker{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	var out CircuitBreaker
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		created, err := insertCircuitBreaker(ctx, tx, breaker, actor.ID, now)
		if err != nil {
			if isUniqueViolation(err, "circuit_breaker_open_scope_idx") {
				return circuitBreakerDuplicate()
			}
			return err
		}
		if err := s.writeHistory(ctx, tx, breakerHistoryChange{
			action: circuitBreakerActionRaised, actor: actor, after: created,
			previousState: "", nextState: created.State,
			fields: []string{"scope", "target", circuitBreakerKindField, "automatic_band", instructionStateField},
		}); err != nil {
			return err
		}
		out = created
		return nil
	})
	return out, err
}

func circuitBreakerDuplicate() error {
	return domain.NewConflict(domain.ReasonBreakerActive, circuitBreakerTargetPointer,
		"An active circuit breaker already covers this scope and target.")
}

// List returns every recorded breaker in raise order.
func (s *CircuitBreakerService) List(ctx context.Context, actor auth.Principal) ([]CircuitBreaker, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	if err := s.requireCommissioner(actor); err != nil {
		return nil, err
	}
	var out []CircuitBreaker
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := listCircuitBreakers(ctx, tx)
		if err != nil {
			return err
		}
		if err := s.writer.RecordRead(ctx, tx, circuitBreakerEvent(ctx, actor,
			circuitBreakerListTarget, "circuit_breakers_listed")); err != nil {
			return err
		}
		out = rows
		return nil
	})
	return out, err
}

// RequestLift asks a second commissioner or refund approver to review lifting the breaker.
func (s *CircuitBreakerService) RequestLift(ctx context.Context, actor auth.Principal,
	reference string,
) (CircuitBreaker, error) {
	if err := s.ready(); err != nil {
		return CircuitBreaker{}, err
	}
	if err := s.requireLiftOfficer(actor); err != nil {
		return CircuitBreaker{}, err
	}
	var out CircuitBreaker
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		before, err := lockCircuitBreaker(ctx, tx, reference)
		if err != nil {
			return err
		}
		requested, err := before.requestLift(actor.ID, s.clock.Now())
		if err != nil {
			return err
		}
		after, err := updateCircuitBreakerLift(ctx, tx, before, requested)
		if err != nil {
			return err
		}
		if err := s.writeHistory(ctx, tx, breakerHistoryChange{
			action: circuitBreakerActionLiftAsk, actor: actor, before: before, after: after,
			previousState: before.State, nextState: after.State,
			fields: []string{instructionStateField, "lift_requested_by", "lift_requested_at", circuitBreakerRevisionField},
		}); err != nil {
			return err
		}
		out = after
		return nil
	})
	return out, err
}

// DecideLift records the second commissioner's or refund approver's decision on a lift request.
func (s *CircuitBreakerService) DecideLift(ctx context.Context, actor auth.Principal,
	reference string, req CircuitBreakerDecisionRequest,
) (CircuitBreaker, error) {
	if err := s.ready(); err != nil {
		return CircuitBreaker{}, err
	}
	if err := s.requireLiftOfficer(actor); err != nil {
		return CircuitBreaker{}, err
	}
	var out CircuitBreaker
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		before, err := lockCircuitBreaker(ctx, tx, reference)
		if err != nil {
			return err
		}
		decided, err := before.decideLift(actor.ID, req.Decision, s.clock.Now())
		if err != nil {
			return err
		}
		after, err := updateCircuitBreakerLift(ctx, tx, before, decided)
		if err != nil {
			return err
		}
		action, fields := liftDecisionRecord(req.Decision)
		if err := s.writeHistory(ctx, tx, breakerHistoryChange{
			action: action, actor: actor, before: before, after: after,
			previousState: before.State, nextState: after.State, fields: fields,
		}); err != nil {
			return err
		}
		out = after
		return nil
	})
	return out, err
}

func liftDecisionRecord(decision string) (string, []string) {
	if decision == CircuitBreakerDecisionApprove {
		return circuitBreakerActionLifted, []string{instructionStateField, "lift_decided_by", "lift_decided_at", circuitBreakerRevisionField}
	}
	return circuitBreakerActionLiftDeny, []string{instructionStateField, "lift_requested_by", "lift_requested_at", circuitBreakerRevisionField}
}

type breakerHistoryChange struct {
	action        string
	actor         auth.Principal
	before        CircuitBreaker
	after         CircuitBreaker
	previousState string
	nextState     string
	fields        []string
}

func (s *CircuitBreakerService) writeHistory(ctx context.Context, tx pgx.Tx,
	change breakerHistoryChange,
) error {
	var before any
	if change.before.Reference != "" {
		before = change.before
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.after.Reference, TargetKind: circuitBreakerTargetKind,
			TargetRevision: change.after.Revision, Action: change.action,
			Actor: change.actor.ID, Office: string(change.actor.Office),
			PreviousState: change.previousState, NextState: change.nextState,
			ChangedFields: change.fields, Purpose: circuitBreakerPurpose,
			BasisReference: s.pack.Edition, Channel: channelForPaymentActor(change.actor),
			CorrelationReference: api.RequestID(ctx),
		},
		Before: before, After: change.after,
	})
}

func circuitBreakerEvent(ctx context.Context, actor auth.Principal, target, reason string) audit.Event {
	return audit.Event{
		Actor: actor.ID, Office: string(actor.Office), Channel: channelForPaymentActor(actor),
		Correlation: api.RequestID(ctx), TargetKind: circuitBreakerTargetKind,
		Target: target, Purpose: circuitBreakerPurpose, Reason: reason,
	}
}

func (s *CircuitBreakerService) refuse(ctx context.Context, actor auth.Principal,
	target string, read bool, cause error,
) error {
	reason, err := refusalReason(cause)
	if err != nil {
		return cause
	}
	event := circuitBreakerEvent(ctx, actor, target, reason)
	writeErr := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if read {
			return s.writer.RecordReadDenied(ctx, tx, event)
		}
		return s.writer.RecordActionFailed(ctx, tx, event)
	})
	if writeErr != nil {
		return cause
	}
	return cause
}

// GuardPayoutBatchClaims refuses a batch preparation or release that includes
// a disputed refund settlement or a system-approved claim still covered by
// an active pause breaker.
func (s *CircuitBreakerService) GuardPayoutBatchClaims(ctx context.Context,
	references []string,
) error {
	if err := s.ready(); err != nil {
		return err
	}
	if len(references) == 0 {
		return nil
	}
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return guardPayoutBatchClaims(ctx, tx, references)
	})
}

type payoutBatchClaim struct {
	reference        string
	taxType          string
	lane             string
	approvedBySystem bool
}

func guardPayoutBatchClaims(ctx context.Context, tx pgx.Tx, references []string) error {
	if err := guardRefundSettlements(ctx, tx, references); err != nil {
		return err
	}
	breakers, err := loadOpenPauseBreakers(ctx, tx)
	if err != nil || len(breakers) == 0 {
		return err
	}
	claims, err := loadPayoutBatchClaims(ctx, tx, references)
	if err != nil {
		return err
	}
	for _, reference := range references {
		claim, ok := claims[reference]
		if !ok {
			return domain.ErrNotFound
		}
		if claim.approvedBySystem && pauseBreakerMatches(breakers, claim.taxType, claim.lane) {
			return breakerActiveError(claim.reference)
		}
	}
	return nil
}

func pauseBreakerMatches(breakers []CircuitBreaker, taxType, lane string) bool {
	for _, breaker := range breakers {
		if breaker.Kind == CircuitBreakerKindPause && breakerApplies(breaker, taxType, lane) {
			return true
		}
	}
	return false
}

func loadPayoutBatchClaims(ctx context.Context, tx pgx.Tx,
	references []string,
) (map[string]payoutBatchClaim, error) {
	rows, err := tx.Query(ctx, `SELECT c.reference,c.tax_type,c.approved_by_system,
		COALESCE(r.lane,'')
		FROM payments.refund_claim c
		LEFT JOIN payments.risk_score r ON r.claim_reference=c.reference
		WHERE c.reference = ANY($1::text[])`, references)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]payoutBatchClaim, len(references))
	for rows.Next() {
		var claim payoutBatchClaim
		if err := rows.Scan(&claim.reference, &claim.taxType, &claim.approvedBySystem, &claim.lane); err != nil {
			return nil, err
		}
		out[claim.reference] = claim
	}
	return out, rows.Err()
}

func loadActiveBreakerEffect(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	taxType, lane string, baseBandMinor int64,
) (breakerEffect, error) {
	breakers, err := loadActiveBreakersForClaim(ctx, tx, taxType, lane)
	if err != nil {
		return breakerEffect{}, err
	}
	return evaluateBreakerEffect(pack, breakers, taxType, lane, baseBandMinor)
}
