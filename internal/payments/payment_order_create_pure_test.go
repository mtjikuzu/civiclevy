package payments

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	orderTestIncomeTax   = "income_tax"
	orderTestIncomeReg   = "REG-2"
	orderTestIncomeRef   = "LIAB-INCOME"
	orderTestComposedPtr = "/lines/0/amount"
)

func TestNormalizeCreatePaymentOrder(t *testing.T) {
	t.Parallel()
	got := normalizeCreatePaymentOrder(CreatePaymentOrderRequest{
		Kind: " composed ", PlanReference: " PLAN-1 ", Amount: " 700.00 ",
		AccountReference: " ACC-1 ", PeriodStart: " 2026-01-01 ", PeriodEnd: " 2026-03-31 ",
		Lines: []PaymentOrderLineInput{{LiabilityReference: " LIAB-1 ", Amount: " 300.00 "}},
	})
	want := CreatePaymentOrderRequest{
		Kind: "composed", PlanReference: "PLAN-1", Amount: "700.00",
		AccountReference: "ACC-1", PeriodStart: "2026-01-01", PeriodEnd: "2026-03-31",
		Lines: []PaymentOrderLineInput{{LiabilityReference: "LIAB-1", Amount: "300.00"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalize = %+v, want %+v", got, want)
	}
}

func TestValidatePaymentOrderKind(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{PaymentOrderKindComposed, PaymentOrderKindPlan, PaymentOrderKindAdvance,
		PaymentOrderKindAccount, PaymentOrderKindNonTax} {
		got, issues := validatePaymentOrderKind(kind)
		if got != kind || len(issues) != 0 {
			t.Fatalf("kind %q = %q, %+v", kind, got, issues)
		}
	}
	for _, kind := range []string{"", "liability", "unknown"} {
		if _, issues := validatePaymentOrderKind(kind); len(issues) != 1 ||
			issues[0].Pointer != orderKindPointer || issues[0].Reason != reasonOrderKindUnknown {
			t.Fatalf("kind %q issues = %+v", kind, issues)
		}
	}
}

func orderTestFactFor(tax, due, settlement, amount string) LiabilityFact {
	fact := orderTestFact()
	fact.TaxType = tax
	fact.DueDate = due
	fact.Settlement = settlement
	fact.OpenByComponent = map[string]string{liabilityTestComponent: amount}
	return fact
}

func TestValidateComposedOrderLines(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	validFacts := map[string]LiabilityFact{
		liabilityTestRef: orderTestFactFor("vat", "2026-04-24", "open", "700.00"),
		orderTestIncomeRef: orderTestFactFor(orderTestIncomeTax, "2026-05-01", "part_settled",
			"300.00"),
	}
	plans, issues, err := validateComposedOrderLines(pack, []PaymentOrderLineInput{
		{LiabilityReference: liabilityTestRef, Amount: "700.00"},
		{LiabilityReference: orderTestIncomeRef, Amount: "300.00"},
	}, validFacts)
	if err != nil || len(issues) != 0 || len(plans) != 2 ||
		plans[0].LiabilityReference != liabilityTestRef || plans[0].AmountMinor != 70000 ||
		plans[1].TaxType != orderTestIncomeTax || plans[1].AmountMinor != 30000 {
		t.Fatalf("valid composed = %+v, %+v, %v", plans, issues, err)
	}
	total, err := sumLineAmounts(plans)
	if err != nil || total != 100000 {
		t.Fatalf("total = %d, %v", total, err)
	}
	assertComposedOrderIssue(t, pack, map[string]LiabilityFact{},
		[]PaymentOrderLineInput{{LiabilityReference: "missing", Amount: "1.00"}},
		"/lines/0/liability_reference", reasonLiabilityUnknown)
	assertComposedOrderIssue(t, pack, validFacts,
		[]PaymentOrderLineInput{{LiabilityReference: liabilityTestRef, Amount: "800.00"}},
		orderTestComposedPtr, reasonLineAmountInvalid)
	for _, amount := range []string{"0.00", "-1.00", "1.001", "bad"} {
		assertComposedOrderIssue(t, pack, validFacts,
			[]PaymentOrderLineInput{{LiabilityReference: liabilityTestRef, Amount: amount}},
			orderTestComposedPtr, reasonLineAmountInvalid)
	}
	closed := map[string]LiabilityFact{
		liabilityTestRef: orderTestFactFor("vat", "2026-04-24", "settled", "0.00"),
	}
	if _, issues, err := validateComposedOrderLines(pack,
		[]PaymentOrderLineInput{{LiabilityReference: liabilityTestRef, Amount: "1.00"}}, closed); len(issues) != 0 || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("closed liability = %+v, %v", issues, err)
	}
	empty := []PaymentOrderLineInput{}
	if _, issues, err := validateComposedOrderLines(pack, empty, nil); err != nil ||
		len(issues) != 1 || issues[0].Pointer != orderLinesPointer || issues[0].Reason != reasonLinesRequired {
		t.Fatalf("empty lines = %+v, %v", issues, err)
	}
	if _, _, err := validateComposedOrderLines(pack,
		[]PaymentOrderLineInput{{LiabilityReference: liabilityTestRef, Amount: "1.00"}},
		map[string]LiabilityFact{liabilityTestRef: {Settlement: "open", OpenByComponent: map[string]string{"A": "1.001"}}}); err == nil {
		t.Fatal("malformed open components accepted")
	}
	assertDuplicateComposedLine(t, pack)
}

func assertComposedOrderIssue(t *testing.T, pack *countrypack.Pack,
	facts map[string]LiabilityFact, lines []PaymentOrderLineInput,
	pointer, reason string,
) {
	t.Helper()
	_, issues, err := validateComposedOrderLines(pack, lines, facts)
	if err != nil || len(issues) != 1 || issues[0].Pointer != pointer || issues[0].Reason != reason {
		t.Fatalf("lines %+v = %+v, %v; want %s/%s", lines, issues, err, pointer, reason)
	}
}

func assertDuplicateComposedLine(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	facts := map[string]LiabilityFact{
		liabilityTestRef: orderTestFactFor("vat", "2026-04-24", "open", "700.00"),
	}
	lines := []PaymentOrderLineInput{
		{LiabilityReference: liabilityTestRef, Amount: "600.00"},
		{LiabilityReference: liabilityTestRef, Amount: "200.00"},
	}
	_, issues, err := validateComposedOrderLines(pack, lines, facts)
	if err != nil || len(issues) != 1 || issues[0].Pointer != "/lines/1/amount" {
		t.Fatalf("duplicate lines = %+v, %v", issues, err)
	}
}

func TestValidatePlanAndAdvanceRequests(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	input, issues := validatePlanOrderRequest(pack, CreatePaymentOrderRequest{
		PlanReference: "PLAN-1", Amount: "125.50",
	})
	if len(issues) != 0 || input.PlanReference != "PLAN-1" || input.AmountMinor != 12550 {
		t.Fatalf("plan input = %+v, %+v", input, issues)
	}
	for _, req := range []CreatePaymentOrderRequest{
		{Amount: "125.50"},
		{PlanReference: "PLAN-1"},
		{PlanReference: "PLAN-1", Amount: "0.00"},
		{PlanReference: "PLAN-1", Amount: "bad"},
	} {
		if _, issues := validatePlanOrderRequest(pack, req); len(issues) == 0 {
			t.Fatalf("plan request %+v accepted", req)
		}
	}
	advance, issues := validateAdvanceOrderRequest(CreatePaymentOrderRequest{
		AccountReference: "ACC-1", PeriodStart: "2026-01-01", PeriodEnd: "2026-03-31",
	})
	if len(issues) != 0 || advance.PeriodEnd != "2026-03-31" {
		t.Fatalf("advance = %+v, %+v", advance, issues)
	}
	for _, req := range []CreatePaymentOrderRequest{
		{PeriodStart: "2026-01-01", PeriodEnd: "2026-03-31"},
		{AccountReference: "ACC-1", PeriodStart: "bad", PeriodEnd: "2026-03-31"},
		{AccountReference: "ACC-1", PeriodStart: "2026-01-01", PeriodEnd: "bad"},
		{AccountReference: "ACC-1", PeriodStart: "2026-03-31", PeriodEnd: "2026-01-01"},
	} {
		if _, issues := validateAdvanceOrderRequest(req); len(issues) == 0 {
			t.Fatalf("advance request %+v accepted", req)
		}
	}
}

func TestOrderValidityAndHelpers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack := orderTestPack(t)
	from, until, err := orderValidity(pack, PaymentOrderKindComposed, now)
	if err != nil || from != orderTestDay || until != "2026-12-29" {
		t.Fatalf("composed validity = %q/%q, %v", from, until, err)
	}
	from, until, err = orderValidity(pack, PaymentOrderKindPlan, now)
	if err != nil || from != orderTestDay || until != "" {
		t.Fatalf("plan validity = %q/%q, %v", from, until, err)
	}
	if _, _, err := orderValidity(nil, PaymentOrderKindComposed, now); err == nil {
		t.Fatal("nil pack validity accepted")
	}
	missing := orderTestPack(t)
	delete(missing.Payments.Orders, PaymentOrderKindComposed)
	if _, _, err := orderValidity(missing, PaymentOrderKindComposed, now); err == nil {
		t.Fatal("missing policy validity accepted")
	}
	instalments := []PlanInstalmentFact{
		{LiabilityReference: "L1", DueDate: "2026-05-01", State: "settled"},
		{LiabilityReference: "L2", DueDate: "2026-04-01", State: "open"},
		{LiabilityReference: "L3", DueDate: "2026-03-01", State: "open"},
	}
	open := openPlanInstalments(instalments)
	if len(open) != 2 || open[0].LiabilityReference != "L2" || open[1].LiabilityReference != "L3" {
		t.Fatalf("open plan instalments = %+v", open)
	}
	if got := earliestOrderDay([]string{"", "2026-05-01", "2026-04-01"}); got != "2026-04-01" {
		t.Fatalf("earliest day = %q", got)
	}
	if earliestOrderDay(nil) != "" {
		t.Fatal("empty earliest day")
	}
	if _, err := sumLineAmounts([]orderLinePlan{{AmountMinor: 0}}); err == nil {
		t.Fatal("zero line amount accepted")
	}
	if _, err := sumLineAmounts([]orderLinePlan{{AmountMinor: int64(1<<63 - 1)}, {AmountMinor: 1}}); err == nil {
		t.Fatal("overflowing line amounts accepted")
	}
	fields := paymentOrderChangedFields(storedPaymentOrder{
		Kind: PaymentOrderKindComposed, ValidUntil: "2026-12-29",
	}, []orderLinePlan{{AmountMinor: 100}})
	if !reflect.DeepEqual(fields, []string{"kind", "state", "amount", "valid_from", "valid_until", "lines"}) {
		t.Fatalf("changed fields = %v", fields)
	}
	fields = paymentOrderChangedFields(storedPaymentOrder{
		Kind: PaymentOrderKindPlan, PlanReference: "PLAN-1",
	}, nil)
	if !reflect.DeepEqual(fields, []string{"kind", "state", "amount", "valid_from", "plan_reference"}) {
		t.Fatalf("plan changed fields = %v", fields)
	}
	fields = paymentOrderChangedFields(storedPaymentOrder{
		Kind: PaymentOrderKindAdvance, PeriodStart: "2026-01-01",
	}, nil)
	if !strings.Contains(strings.Join(fields, ","), "period_start") || len(fields) != 6 {
		t.Fatalf("advance changed fields = %v", fields)
	}
}

