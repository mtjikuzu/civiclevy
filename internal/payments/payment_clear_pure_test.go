package payments

import (
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	clearTestCurrency     = "example"
	clearTestRegistration = "REG-1"
	clearTestTaxType      = "vat"
	clearTestLiability    = "LIAB-1"
	clearTestSecond       = "LIAB-2"
	clearTestAccount      = "ACC-1"
	clearTestPayRef       = "PMT-17"
)

func clearTestOrder() storedPaymentOrder {
	return storedPaymentOrder{
		Reference: clearTestPayRef, Kind: PaymentOrderKindLiability, State: PaymentOrderStateIssued,
		LiabilityReference: clearTestLiability, AccountReference: clearTestAccount,
		RegistrationReference: clearTestRegistration, TaxType: clearTestTaxType,
		Currency: clearTestCurrency, AmountMinor: 120000,
	}
}

func clearTestTag(reg, tax, liability string) *paymentcontract.Target {
	return &paymentcontract.Target{
		RegistrationReference: reg, TaxType: tax, LiabilityReference: liability,
	}
}

func TestSplitPaymentParts(t *testing.T) {
	t.Parallel()
	single := clearTestOrder()
	over := clearTestOrder()
	over.AmountMinor = 100000
	composed := clearTestOrder()
	composed.Kind = PaymentOrderKindComposed
	composed.AmountMinor = 100000
	composed.Lines = []storedPaymentOrderLine{
		{LineNumber: 1, LiabilityReference: clearTestLiability, RegistrationReference: clearTestRegistration,
			TaxType: clearTestTaxType, Currency: clearTestCurrency, AmountMinor: 70000},
		{LineNumber: 2, LiabilityReference: clearTestSecond, RegistrationReference: "REG-2",
			TaxType: "income_tax", Currency: clearTestCurrency, AmountMinor: 30000},
	}
	composedOver := clearTestOrder()
	composedOver.Kind = PaymentOrderKindComposed
	composedOver.Lines = composed.Lines
	nonTax := storedPaymentOrder{
		Reference: "NTR-1", Kind: PaymentOrderKindNonTax, RevenueCode: "fees", Currency: clearTestCurrency,
	}
	advance := storedPaymentOrder{
		Reference: "ADV-1", Kind: PaymentOrderKindAdvance, RegistrationReference: clearTestRegistration,
		TaxType: clearTestTaxType, PeriodStart: "2026-01-01", PeriodEnd: "2027-01-01",
	}
	plan := storedPaymentOrder{
		Reference: "PLAN-1", Kind: PaymentOrderKindPlan, RegistrationReference: clearTestRegistration,
		TaxType: clearTestTaxType, PlanReference: "PLAN-1", AmountMinor: 50000,
	}
	invalid := storedPaymentOrder{Kind: PaymentOrderKindLiability, AmountMinor: 1000}
	zeroAmount := clearTestOrder()
	zeroAmount.AmountMinor = 0
	cases := []struct {
		name   string
		amount int64
		order  *storedPaymentOrder
		want   []paymentClearPart
	}{
		{"no order", 100000, nil, []paymentClearPart{{Number: 1, AmountMinor: 100000}}},
		{"single liability exact", 120000, &single, []paymentClearPart{
			{Number: 1, AmountMinor: 120000, Target: clearTestTag(clearTestRegistration, clearTestTaxType, clearTestLiability)},
		}},
		{"single liability underpayment", 100000, &single, []paymentClearPart{
			{Number: 1, AmountMinor: 100000, Target: clearTestTag(clearTestRegistration, clearTestTaxType, clearTestLiability)},
		}},
		{"single liability overpayment", 130000, &single, []paymentClearPart{
			{Number: 1, AmountMinor: 120000, Target: clearTestTag(clearTestRegistration, clearTestTaxType, clearTestLiability)},
			{Number: 2, AmountMinor: 10000, Target: clearTestTag(clearTestRegistration, clearTestTaxType, "")},
		}},
		{"single liability zero order amount", 120000, &zeroAmount, []paymentClearPart{
			{Number: 1, AmountMinor: 120000, Target: clearTestTag(clearTestRegistration, clearTestTaxType, clearTestLiability)},
		}},
		{"composed exact", 100000, &composed, []paymentClearPart{
			{Number: 1, AmountMinor: 70000, Target: clearTestTag(clearTestRegistration, clearTestTaxType, clearTestLiability)},
			{Number: 2, AmountMinor: 30000, Target: clearTestTag("REG-2", "income_tax", clearTestSecond)},
		}},
		{"composed underpayment", 80000, &composed, []paymentClearPart{
			{Number: 1, AmountMinor: 70000, Target: clearTestTag(clearTestRegistration, clearTestTaxType, clearTestLiability)},
			{Number: 2, AmountMinor: 10000, Target: clearTestTag("REG-2", "income_tax", clearTestSecond)},
		}},
		{"composed overpayment", 130000, &composedOver, []paymentClearPart{
			{Number: 1, AmountMinor: 70000, Target: clearTestTag(clearTestRegistration, clearTestTaxType, clearTestLiability)},
			{Number: 2, AmountMinor: 30000, Target: clearTestTag("REG-2", "income_tax", clearTestSecond)},
			{Number: 3, AmountMinor: 30000, Target: clearTestTag(clearTestRegistration, clearTestTaxType, "")},
		}},
		{"non-tax", 2500, &nonTax, []paymentClearPart{
			{Number: 1, AmountMinor: 2500, Target: &paymentcontract.Target{
				Purpose: paymentcontract.PurposeNonTax, RevenueCode: "fees",
			}},
		}},
		{"advance", 2500, &advance, []paymentClearPart{
			{Number: 1, AmountMinor: 2500, Target: &paymentcontract.Target{
				RegistrationReference: clearTestRegistration, TaxType: clearTestTaxType,
				PeriodStart: "2026-01-01", PeriodEnd: "2027-01-01",
				Purpose: paymentcontract.PurposeAdvance,
			}},
		}},
		{"plan", 50000, &plan, []paymentClearPart{
			{Number: 1, AmountMinor: 50000, Target: &paymentcontract.Target{
				RegistrationReference: clearTestRegistration, TaxType: clearTestTaxType,
				PlanReference: "PLAN-1",
			}},
		}},
		{"invalid order target", 1000, &invalid, []paymentClearPart{{Number: 1, AmountMinor: 1000}}},
		{"composed skips invalid line", 1000, &storedPaymentOrder{
			Kind: PaymentOrderKindComposed, Currency: clearTestCurrency,
			Lines: []storedPaymentOrderLine{{LineNumber: 1, AmountMinor: 1000}},
		}, []paymentClearPart{{Number: 1, AmountMinor: 1000}}},
		{"composed skips zero line", 1000, &storedPaymentOrder{
			Kind: PaymentOrderKindComposed, Currency: clearTestCurrency,
			Lines: []storedPaymentOrderLine{
				{LineNumber: 1, RegistrationReference: clearTestRegistration, TaxType: clearTestTaxType,
					LiabilityReference: clearTestLiability, AmountMinor: 0},
				{LineNumber: 2, RegistrationReference: clearTestRegistration, TaxType: clearTestTaxType,
					LiabilityReference: clearTestLiability, AmountMinor: 1000},
			},
		}, []paymentClearPart{{Number: 1, AmountMinor: 1000,
			Target: clearTestTag(clearTestRegistration, clearTestTaxType, clearTestLiability)}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := splitPaymentParts(tc.amount, tc.order)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parts = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestSplitPaymentPartsRejectsNonPositiveAmount(t *testing.T) {
	t.Parallel()
	for _, amount := range []int64{0, -1} {
		if _, err := splitPaymentParts(amount, nil); err == nil {
			t.Fatalf("amount %d accepted", amount)
		}
	}
}

func TestClearedEvidenceBankReference(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		part storedPaymentPart
		want string
	}{
		{"provider reference", storedPaymentPart{ProviderReference: "PROV-1", EntryReference: "BANK-1"}, "PROV-1"},
		{"bank entry reference", storedPaymentPart{EntryReference: "BANK-1"}, "BANK-1"},
		{"blank", storedPaymentPart{ProviderReference: " ", EntryReference: " "}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := clearedEvidenceBankReference(tc.part); got != tc.want {
				t.Fatalf("bank reference = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClearedMessageForPart(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	row := storedPayment{
		Reference: clearTestPayRef, State: PaymentStateCleared, Channel: paymentTestChannel,
		BankAccount: paymentTestBank, ValueOn: paymentTestDay, AmountMinor: 70000,
		Currency: clearTestCurrency, FractionalDigits: 2, PayerReference: paymentTestPayer,
		Revision: 2, CreatedAt: at, UpdatedAt: at,
	}
	target := clearTestTag(clearTestRegistration, clearTestTaxType, clearTestLiability)
	message, err := clearedMessageForPart(row, paymentClearPart{Number: 1, AmountMinor: 70000, Target: target}, "")
	if err != nil || message.Message != ActionPaymentCleared ||
		message.PaymentReference != clearTestPayRef+"-1" || message.Amount != "700.00" ||
		message.Currency != clearTestCurrency || message.ValueDate != paymentTestDay ||
		message.Channel != paymentTestChannel || message.BankAccount != paymentTestBank ||
		message.PayerText != paymentTestPayer || !reflect.DeepEqual(message.Target, target) {
		t.Fatalf("message = %+v, %v", message, err)
	}
	broken := row
	broken.Currency = ""
	if _, err := clearedMessageForPart(broken, paymentClearPart{Number: 1, AmountMinor: 70000}, ""); err == nil {
		t.Fatal("blank currency rendered")
	}
}
