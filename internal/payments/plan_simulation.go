package payments

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/schedule"
)

// PlanSimulationsPath answers a plan simulation for one taxpayer account.
const PlanSimulationsPath = "/api/v1/taxpayer-accounts/{account}/plan-simulations"

// Plan repayment method names accepted by the simulation.
const (
	PlanMethodAnnuity        = countrypack.PlanMethodAnnuity
	PlanMethodEqualPrincipal = countrypack.PlanMethodEqualPrincipal
	PlanMethodSeasonal       = countrypack.PlanMethodSeasonal
	PlanMethodStepUp         = countrypack.PlanMethodStepUp
)

// JSON Pointers, machine reasons and details used by the plan simulation.
const (
	planSimTrackPointer             = "/track"
	planSimInstalmentsPointer       = "/instalments"
	planSimMethodPointer            = "/method"
	planSimDownPaymentPointer       = "/down_payment"
	planSimArrearsPointer           = "/arrears"
	planSimActivePlanPointer        = "/active_plan"
	planSimReturnsPointer           = "/returns"
	planSimPriorDefaultsPointer     = "/prior_defaults"
	planSimReasonTrackNotAllowed    = "track_not_allowed"
	planSimReasonInvalidInstalments = "invalid_instalments"
	planSimReasonTermTooLong        = "term_too_long"
	planSimReasonMethodNotAllowed   = "method_not_allowed"
	planSimReasonInvalidMoney       = "invalid_money"
	planSimReasonDownPaymentSmall   = "down_payment_too_small"
	planSimReasonDownPaymentLarge   = "down_payment_exceeds_arrears"
)

var errPlanMethodNotSupported = errors.New("plan method not supported")

// planCoverableComponent reports whether Accounting's plan cover rules allow
// a plan to re-book the receivable component.
func planCoverableComponent(component string) bool {
	switch component {
	case "TAXLB", "INTRES", "LPPEN", "LFPEN", "LRPEN", "FEE":
		return true
	default:
		return false
	}
}

// PlanSimulationRequest asks for a plan simulation for one account.
type PlanSimulationRequest struct {
	Track       string `json:"track"`
	Instalments int    `json:"instalments"`
	Method      string `json:"method"`
	DownPayment string `json:"down_payment"`
}

// PlanSimulation is the answer to a simulation. It stores nothing.
type PlanSimulation struct {
	AccountReference   string                     `json:"account_reference"`
	Currency           string                     `json:"currency"`
	Eligible           bool                       `json:"eligible"`
	Track              string                     `json:"track"`
	Instalments        int                        `json:"instalments"`
	Method             string                     `json:"method"`
	Arrears            string                     `json:"arrears"`
	DownPayment        string                     `json:"down_payment"`
	NotYetDue          string                     `json:"not_yet_due"`
	CoveredLiabilities []PlanCoveredLiability     `json:"covered_liabilities"`
	Schedule           []PlanSimulationInstalment `json:"schedule"`
}

// PlanCoveredLiability is one past-due collectable liability a plan would cover.
type PlanCoveredLiability struct {
	LiabilityReference string            `json:"liability_reference"`
	DueDate            string            `json:"due_date"`
	Amount             string            `json:"amount"`
	OpenByComponent    map[string]string `json:"open_by_component"`
}

// PlanSimulationInstalment is one instalment of a simulated schedule.
type PlanSimulationInstalment struct {
	Number   int    `json:"number"`
	DueDate  string `json:"due_date"`
	Capital  string `json:"capital"`
	Interest string `json:"interest"`
}

type planSimulationInput struct {
	Track       string
	Instalments int
	Method      string
	DownPayment domain.Money
}

type planValidationError struct {
	Issues []api.FieldError
}

func (e *planValidationError) Error() string {
	return "validation failed"
}

func newPlanValidationError(issues ...api.FieldError) error {
	if len(issues) == 0 {
		return nil
	}
	return &planValidationError{Issues: issues}
}

// validatePlanSimulation checks the request fields against the pack policy.
func validatePlanSimulation(pack *countrypack.Pack, req PlanSimulationRequest) (planSimulationInput, error) {
	plans := pack.Payments.Plans
	track := strings.TrimSpace(req.Track)
	entry, trackOK := plans.Tracks[track]
	var issues []api.FieldError
	if track == "" || !trackOK {
		issues = append(issues, api.FieldError{Pointer: planSimTrackPointer,
			Reason: planSimReasonTrackNotAllowed, Detail: "Choose a repayment track configured by the pack."})
	}
	issues = append(issues, planTermIssues(req.Instalments, entry.MaxTermMonths, track != "" && trackOK)...)
	method := strings.TrimSpace(req.Method)
	if !slices.Contains(plans.Methods, method) {
		issues = append(issues, api.FieldError{Pointer: planSimMethodPointer,
			Reason: planSimReasonMethodNotAllowed, Detail: "Choose a repayment method allowed by the pack."})
	}
	down, downOK := planDownPaymentInput(pack, req.DownPayment)
	if !downOK {
		issues = append(issues, api.FieldError{Pointer: planSimDownPaymentPointer,
			Reason: planSimReasonInvalidMoney, Detail: "down_payment must be a non-negative amount at the pack scale."})
	}
	if len(issues) > 0 {
		return planSimulationInput{}, newPlanValidationError(issues...)
	}
	return planSimulationInput{Track: track, Instalments: req.Instalments, Method: method, DownPayment: down}, nil
}

