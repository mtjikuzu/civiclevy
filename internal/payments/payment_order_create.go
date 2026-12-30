package payments

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Composed payment order request paths, reasons and history labels.
const (
	PaymentOrdersPath = "/api/v1/payment-orders"

	paymentOrderTargetKind          = "payment_order"
	paymentOrderPurpose             = "payment_order"
	paymentOrderIssuedHistoryAction = "payment_order_issued"

	orderKindPointer         = "/kind"
	orderLinesPointer        = "/lines"
	orderPlanPointer         = "/plan_reference"
	orderAmountPointer       = "/amount"
	orderAccountPointer      = "/account_reference"
	orderPeriodStartPointer  = "/period_start"
	orderPeriodEndPointer    = "/period_end"
	orderRevenueCodePointer  = "/revenue_code"
	orderPayerTextPointer    = "/payer_text"
	orderStatePointer        = "/state"
	orderReferencePointer    = "/order"
	orderLinePointerPattern  = "/lines/%d"
	orderLineReferenceSuffix = "/liability_reference"
	orderLineAmountSuffix    = "/amount"

	reasonOrderKindUnknown      = "order_kind_unknown"
	reasonLiabilityUnknown      = "liability_unknown"
	reasonLineAmountInvalid     = "line_amount_invalid"
	reasonLinesRequired         = "lines_required"
	reasonOrderAmountInvalid    = "amount_invalid"
	reasonOrderFieldRequired    = "required"
	reasonOrderInvalidDate      = "invalid_date"
	reasonOrderPeriodInvalid    = "period_invalid"
	reasonRevenueCodeUnknown    = "revenue_code_unknown"
	reasonRevenueCodeUnknownMsg = "Choose a revenue code configured by the pack."
	nonTaxAmountDetail          = "Supply a positive non-tax amount at the pack scale."
	orderDateDetail             = "Use a valid YYYY-MM-DD date."
	paymentOrderInvalidText     = "validation failed"
	paymentOrderFieldState      = "state"
	paymentOrderFieldAmount     = "amount"
)

// CreatePaymentOrderRequest composes a composed, plan, advance or non-tax payment order.
type CreatePaymentOrderRequest struct {
	Kind             string                  `json:"kind"`
	Lines            []PaymentOrderLineInput `json:"lines,omitempty"`
	PlanReference    string                  `json:"plan_reference,omitempty"`
	Amount           string                  `json:"amount,omitempty"`
	AccountReference string                  `json:"account_reference,omitempty"`
	PeriodStart      string                  `json:"period_start,omitempty"`
	PeriodEnd        string                  `json:"period_end,omitempty"`
	RevenueCode      string                  `json:"revenue_code,omitempty"`
	PayerText        string                  `json:"payer_text,omitempty"`
}

// PaymentOrderLineInput names one open liability and the amount to pay on it.
type PaymentOrderLineInput struct {
	LiabilityReference string `json:"liability_reference"`
	Amount             string `json:"amount"`
}

// PlanInstalmentFact is one instalment of a plan as Accounting reports it.
type PlanInstalmentFact struct {
	Number             int    `json:"number"`
	LiabilityReference string `json:"liability_reference"`
	DueDate            string `json:"due_date"`
	Amount             string `json:"amount"`
	State              string `json:"state"`
}

// PaymentOrderPlanFacts is Payments' read-only port for plan payment orders.
type PaymentOrderPlanFacts interface {
	PlanInstalments(ctx context.Context, planReference string) ([]PlanInstalmentFact, error)
}

type paymentOrderValidationError struct {
	Issues []api.FieldError
}

func (e *paymentOrderValidationError) Error() string {
	return paymentOrderInvalidText
}

func newPaymentOrderValidationError(issues ...api.FieldError) error {
	if len(issues) == 0 {
		return nil
	}
	return &paymentOrderValidationError{Issues: issues}
}

type planOrderInput struct {
	PlanReference string
	AmountMinor   int64
}

type advanceOrderInput struct {
	AccountReference string
	PeriodStart      string
	PeriodEnd        string
}

type nonTaxOrderInput struct {
	RevenueCode string
	PayerText   string
	AmountMinor int64
}

type orderLinePlan struct {
	LineNumber            int
	LiabilityReference    string
	AccountReference      string
	RegistrationReference string
	TaxType               string
	Currency              string
	AmountMinor           int64
	DueDate               string
}

type lineCheckResult struct {
	plan     orderLinePlan
	issue    *api.FieldError
	conflict error
}

