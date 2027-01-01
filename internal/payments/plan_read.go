package payments

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Plan read vocabulary and protected-read audit reasons.
const (
	planInstalmentOpen      = "open"
	planInstalmentSettled   = "settled"
	planInstalmentUnwound   = "unwound"
	planInstalmentScheduled = "scheduled"
	planListedReadReason    = "plans_listed"
	planMandateAction       = "request_plan"
	planMandateDetail       = "No current mandate allows a plan request for this taxpayer."
)

// PlanSummary is one plan in a taxpayer's list with its settlement progress,
// next due day and, for a terminated plan, the accelerated amount.
type PlanSummary struct {
	Plan
	Settled    string `json:"settled"`
	NextDueDay string `json:"next_due_day,omitempty"`
	LastDueDay string `json:"last_due_day,omitempty"`
}

// ListByTaxpayer returns a taxpayer's plans with schedule, settled amount,
// next due day and any accelerated amount for the owner, a current agent with
// request_plan, or Payments staff.
func (s *PlanService) ListByTaxpayer(ctx context.Context, actor auth.Principal,
	requestID, taxpayer string,
) ([]PlanSummary, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	taxpayer = strings.TrimSpace(taxpayer)
	if taxpayer == "" {
		return nil, domain.ErrNotFound
	}
	rows, err := listPlansByTaxpayer(ctx, s.store, taxpayer)
	if err != nil {
		return nil, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	visible, err := s.visiblePlans(ctx, actor, taxpayer, rows, now)
	if err != nil {
		return nil, s.planListRefusal(ctx, actor, requestID, taxpayer, err)
	}
	out := make([]PlanSummary, 0, len(visible))
	for _, row := range visible {
		summary, err := s.planSummaryFor(ctx, row)
		if err != nil {
			return nil, err
		}
		out = append(out, summary)
	}
	if err := s.recordPlanListRead(ctx, actor, requestID, taxpayer); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *PlanService) planListRefusal(ctx context.Context, actor auth.Principal,
	requestID, taxpayer string, cause error,
) error {
	if auditErr := s.recordPlanListDenied(ctx, actor, requestID, taxpayer, cause); auditErr != nil {
		return auditErr
	}
	return cause
}

func (s *PlanService) planSummaryFor(ctx context.Context, row storedPlan) (PlanSummary, error) {
	record, err := loadPlanRecord(ctx, s.store, row)
	if err != nil {
		return PlanSummary{}, err
	}
	view, err := record.view()
	if err != nil {
		return PlanSummary{}, err
	}
	facts, err := s.sim.ledger.PlanInstalments(ctx, row.Reference)
	if err != nil {
		return PlanSummary{}, planLedgerReadError(err)
	}
	return buildPlanSummary(view, facts, s.pack)
}

func (s *PlanService) visiblePlans(ctx context.Context, actor auth.Principal,
	taxpayer string, rows []storedPlan, now time.Time,
) ([]storedPlan, error) {
	officer := hasManagePaymentsRole(actor, s.pack)
	if !officer && !actor.HasRole(auth.RoleApplicant) {
		return nil, domain.ErrNotFound
	}
	scope, err := s.sim.registry.AccountScope(ctx, taxpayer, actor.ID)
	if err != nil {
		return nil, err
	}
	if scope.Owner == "" {
		return nil, domain.ErrNotFound
	}
	if officer || scope.Owner == actor.ID {
		return rows, nil
	}
	return planAgentPlans(rows, scope.Mandates, actor, taxpayer, s.pack, now)
}

func planAgentPlans(rows []storedPlan, mandates []AccountMandate,
	actor auth.Principal, taxpayer string, pack *countrypack.Pack, now time.Time,
) ([]storedPlan, error) {
	day := countrypack.StatutoryDay(pack, now)
	matched := false
	var usable []AccountMandate
	for _, mandate := range mandates {
		if mandate.Client != taxpayer || mandate.RepresentativePrincipal != actor.ID {
			continue
		}
		matched = true
		if coversPlanMandate(mandate, day) {
			usable = append(usable, mandate)
		}
	}
	if !matched {
		return nil, domain.ErrNotFound
	}
	if len(usable) == 0 {
		return nil, domain.NewForbidden(domain.ReasonMandateActionMissing, "/mandate", planMandateDetail)
	}
	out := make([]storedPlan, 0, len(rows))
	for _, row := range rows {
		if slices.ContainsFunc(usable, func(m AccountMandate) bool {
			return len(m.TaxTypes) == 0 || slices.Contains(m.TaxTypes, row.TaxType)
		}) {
			out = append(out, row)
		}
	}
	return out, nil
}

func coversPlanMandate(mandate AccountMandate, day string) bool {
	if mandate.State != mandateStateAccepted || mandate.EndedAt != nil ||
		mandate.ValidFrom == "" || day < mandate.ValidFrom {
		return false
	}
	if mandate.ValidUntil != "" && day >= mandate.ValidUntil {
		return false
	}
	return slices.Contains(mandate.Actions, planMandateAction)
}

func planLedgerReadError(err error) error {
	if errors.Is(err, domain.ErrNotFound) {
		return domain.ErrNotFound
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return domain.ErrUnavailable
}

func buildPlanSummary(plan Plan, facts []PlanInstalmentFact,
	pack *countrypack.Pack,
) (PlanSummary, error) {
	if !planSummaryPackMatches(plan, pack) {
		return PlanSummary{}, domain.ErrUnavailable
	}
	byNumber := planFactsByNumber(facts)
	schedule := make([]PlanInstalment, len(plan.Schedule))
	var settledMinor int64
	nextDue, lastDue := "", ""
	for index, item := range plan.Schedule {
		fact, ok := byNumber[item.Number]
		entry, minor, err := planSummaryInstalment(item, fact, ok, pack)
		if err != nil {
			return PlanSummary{}, err
		}
		settledMinor, err = planSettledTotal(settledMinor, minor)
		if err != nil {
			return PlanSummary{}, err
		}
		if planSummaryHasNextDue(entry) {
			nextDue = planNextDue(nextDue, entry.DueDate)
			lastDue = entry.DueDate
		}
		schedule[index] = entry
	}
	settled, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, settledMinor)
	if err != nil {
		return PlanSummary{}, domain.ErrUnavailable
	}
	plan.Schedule = schedule
	return PlanSummary{Plan: plan, Settled: settled.String(), NextDueDay: nextDue, LastDueDay: lastDue}, nil
}

func planNextDue(current, due string) string {
	if current != "" {
		return current
	}
	return due
}

func planSummaryPackMatches(plan Plan, pack *countrypack.Pack) bool {
	return pack != nil && plan.Currency == pack.Currency && pack.FractionalDigits >= 0
}

func planFactsByNumber(facts []PlanInstalmentFact) map[int]PlanInstalmentFact {
	byNumber := make(map[int]PlanInstalmentFact, len(facts))
	for _, fact := range facts {
		if fact.Number > 0 {
			byNumber[fact.Number] = fact
		}
	}
	return byNumber
}

func planSummaryInstalment(item PlanInstalment, fact PlanInstalmentFact,
	hasFact bool, pack *countrypack.Pack,
) (PlanInstalment, int64, error) {
	entry := item
	entry.LiabilityReference = ""
	entry.State = planInstalmentScheduled
	if !hasFact {
		return entry, 0, nil
	}
	if !planInstalmentStateKnown(fact.State) {
		return PlanInstalment{}, 0, domain.ErrUnavailable
	}
	entry.State = fact.State
	entry.LiabilityReference = fact.LiabilityReference
	if strings.TrimSpace(fact.DueDate) != "" {
		entry.DueDate = fact.DueDate
	}
	if fact.State != planInstalmentSettled {
		return entry, 0, nil
	}
	_, minor, err := domain.ParseMoneyInput(fact.Amount, pack.FractionalDigits)
	if err != nil || minor < 0 {
		return PlanInstalment{}, 0, domain.ErrUnavailable
	}
	return entry, minor, nil
}

func planSettledTotal(total, minor int64) (int64, error) {
	if minor > math.MaxInt64-total {
		return 0, domain.ErrUnavailable
	}
	return total + minor, nil
}

func planSummaryHasNextDue(entry PlanInstalment) bool {
	return entry.State != planInstalmentSettled && entry.State != planInstalmentUnwound
}

func planInstalmentStateKnown(state string) bool {
	switch state {
	case planInstalmentOpen, planInstalmentSettled, planInstalmentUnwound:
		return true
	default:
		return false
	}
}

func (s *PlanService) recordPlanListRead(ctx context.Context, actor auth.Principal,
	requestID, taxpayer string,
) error {
	event := planListAuditEvent(actor, requestID, taxpayer, planListedReadReason)
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.writer.RecordRead(ctx, tx, event)
	})
}

func (s *PlanService) recordPlanListDenied(ctx context.Context, actor auth.Principal,
	requestID, taxpayer string, cause error,
) error {
	refused, ok := errors.AsType[*domain.Error](cause)
	if !ok {
		return nil
	}
	event := planListAuditEvent(actor, requestID, taxpayer, string(refused.Reason()))
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.writer.RecordReadDenied(ctx, tx, event)
	})
}

func planListAuditEvent(actor auth.Principal, requestID, taxpayer, reason string) audit.Event {
	return audit.Event{
		Actor: actor.ID, Office: string(actor.Office), Channel: channelForPaymentActor(actor),
		Purpose: audit.PurposeReadSearch, Correlation: requestID,
		Target: taxpayer, TargetKind: planTargetKind, Reason: reason,
	}
}