func planTermIssues(count, limit int, trackOK bool) []api.FieldError {
	if count < 1 {
		return []api.FieldError{{Pointer: planSimInstalmentsPointer,
			Reason: planSimReasonInvalidInstalments, Detail: "instalments must be a positive whole number."}}
	}
	if trackOK && count > limit {
		return []api.FieldError{{Pointer: planSimInstalmentsPointer,
			Reason: planSimReasonTermTooLong, Detail: "instalments exceed the track's longest term."}}
	}
	return nil
}

func planDownPaymentInput(pack *countrypack.Pack, raw string) (domain.Money, bool) {
	money, err := pack.Money(strings.TrimSpace(raw))
	return money, err == nil
}

type planCoverage struct {
	Covered []PlanCoveredLiability
	Minor   int64
}

// planArrears sums the collectable past-due coverable amounts on the account.
// A liability is past due only when its due day is before day, and a hold that
// stops collection removes the liability it names.
func planArrears(facts PlanFacts, pack *countrypack.Pack, currency, day string) (planCoverage, error) {
	covered := make([]PlanCoveredLiability, 0)
	blockedAll, blocked := planBlockedLiabilities(facts.Holds)
	if blockedAll {
		return planCoverage{Covered: covered}, nil
	}
	var total int64
	for _, liability := range facts.Liabilities {
		item, minor, ok, err := planLiabilityArrears(liability, pack, currency, day, blocked)
		if err != nil {
			return planCoverage{}, err
		}
		if !ok {
			continue
		}
		covered = append(covered, item)
		total += minor
	}
	return planCoverage{Covered: covered, Minor: total}, nil
}

func planBlockedLiabilities(holds []PlanHold) (bool, map[string]bool) {
	blocked := make(map[string]bool)
	for _, hold := range holds {
		if !hold.StopsCollection {
			continue
		}
		if strings.TrimSpace(hold.LiabilityReference) == "" {
			return true, blocked
		}
		blocked[hold.LiabilityReference] = true
	}
	return false, blocked
}

func planLiabilityArrears(liability PlanLiability, pack *countrypack.Pack,
	currency, day string, blocked map[string]bool,
) (PlanCoveredLiability, int64, bool, error) {
	if liability.DueDate == "" || liability.DueDate >= day || blocked[liability.LiabilityReference] {
		return PlanCoveredLiability{}, 0, false, nil
	}
	components, minor, err := planCoverableOpen(liability.OpenByComponent, pack, currency)
	if err != nil || len(components) == 0 {
		return PlanCoveredLiability{}, 0, false, err
	}
	amount, err := domain.NewMoney(currency, pack.FractionalDigits, minor)
	if err != nil {
		return PlanCoveredLiability{}, 0, false, err
	}
	return PlanCoveredLiability{LiabilityReference: liability.LiabilityReference, DueDate: liability.DueDate,
		Amount: amount.String(), OpenByComponent: components}, minor, true, nil
}

func planCoverableOpen(open map[string]string, pack *countrypack.Pack,
	currency string,
) (map[string]string, int64, error) {
	components := make(map[string]string)
	var total int64
	for component, raw := range open {
		if !planCoverableComponent(component) {
			continue
		}
		_, minor, err := domain.ParseMoneyInput(raw, pack.FractionalDigits)
		if err != nil {
			return nil, 0, err
		}
		if minor <= 0 {
			continue
		}
		money, err := domain.NewMoney(currency, pack.FractionalDigits, minor)
		if err != nil {
			return nil, 0, err
		}
		components[component] = money.String()
		total += minor
	}
	return components, total, nil
}

func planCheckDownPayment(pack *countrypack.Pack, down, arrears domain.Money) error {
	minimum, err := arrears.Multiply(pack.Payments.Plans.DownPaymentShare, pack.Rounding)
	if err != nil {
		return err
	}
	if order, err := down.Compare(minimum); err != nil {
		return err
	} else if order < 0 {
		return newPlanValidationError(api.FieldError{Pointer: planSimDownPaymentPointer,
			Reason: planSimReasonDownPaymentSmall, Detail: "down_payment is below the pack's minimum share of arrears."})
	}
	if order, err := down.Compare(arrears); err != nil {
		return err
	} else if order > 0 {
		return newPlanValidationError(api.FieldError{Pointer: planSimDownPaymentPointer,
			Reason: planSimReasonDownPaymentLarge, Detail: "down_payment must not exceed collectable arrears."})
	}
	return nil
}