func normalizeCreatePaymentOrder(req CreatePaymentOrderRequest) CreatePaymentOrderRequest {
	req.Kind = strings.TrimSpace(req.Kind)
	req.PlanReference = strings.TrimSpace(req.PlanReference)
	req.Amount = strings.TrimSpace(req.Amount)
	req.AccountReference = strings.TrimSpace(req.AccountReference)
	req.PeriodStart = strings.TrimSpace(req.PeriodStart)
	req.PeriodEnd = strings.TrimSpace(req.PeriodEnd)
	req.RevenueCode = strings.TrimSpace(req.RevenueCode)
	req.PayerText = strings.TrimSpace(req.PayerText)
	for i := range req.Lines {
		req.Lines[i].LiabilityReference = strings.TrimSpace(req.Lines[i].LiabilityReference)
		req.Lines[i].Amount = strings.TrimSpace(req.Lines[i].Amount)
	}
	return req
}

func validatePaymentOrderKind(kind string) (string, []api.FieldError) {
	switch kind {
	case PaymentOrderKindComposed, PaymentOrderKindPlan, PaymentOrderKindAdvance,
		PaymentOrderKindAccount, PaymentOrderKindNonTax:
		return kind, nil
	default:
		return "", []api.FieldError{{
			Pointer: orderKindPointer, Reason: reasonOrderKindUnknown,
			Detail: "Choose composed, plan, advance, account or non_tax.",
		}}
	}
}

func validateNonTaxOrderRequest(pack *countrypack.Pack,
	req CreatePaymentOrderRequest,
) (nonTaxOrderInput, []api.FieldError) {
	var issues []api.FieldError
	if _, ok := pack.RevenueAccount(req.RevenueCode); !ok {
		issues = append(issues, api.FieldError{
			Pointer: orderRevenueCodePointer, Reason: reasonRevenueCodeUnknown,
			Detail: reasonRevenueCodeUnknownMsg,
		})
	}
	if req.PayerText == "" {
		issues = append(issues, api.FieldError{
			Pointer: orderPayerTextPointer, Reason: reasonOrderFieldRequired,
			Detail: "Supply the payer text.",
		})
	}
	money, err := pack.Money(req.Amount)
	if err != nil || money.MinorUnits() <= 0 {
		issues = append(issues, api.FieldError{
			Pointer: orderAmountPointer, Reason: reasonOrderAmountInvalid,
			Detail: nonTaxAmountDetail,
		})
	}
	if len(issues) > 0 {
		return nonTaxOrderInput{}, issues
	}
	return nonTaxOrderInput{
		RevenueCode: req.RevenueCode, PayerText: req.PayerText,
		AmountMinor: money.MinorUnits(),
	}, nil
}

func validateComposedOrderLines(pack *countrypack.Pack, lines []PaymentOrderLineInput,
	facts map[string]LiabilityFact,
) ([]orderLinePlan, []api.FieldError, error) {
	if len(lines) == 0 {
		return nil, []api.FieldError{{
			Pointer: orderLinesPointer, Reason: reasonLinesRequired,
			Detail: "Supply at least one liability line.",
		}}, nil
	}
	used := make(map[string]int64, len(lines))
	plans := make([]orderLinePlan, 0, len(lines))
	var issues []api.FieldError
	var conflict error
	for i, line := range lines {
		prefix := fmt.Sprintf(orderLinePointerPattern, i)
		fact, found := facts[line.LiabilityReference]
		result, err := checkComposedLine(pack, i+1, prefix, line, fact, found, used)
		if err != nil {
			return nil, nil, err
		}
		if result.issue != nil {
			issues = append(issues, *result.issue)
		}
		if result.conflict != nil && conflict == nil {
			conflict = result.conflict
		}
		if result.issue == nil && result.conflict == nil {
			plans = append(plans, result.plan)
			used[line.LiabilityReference] += result.plan.AmountMinor
		}
	}
	if len(issues) > 0 {
		return nil, issues, nil
	}
	if conflict != nil {
		return nil, nil, conflict
	}
	return plans, nil, nil
}

func checkComposedLine(pack *countrypack.Pack, number int, prefix string,
	line PaymentOrderLineInput, fact LiabilityFact, found bool, used map[string]int64,
) (lineCheckResult, error) {
	if !found {
		return lineCheckResult{issue: &api.FieldError{
			Pointer: prefix + orderLineReferenceSuffix, Reason: reasonLiabilityUnknown,
			Detail: "Choose an open liability from the account's facts.",
		}}, nil
	}
	openMinor, err := sumOpenComponents(fact.OpenByComponent, pack.FractionalDigits)
	if err != nil {
		return lineCheckResult{}, err
	}
	if !openLiabilitySettlement(fact.Settlement) || openMinor <= 0 {
		return lineCheckResult{conflict: domain.NewConflict(
			domain.ReasonLiabilityNotOpen, prefix+orderLineReferenceSuffix,
			"The liability is not open.")}, nil
	}
	remaining := openMinor - used[line.LiabilityReference]
	amountMinor, ok := lineAmountWithin(pack, line.Amount, remaining)
	if !ok {
		return lineCheckResult{issue: &api.FieldError{
			Pointer: prefix + orderLineAmountSuffix, Reason: reasonLineAmountInvalid,
			Detail: "Supply a positive amount at the pack scale within the open liability.",
		}}, nil
	}
	return lineCheckResult{plan: orderLinePlan{
		LineNumber: number, LiabilityReference: fact.LiabilityReference,
		AccountReference: fact.AccountReference, RegistrationReference: fact.RegistrationReference,
		TaxType: fact.TaxType, Currency: fact.Currency,
		AmountMinor: amountMinor, DueDate: fact.DueDate,
	}}, nil
}