func TestPaymentOrderViewRendersLinesAndFields(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	row := storedPaymentOrder{
		Reference: "RF61EXV00018", Kind: PaymentOrderKindComposed,
		State: PaymentOrderStateIssued, Currency: liabilityTestCurrency,
		AmountMinor: 100000, OpenByComponent: []byte(`{}`),
		DueDate: "2026-04-24", ValidFrom: "2026-12-15", ValidUntil: "2026-12-29",
		Revision: 1, CreatedAt: at, UpdatedAt: at,
		Lines: []storedPaymentOrderLine{{
			OrderReference: "RF61EXV00018", LineNumber: 1,
			LiabilityReference: liabilityTestRef, AccountReference: liabilityTestAccount,
			RegistrationReference: liabilityTestReg, TaxType: "vat",
			Currency: liabilityTestCurrency, AmountMinor: 70000, DueDate: "2026-04-24",
		}},
	}
	view, err := row.view(2)
	if err != nil || view.Amount != "1000.00" || len(view.Lines) != 1 ||
		view.Lines[0].Amount != "700.00" || view.Lines[0].TaxType != "vat" ||
		view.ValidUntil != "2026-12-29" || !reflect.DeepEqual(view.OpenByComponent, map[string]string{}) {
		t.Fatalf("view = %+v, %v", view, err)
	}
	bad := row
	bad.Lines = []storedPaymentOrderLine{{Currency: liabilityTestCurrency, AmountMinor: 1}}
	if _, err := bad.view(-1); err == nil {
		t.Fatal("invalid scale line view accepted")
	}
	plan := storedPaymentOrder{
		Reference: "RF61EXV00019", Kind: PaymentOrderKindPlan,
		State: PaymentOrderStateIssued, Currency: liabilityTestCurrency,
		PlanReference: "PLAN-1", PeriodStart: "2026-01-01", PeriodEnd: "2026-03-31",
		OpenByComponent: []byte(`{}`), Revision: 1, CreatedAt: at, UpdatedAt: at,
	}
	planView, err := plan.view(2)
	if err != nil || planView.PlanReference != "PLAN-1" || planView.PeriodEnd != "2026-03-31" ||
		len(planView.Lines) != 0 {
		t.Fatalf("plan view = %+v, %v", planView, err)
	}
}

func TestPaymentOrderValidationErrorAndLineStorage(t *testing.T) {
	t.Parallel()
	if err := newPaymentOrderValidationError(); err != nil {
		t.Fatalf("empty validation error = %v", err)
	}
	err := newPaymentOrderValidationError(api.FieldError{Pointer: "/kind", Reason: "x"})
	if err == nil || err.Error() != "validation failed" {
		t.Fatalf("validation error = %v", err)
	}
	if _, err := storedOrderLines("RF61EXV00018", []orderLinePlan{{LineNumber: 0}}); err == nil {
		t.Fatal("zero line number stored")
	}
	lines, err := storedOrderLines("RF61EXV00018", []orderLinePlan{{
		LineNumber: 1, LiabilityReference: liabilityTestRef,
		AccountReference: liabilityTestAccount, RegistrationReference: liabilityTestReg,
		TaxType: "vat", Currency: liabilityTestCurrency, AmountMinor: 100, DueDate: "2026-04-24",
	}})
	if err != nil || len(lines) != 1 || lines[0].OrderReference != "RF61EXV00018" ||
		lines[0].AmountMinor != 100 {
		t.Fatalf("stored lines = %+v, %v", lines, err)
	}
}
