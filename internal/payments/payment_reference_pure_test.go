package payments

import (
	"context"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

const (
	prefValidRef     = "RF61EXV00017"
	prefWrongRef     = "RF61EXV00018"
	prefToday        = "2026-12-15"
	prefTomorrow     = "2026-12-16"
	prefYesterday    = "2026-12-14"
	prefRegistration = "REG-1"
	prefTaxpayer     = "TP-1"
	prefRawName      = "Example Payer"
	prefCurrency     = "example"
	prefDueDate      = "2026-04-24"
	prefAmountMinor  = int64(120000)
	prefScale        = 2
)

type paymentReferenceTestRegistry struct {
	RegistryFacts
	registration     RegistrationFacts
	registrationErr  error
	payerName        string
	payerNameErr     error
	seenRegistration string
	seenTaxpayer     string
}

func (r *paymentReferenceTestRegistry) Registration(_ context.Context,
	reference string,
) (RegistrationFacts, error) {
	r.seenRegistration = reference
	return r.registration, r.registrationErr
}

func (r *paymentReferenceTestRegistry) PayerDisplayName(_ context.Context,
	taxpayer string,
) (string, error) {
	r.seenTaxpayer = taxpayer
	return r.payerName, r.payerNameErr
}

func TestPaymentReferenceValid(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	schemeAlias := orderTestPack(t)
	schemeAlias.Payments.References.Kind = ""
	schemeAlias.Payments.References.SchemeKind = ""
	schemeAlias.Payments.References.Scheme = countrypack.ReferenceKindISO11649
	domestic := orderTestPack(t)
	domestic.Payments.References.Kind = countrypack.ReferenceKindDomesticMod97
	domestic.Payments.References.Prefix = "42"
	domestic.Payments.References.TaxTypeHints = nil
	domestic.Payments.References.Hints = map[string]string{orderTestVAT: "2"}
	domesticRef, err := buildPaymentOrderReference(domestic, orderTestVAT, 1)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		pack *countrypack.Pack
		ref  string
		want bool
	}{
		{"canonical", pack, prefValidRef, true},
		{"wrong check digit", pack, prefWrongRef, false},
		{"empty", pack, "", false},
		{"lowercase", pack, "rf61exv00017", false},
		{"nil pack", nil, prefValidRef, false},
		{"scheme alias", schemeAlias, prefValidRef, true},
		{"domestic canonical", domestic, domesticRef, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := paymentReferenceValid(tc.pack, tc.ref); got != tc.want {
				t.Fatalf("paymentReferenceValid(%q) = %t, want %t", tc.ref, got, tc.want)
			}
		})
	}
}

func TestPaymentReferenceSchemeKind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		refs countrypack.PaymentReferencesPolicy
		want string
	}{
		{"kind first", countrypack.PaymentReferencesPolicy{Kind: prefValidRef, SchemeKind: "x", Scheme: "y"}, prefValidRef},
		{"scheme kind second", countrypack.PaymentReferencesPolicy{SchemeKind: prefValidRef, Scheme: "y"}, prefValidRef},
		{"scheme last", countrypack.PaymentReferencesPolicy{Scheme: prefValidRef}, prefValidRef},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pack := &countrypack.Pack{}
			pack.Payments.References = tc.refs
			if got := paymentReferenceSchemeKind(pack); got != tc.want {
				t.Fatalf("paymentReferenceSchemeKind = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPaymentReferenceRefusal(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		row  storedPaymentOrder
		want domain.Code
	}{
		{"issued open ended", storedPaymentOrder{State: PaymentOrderStateIssued}, ""},
		{"issued before end", storedPaymentOrder{State: PaymentOrderStateIssued, ValidUntil: prefTomorrow}, ""},
		{"issued ending today", storedPaymentOrder{State: PaymentOrderStateIssued, ValidUntil: prefToday}, domain.ReasonPaymentReferenceExpired},
		{"issued ended", storedPaymentOrder{State: PaymentOrderStateIssued, ValidUntil: prefYesterday}, domain.ReasonPaymentReferenceExpired},
		{"paid", storedPaymentOrder{State: PaymentOrderStatePaid}, domain.ReasonOrderClosed},
		{"cancelled", storedPaymentOrder{State: PaymentOrderStateCancelled}, domain.ReasonOrderClosed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := paymentReferenceRefusal(tc.row, prefToday)
			assertPaymentReferenceRefusal(t, err, tc.want)
		})
	}
}