func planCheckArrearsRange(pack *countrypack.Pack, minor int64) error {
	floor, err := pack.MoneyMinor(pack.Payments.Plans.ArrearsRange.Min)
	if err != nil {
		return err
	}
	ceiling, err := pack.MoneyMinor(pack.Payments.Plans.ArrearsRange.Max)
	if err != nil {
		return err
	}
	switch {
	case minor < floor:
		return domain.NewConflict(domain.ReasonArrearsBelowPlanFloor, planSimArrearsPointer,
			"Collectable arrears are below the plan floor.")
	case minor > ceiling:
		return domain.NewConflict(domain.ReasonArrearsAbovePlanCeiling, planSimArrearsPointer,
			"Collectable arrears exceed the plan ceiling.")
	}
	return nil
}

func planCheckActivePlan(facts PlanFacts) error {
	if facts.ActivePlan == "" {
		return nil
	}
	return domain.NewConflict(domain.ReasonPlanAlreadyActive, planSimActivePlanPointer,
		"The account already has an active plan.")
}

func planCheckPriorDefaults(pack *countrypack.Pack, facts PlanFacts) error {
	if facts.PriorDefaults <= pack.Payments.Plans.SelfService.MaxPriorDefaults {
		return nil
	}
	return domain.NewConflict(domain.ReasonPriorDefault, planSimPriorDefaultsPointer,
		"Earlier plan defaults exceed the pack limit.")
}

func planNotYetDue(facts PlanFacts, currency string, scale int) (string, error) {
	if strings.TrimSpace(facts.NotYetDue) != "" {
		return facts.NotYetDue, nil
	}
	zero, err := domain.NewMoney(currency, scale, 0)
	if err != nil {
		return "", err
	}
	return zero.String(), nil
}

func planSchedule(pack *countrypack.Pack, input planSimulationInput,
	arrears domain.Money, day string,
) ([]PlanSimulationInstalment, error) {
	base, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return nil, err
	}
	row, err := pack.Payments.Plans.InterestRates.Lookup(pack, day)
	if err != nil {
		return nil, err
	}
	principal, err := arrears.Sub(input.DownPayment)
	if err != nil {
		return nil, err
	}
	computed, err := planMethodInstalments(pack, input, principal, row.Value, base.Month())
	if err != nil {
		return nil, err
	}
	return planScheduleView(computed, base, input.Method)
}

func planMethodInstalments(pack *countrypack.Pack, input planSimulationInput,
	principal domain.Money, rate domain.Decimal, month time.Month,
) ([]schedule.Instalment, error) {
	count, rounding := input.Instalments, pack.Rounding
	plans := pack.Payments.Plans
	switch input.Method {
	case PlanMethodAnnuity:
		return schedule.Annuity(principal, rate, count, rounding)
	case PlanMethodEqualPrincipal:
		return schedule.EqualPrincipal(principal, rate, count, rounding)
	case PlanMethodStepUp:
		return schedule.StepUp(principal, rate, count, rounding, plans.StepUpRate)
	case PlanMethodSeasonal:
		// The first due month is one month ahead, and January is index zero.
		weights := make([]int, count)
		for i := range weights {
			weights[i] = plans.SeasonalWeights[(int(month)+i)%12]
		}
		return schedule.Seasonal(principal, rate, count, rounding, weights)
	default:
		return nil, errPlanMethodNotSupported
	}
}

func planScheduleView(computed []schedule.Instalment, base time.Time, method string) ([]PlanSimulationInstalment, error) {
	out := make([]PlanSimulationInstalment, 0, len(computed))
	for index, item := range computed {
		// The ledger requires positive capital even after rounding.
		if (method == PlanMethodSeasonal || method == PlanMethodStepUp) && item.Capital.MinorUnits() == 0 {
			return nil, newPlanValidationError(api.FieldError{Pointer: planSimInstalmentsPointer,
				Reason: planSimReasonInvalidInstalments, Detail: "Choose a term that leaves positive capital in each instalment."})
		}
		out = append(out, PlanSimulationInstalment{
			Number: index + 1, DueDate: addMonthsClamped(base, index+1),
			Capital: item.Capital.String(), Interest: item.Interest.String(),
		})
	}
	return out, nil
}

// addMonthsClamped adds months to base and keeps the day of the month when
// the target month has it, otherwise using the target month's last day.
func addMonthsClamped(base time.Time, months int) string {
	target := time.Date(base.Year(), base.Month()+time.Month(months), 1, 0, 0, 0, 0, time.UTC)
	lastDay := target.AddDate(0, 1, -1).Day()
	day := min(base.Day(), lastDay)
	return time.Date(target.Year(), target.Month(), day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
}
