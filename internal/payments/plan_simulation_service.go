package payments

import (
	"context"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// PlanSimulationDeps are the read-only dependencies of a plan simulation.
type PlanSimulationDeps struct {
	Pack     *countrypack.Pack
	Clock    clock.Clock
	Ledger   LedgerFacts
	Filing   FilingFacts
	Registry RegistryFacts
}

// PlanSimulationService answers plan simulations and stores nothing.
type PlanSimulationService struct {
	pack     *countrypack.Pack
	clock    clock.Clock
	ledger   LedgerFacts
	filing   FilingFacts
	registry RegistryFacts
}

// NewPlanSimulationService builds the plan simulation service.
func NewPlanSimulationService(deps PlanSimulationDeps) *PlanSimulationService {
	return &PlanSimulationService{
		pack: deps.Pack, clock: deps.Clock, ledger: deps.Ledger,
		filing: deps.Filing, registry: deps.Registry,
	}
}

func (s *PlanSimulationService) available() error {
	if s == nil || s.pack == nil || s.clock == nil || s.ledger == nil ||
		s.filing == nil || s.registry == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Simulate reports whether the applicant is eligible for a plan and its
// schedule. It writes no record.
func (s *PlanSimulationService) Simulate(ctx context.Context, actor auth.Principal,
	account string, req PlanSimulationRequest,
) (PlanSimulation, error) {
	if err := s.available(); err != nil {
		return PlanSimulation{}, err
	}
	input, err := validatePlanSimulation(s.pack, req)
	if err != nil {
		return PlanSimulation{}, err
	}
	now := s.clock.Now()
	facts, err := s.position(ctx, actor, account, now)
	if err != nil {
		return PlanSimulation{}, err
	}
	return s.answer(ctx, input, facts, now)
}

func (s *PlanSimulationService) position(ctx context.Context, actor auth.Principal,
	account string, now time.Time,
) (PlanFacts, error) {
	account = strings.TrimSpace(account)
	if account == "" {
		return PlanFacts{}, domain.ErrNotFound
	}
	facts, err := s.ledger.PlanFacts(ctx, account, now)
	if err != nil {
		return PlanFacts{}, err
	}
	if err := s.authorize(ctx, actor, facts); err != nil {
		return PlanFacts{}, err
	}
	return facts, nil
}

func (s *PlanSimulationService) authorize(ctx context.Context,
	actor auth.Principal, facts PlanFacts,
) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if hasManagePaymentsRole(actor, s.pack) {
		return nil
	}
	if !actor.HasRole(auth.RoleApplicant) {
		return domain.ErrNotFound
	}
	scope, err := s.registry.AccountScope(ctx, facts.TaxpayerReference, actor.ID)
	if err != nil {
		return err
	}
	if scope.Owner == "" {
		return domain.ErrNotFound
	}
	if scope.Owner == actor.ID {
		return nil
	}
	if activeMandate(scope.Mandates, facts.TaxType, s.pack, s.clock.Now()) {
		return nil
	}
	return domain.ErrNotFound
}

func (s *PlanSimulationService) answer(ctx context.Context, input planSimulationInput,
	facts PlanFacts, now time.Time,
) (PlanSimulation, error) {
	if err := planCheckActivePlan(facts); err != nil {
		return PlanSimulation{}, err
	}
	day := countrypack.StatutoryDay(s.pack, now)
	currency := planCurrency(s.pack, facts)
	coverage, err := planArrears(facts, s.pack, currency, day)
	if err != nil {
		return PlanSimulation{}, err
	}
	arrears, err := domain.NewMoney(currency, s.pack.FractionalDigits, coverage.Minor)
	if err != nil {
		return PlanSimulation{}, err
	}
	if err := planCheckDownPayment(s.pack, input.DownPayment, arrears); err != nil {
		return PlanSimulation{}, err
	}
	if err := planCheckArrearsRange(s.pack, coverage.Minor); err != nil {
		return PlanSimulation{}, err
	}
	if err := s.checkReturns(ctx, facts, day); err != nil {
		return PlanSimulation{}, err
	}
	if err := planCheckPriorDefaults(s.pack, facts); err != nil {
		return PlanSimulation{}, err
	}
	return s.simulation(input, facts, coverage, arrears, day, currency)
}

func planCurrency(pack *countrypack.Pack, facts PlanFacts) string {
	if strings.TrimSpace(facts.Currency) != "" {
		return facts.Currency
	}
	return pack.Currency
}

func (s *PlanSimulationService) checkReturns(ctx context.Context, facts PlanFacts, day string) error {
	items, err := s.filing.OutstandingReturns(ctx, FilingQuery{
		Taxpayer: facts.TaxpayerReference, TaxType: facts.TaxType, Through: day,
	})
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	obligations := make([]string, len(items))
	for i, item := range items {
		obligations[i] = item.Obligation
	}
	return domain.NewConflict(domain.ReasonReturnsOutstanding, planSimReturnsPointer,
		planReturnsDetail(obligations))
}

func planReturnsDetail(obligations []string) string {
	if len(obligations) == 1 {
		return "Return obligation " + obligations[0] + " is outstanding."
	}
	return "Return obligations " + strings.Join(obligations, ", ") + " are outstanding."
}

func (s *PlanSimulationService) simulation(input planSimulationInput, facts PlanFacts,
	coverage planCoverage, arrears domain.Money, day, currency string,
) (PlanSimulation, error) {
	notYetDue, err := planNotYetDue(facts, currency, s.pack.FractionalDigits)
	if err != nil {
		return PlanSimulation{}, err
	}
	instalments, err := planSchedule(s.pack, input, arrears, day)
	if err != nil {
		return PlanSimulation{}, err
	}
	account := facts.AccountReference
	return PlanSimulation{
		AccountReference: account, Currency: currency, Eligible: true,
		Track: input.Track, Instalments: input.Instalments, Method: input.Method,
		Arrears: arrears.String(), DownPayment: input.DownPayment.String(),
		NotYetDue: notYetDue, CoveredLiabilities: coverage.Covered, Schedule: instalments,
	}, nil
}