func lineAmountWithin(pack *countrypack.Pack, raw string, remaining int64) (int64, bool) {
	money, err := pack.Money(raw)
	if err != nil {
		return 0, false
	}
	minor := money.MinorUnits()
	return minor, minor > 0 && minor <= remaining
}

func openLiabilitySettlement(settlement string) bool {
	return settlement == liabilitySettlementOpen || settlement == liabilitySettlementPartSettled
}

func validatePlanOrderRequest(pack *countrypack.Pack,
	req CreatePaymentOrderRequest,
) (planOrderInput, []api.FieldError) {
	var issues []api.FieldError
	if req.PlanReference == "" {
		issues = append(issues, api.FieldError{
			Pointer: orderPlanPointer, Reason: reasonOrderFieldRequired,
			Detail: "Supply the plan reference.",
		})
	}
	money, err := pack.Money(req.Amount)
	if err != nil || money.MinorUnits() <= 0 {
		issues = append(issues, api.FieldError{
			Pointer: orderAmountPointer, Reason: reasonOrderAmountInvalid,
			Detail: "Supply a positive amount at the pack scale.",
		})
	}
	if len(issues) > 0 {
		return planOrderInput{}, issues
	}
	return planOrderInput{PlanReference: req.PlanReference, AmountMinor: money.MinorUnits()}, nil
}

func validateAdvanceOrderRequest(req CreatePaymentOrderRequest) (advanceOrderInput, []api.FieldError) {
	var issues []api.FieldError
	if req.AccountReference == "" {
		issues = append(issues, api.FieldError{
			Pointer: orderAccountPointer, Reason: reasonOrderFieldRequired,
			Detail: "Supply the account reference.",
		})
	}
	startOK := validOrderDay(req.PeriodStart)
	endOK := validOrderDay(req.PeriodEnd)
	if !startOK {
		issues = append(issues, api.FieldError{
			Pointer: orderPeriodStartPointer, Reason: reasonOrderInvalidDate,
			Detail: orderDateDetail,
		})
	}
	if !endOK {
		issues = append(issues, api.FieldError{
			Pointer: orderPeriodEndPointer, Reason: reasonOrderInvalidDate,
			Detail: orderDateDetail,
		})
	}
	if startOK && endOK && req.PeriodEnd <= req.PeriodStart {
		issues = append(issues, api.FieldError{
			Pointer: orderPeriodEndPointer, Reason: reasonOrderPeriodInvalid,
			Detail: "The period must end after it starts.",
		})
	}
	if len(issues) > 0 {
		return advanceOrderInput{}, issues
	}
	return advanceOrderInput{
		AccountReference: req.AccountReference,
		PeriodStart:      req.PeriodStart, PeriodEnd: req.PeriodEnd,
	}, nil
}

func validOrderDay(day string) bool {
	parsed, err := time.Parse(time.DateOnly, day)
	return err == nil && parsed.Format(time.DateOnly) == day
}

func orderValidity(pack *countrypack.Pack, kind string,
	now time.Time,
) (string, string, error) {
	if pack == nil {
		return "", "", errors.New("payment order validity: pack unavailable")
	}
	policy, ok := pack.PaymentOrder(kind)
	if !ok {
		return "", "", fmt.Errorf("payment order validity: unknown kind %q", kind)
	}
	from := countrypack.StatutoryDay(pack, now)
	if policy.ValidityDays <= 0 {
		return from, "", nil
	}
	return from, countrypack.StatutoryDayPlus(pack, now, policy.ValidityDays), nil
}

func openPlanInstalments(instalments []PlanInstalmentFact) []PlanInstalmentFact {
	open := make([]PlanInstalmentFact, 0, len(instalments))
	for _, instalment := range instalments {
		if instalment.State == "open" {
			open = append(open, instalment)
		}
	}
	return open
}

func earliestOrderDay(days []string) string {
	earliest := ""
	for _, day := range days {
		if day == "" {
			continue
		}
		if earliest == "" || day < earliest {
			earliest = day
		}
	}
	return earliest
}

func sumLineAmounts(plans []orderLinePlan) (int64, error) {
	var total int64
	for _, plan := range plans {
		if plan.AmountMinor <= 0 || total > math.MaxInt64-plan.AmountMinor {
			return 0, errors.New("payment order line amount out of range")
		}
		total += plan.AmountMinor
	}
	return total, nil
}