func assertPaymentReferenceRefusal(t *testing.T, err error, want domain.Code) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatalf("refusal = %v, want nil", err)
		}
		return
	}
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) || conflict.Conflict().Reason != want ||
		conflict.Conflict().Pointer != paymentReferencePointer {
		t.Fatalf("refusal = %v, want %s at %s", err, want, paymentReferencePointer)
	}
}

func TestPaymentReferenceAmountRule(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	cases := []struct {
		name string
		kind string
		want string
		ok   bool
	}{
		{"composed exact", PaymentOrderKindComposed, countrypack.AmountRuleExact, true},
		{"liability partial", PaymentOrderKindLiability, countrypack.AmountRulePartialAllowed, true},
		{"advance open", PaymentOrderKindAdvance, countrypack.AmountRuleOpen, true},
		{"unknown kind", "other", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := paymentReferenceAmountRule(pack, tc.kind)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("amount rule = %q, %t; want %q, %t", got, ok, tc.want, tc.ok)
			}
		})
	}
	alias := orderTestPack(t)
	alias.Payments.Orders[PaymentOrderKindPlan] = countrypack.PaymentOrderPolicy{Rule: countrypack.AmountRuleOpen}
	if got, ok := paymentReferenceAmountRule(alias, PaymentOrderKindPlan); got != countrypack.AmountRuleOpen || !ok {
		t.Fatalf("alias amount rule = %q, %t", got, ok)
	}
	empty := orderTestPack(t)
	empty.Payments.Orders[PaymentOrderKindPlan] = countrypack.PaymentOrderPolicy{}
	if _, ok := paymentReferenceAmountRule(empty, PaymentOrderKindPlan); ok {
		t.Fatal("empty amount rule accepted")
	}
}

func TestPaymentReferenceAmount(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	row := storedPaymentOrder{Currency: prefCurrency, AmountMinor: prefAmountMinor}
	got, err := paymentReferenceAmount(pack, row)
	if err != nil || got != "1200.00" {
		t.Fatalf("amount = %q, %v; want 1200.00", got, err)
	}
	if _, err := paymentReferenceAmount(pack, storedPaymentOrder{Currency: ""}); err == nil {
		t.Fatal("blank currency accepted")
	}
}

func TestPaymentReferenceViewErrors(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	svc := &PaymentReferenceService{pack: pack, registry: &paymentReferenceTestRegistry{}}
	if _, err := svc.paymentReferenceView(t.Context(), storedPaymentOrder{
		Kind: "other", Currency: prefCurrency, AmountMinor: prefAmountMinor,
	}); err == nil {
		t.Fatal("unknown order kind accepted")
	}
	if _, err := svc.paymentReferenceView(t.Context(), storedPaymentOrder{
		Kind: PaymentOrderKindLiability, Currency: "",
	}); err == nil {
		t.Fatal("blank currency accepted")
	}
}

func TestPaymentReferencePayerName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		registry *paymentReferenceTestRegistry
		row      storedPaymentOrder
		want     string
		wantErr  bool
	}{
		{"empty registration", &paymentReferenceTestRegistry{}, storedPaymentOrder{}, "", false},
		{"registration error", &paymentReferenceTestRegistry{registrationErr: errors.New("boom")},
			storedPaymentOrder{RegistrationReference: prefRegistration}, "", true},
		{"blank taxpayer", &paymentReferenceTestRegistry{}, storedPaymentOrder{RegistrationReference: prefRegistration}, "", false},
		{"masked name", &paymentReferenceTestRegistry{
			registration: RegistrationFacts{TaxpayerReference: prefTaxpayer},
			payerName:    protected.Name(prefRawName),
		}, storedPaymentOrder{RegistrationReference: prefRegistration}, "Example P.", false},
		{"name error", &paymentReferenceTestRegistry{
			registration: RegistrationFacts{TaxpayerReference: prefTaxpayer},
			payerNameErr: errors.New("boom"),
		}, storedPaymentOrder{RegistrationReference: prefRegistration}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := &PaymentReferenceService{registry: tc.registry}
			got, err := svc.payerName(t.Context(), tc.row)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("payerName = %q, %v; want %q, err=%t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestPaymentReferenceClient(t *testing.T) {
	t.Parallel()
	cases := []struct {
		remote string
		want   string
	}{
		{"192.0.2.1:1234", "192.0.2.1"},
		{"192.0.2.1", "192.0.2.1"},
	}
	for _, tc := range cases {
		if got := paymentReferenceClient(tc.remote); got != tc.want {
			t.Fatalf("paymentReferenceClient(%q) = %q, want %q", tc.remote, got, tc.want)
		}
	}
}
