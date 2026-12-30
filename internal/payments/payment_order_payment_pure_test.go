package payments

import (
	"errors"
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	nonTaxTestCode        = "fees"
	nonTaxTestPayer       = "Sample payer"
	nonTaxTestAmount      = "50.00"
	nonTaxTestChannel     = "bank_transfer"
	nonTaxTestBankAccount = "collections"
	nonTaxTestUnknownCode = "missing"
	nonTaxTestBadDate     = "bad"
)

func TestValidateNonTaxOrderRequest(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	cases := []struct {
		name    string
		req     CreatePaymentOrderRequest
		want    nonTaxOrderInput
		pointer string
		reason  string
	}{
		{"valid", CreatePaymentOrderRequest{
			RevenueCode: nonTaxTestCode, PayerText: nonTaxTestPayer, Amount: nonTaxTestAmount,
		}, nonTaxOrderInput{RevenueCode: nonTaxTestCode, PayerText: nonTaxTestPayer, AmountMinor: 5000}, "", ""},
		{"unknown code", CreatePaymentOrderRequest{
			RevenueCode: nonTaxTestUnknownCode, PayerText: nonTaxTestPayer, Amount: nonTaxTestAmount,
		}, nonTaxOrderInput{}, orderRevenueCodePointer, reasonRevenueCodeUnknown},
		{"missing code", CreatePaymentOrderRequest{
			PayerText: nonTaxTestPayer, Amount: nonTaxTestAmount,
		}, nonTaxOrderInput{}, orderRevenueCodePointer, reasonRevenueCodeUnknown},
		{"missing payer text", CreatePaymentOrderRequest{
			RevenueCode: nonTaxTestCode, Amount: nonTaxTestAmount,
		}, nonTaxOrderInput{}, orderPayerTextPointer, reasonOrderFieldRequired},
		{"zero amount", CreatePaymentOrderRequest{
			RevenueCode: nonTaxTestCode, PayerText: nonTaxTestPayer, Amount: "0.00",
		}, nonTaxOrderInput{}, orderAmountPointer, reasonOrderAmountInvalid},
		{"negative amount", CreatePaymentOrderRequest{
			RevenueCode: nonTaxTestCode, PayerText: nonTaxTestPayer, Amount: "-1.00",
		}, nonTaxOrderInput{}, orderAmountPointer, reasonOrderAmountInvalid},
		{"excess scale", CreatePaymentOrderRequest{
			RevenueCode: nonTaxTestCode, PayerText: nonTaxTestPayer, Amount: "50.001",
		}, nonTaxOrderInput{}, orderAmountPointer, reasonOrderAmountInvalid},
		{"malformed amount", CreatePaymentOrderRequest{
			RevenueCode: nonTaxTestCode, PayerText: nonTaxTestPayer, Amount: nonTaxTestBadDate,
		}, nonTaxOrderInput{}, orderAmountPointer, reasonOrderAmountInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, issues := validateNonTaxOrderRequest(pack, tc.req)
			if tc.pointer == "" {
				if len(issues) != 0 || got != tc.want {
					t.Fatalf("validate = %+v, %+v; want %+v", got, issues, tc.want)
				}
				return
			}
			assertOrderIssue(t, issues, tc.pointer, tc.reason)
		})
	}
	_, issues := validateNonTaxOrderRequest(pack, CreatePaymentOrderRequest{})
	if len(issues) != 3 || issues[0].Pointer != orderRevenueCodePointer ||
		issues[1].Pointer != orderPayerTextPointer || issues[2].Pointer != orderAmountPointer {
		t.Fatalf("all missing issues = %+v", issues)
	}
}

func assertOrderIssue(t *testing.T, issues []api.FieldError, pointer, reason string) {
	t.Helper()
	if len(issues) != 1 || issues[0].Pointer != pointer || issues[0].Reason != reason {
		t.Fatalf("issues = %+v; want %s/%s", issues, pointer, reason)
	}
}

func TestValidatePayPaymentOrderRequest(t *testing.T) {
	t.Parallel()
	valid := PayPaymentOrderRequest{
		Channel: nonTaxTestChannel, BankAccount: nonTaxTestBankAccount, ValueDate: orderTestDay,
	}
	if issues := validatePayPaymentOrderRequest(valid); len(issues) != 0 {
		t.Fatalf("valid payment request issues = %+v", issues)
	}
	normalized := normalizePayPaymentOrderRequest(PayPaymentOrderRequest{
		Channel: " " + nonTaxTestChannel + " ", BankAccount: " " + nonTaxTestBankAccount + " ",
		ValueDate: " " + orderTestDay + " ",
	})
	if normalized != valid {
		t.Fatalf("normalize = %+v, want %+v", normalized, valid)
	}
	cases := []struct {
		name    string
		req     PayPaymentOrderRequest
		pointer string
		reason  string
	}{
		{"missing channel", PayPaymentOrderRequest{BankAccount: nonTaxTestBankAccount, ValueDate: orderTestDay},
			paymentChannelPointer, reasonOrderFieldRequired},
		{"missing bank", PayPaymentOrderRequest{Channel: nonTaxTestChannel, ValueDate: orderTestDay},
			paymentBankAccountPointer, reasonOrderFieldRequired},
		{"missing date", PayPaymentOrderRequest{Channel: nonTaxTestChannel, BankAccount: nonTaxTestBankAccount},
			paymentValueDatePointer, reasonOrderInvalidDate},
		{"bad date", PayPaymentOrderRequest{Channel: nonTaxTestChannel, BankAccount: nonTaxTestBankAccount, ValueDate: "2026-02-30"},
			paymentValueDatePointer, reasonOrderInvalidDate},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertOrderIssue(t, validatePayPaymentOrderRequest(tc.req), tc.pointer, tc.reason)
		})
	}
}

func TestNonTaxOrderPayable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		order     storedPaymentOrder
		today     string
		wantError bool
		reason    domain.Code
		pointer   string
	}{
		{"issued no expiry", storedPaymentOrder{Kind: PaymentOrderKindNonTax, State: PaymentOrderStateIssued},
			orderTestDay, false, "", ""},
		{"issued before expiry", storedPaymentOrder{Kind: PaymentOrderKindNonTax, State: PaymentOrderStateIssued, ValidUntil: "2026-12-16"},
			orderTestDay, false, "", ""},
		{"issued at expiry", storedPaymentOrder{Kind: PaymentOrderKindNonTax, State: PaymentOrderStateIssued, ValidUntil: orderTestDay},
			orderTestDay, true, domain.ReasonPaymentReferenceExpired, orderReferencePointer},
		{"paid order", storedPaymentOrder{Kind: PaymentOrderKindNonTax, State: PaymentOrderStatePaid},
			orderTestDay, true, domain.ReasonOrderClosed, orderStatePointer},
		{"cancelled order", storedPaymentOrder{Kind: PaymentOrderKindNonTax, State: PaymentOrderStateCancelled},
			orderTestDay, true, domain.ReasonOrderClosed, orderStatePointer},
		{"tax order", storedPaymentOrder{Kind: PaymentOrderKindComposed, State: PaymentOrderStateIssued},
			orderTestDay, true, domain.ReasonNotAllowed, orderKindPointer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := nonTaxOrderPayable(tc.order, tc.today)
			if !tc.wantError {
				if err != nil {
					t.Fatalf("payable error = %v", err)
				}
				return
			}
			assertOrderConflict(t, err, tc.reason, tc.pointer)
		})
	}
}

func assertOrderConflict(t *testing.T, err error, reason domain.Code, pointer string) {
	t.Helper()
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) || conflict.Conflict().Reason != reason ||
		conflict.Conflict().Pointer != pointer {
		t.Fatalf("conflict = %v; want %s at %s", err, reason, pointer)
	}
}

func TestNonTaxRevenueCodeIssue(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	if err := nonTaxRevenueCodeIssue(pack, nonTaxTestCode); err != nil {
		t.Fatalf("configured code = %v", err)
	}
	err := nonTaxRevenueCodeIssue(pack, nonTaxTestUnknownCode)
	var validation *paymentOrderValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
		validation.Issues[0].Pointer != orderRevenueCodePointer ||
		validation.Issues[0].Reason != reasonRevenueCodeUnknown {
		t.Fatalf("unknown code = %v", err)
	}
}

func TestNonTaxPaymentEvidence(t *testing.T) {
	t.Parallel()
	pack := orderTestPack(t)
	order := storedPaymentOrder{
		Reference: orderTestReference, Kind: PaymentOrderKindNonTax,
		State: PaymentOrderStateIssued, Currency: liabilityTestCurrency,
		AmountMinor: 5000, RevenueCode: nonTaxTestCode, PayerText: nonTaxTestPayer,
		OpenByComponent: []byte(`{}`),
	}
	req := PayPaymentOrderRequest{
		Channel: nonTaxTestChannel, BankAccount: nonTaxTestBankAccount, ValueDate: orderTestDay,
	}
	payload, err := nonTaxPaymentEvidence(pack, order, req)
	if err != nil {
		t.Fatalf("evidence = %v", err)
	}
	if payload.SchemaID != SchemaPaymentCleared || payload.SchemaVersion != 1 ||
		payload.PaymentReference != orderTestReference || payload.Amount != nonTaxTestAmount ||
		payload.Currency != liabilityTestCurrency || payload.ValueDate != req.ValueDate ||
		payload.Channel != req.Channel || payload.BankAccount != req.BankAccount ||
		payload.PayerText != order.PayerText || payload.Target == nil ||
		payload.Target.Purpose != paymentcontract.PurposeNonTax ||
		payload.Target.RevenueCode != order.RevenueCode || payload.Subject() != order.Reference {
		t.Fatalf("payload = %+v", payload)
	}
	assertOrderEvidenceIssue(t, pack, order, PayPaymentOrderRequest{
		BankAccount: nonTaxTestBankAccount, ValueDate: orderTestDay,
	}, paymentChannelPointer, reasonOrderFieldRequired)
	assertOrderEvidenceIssue(t, pack, order, PayPaymentOrderRequest{
		Channel: nonTaxTestChannel, BankAccount: nonTaxTestBankAccount, ValueDate: nonTaxTestBadDate,
	}, paymentValueDatePointer, "date_invalid")
	badAmount := order
	badAmount.AmountMinor = 0
	assertOrderEvidenceIssue(t, pack, badAmount, req, orderAmountPointer, "amount_scale_invalid")
	badPack := *pack
	badPack.FractionalDigits = -1
	if _, err := nonTaxPaymentEvidence(&badPack, order, req); err == nil {
		t.Fatal("invalid pack scale accepted")
	}
	for i := range pack.Payments.Channels {
		if pack.Payments.Channels[i].Code == nonTaxTestChannel {
			pack.Payments.Channels[i].SunsetDay = "2026-12-14"
		}
	}
	untargeted, err := nonTaxPaymentEvidence(pack, order, req)
	if err != nil || untargeted.Target != nil || untargeted.Subject() != order.Reference {
		t.Fatalf("out-of-effect channel evidence = %+v, %v", untargeted, err)
	}
}

func assertOrderEvidenceIssue(t *testing.T, pack *countrypack.Pack, order storedPaymentOrder,
	req PayPaymentOrderRequest, pointer, reason string,
) {
	t.Helper()
	_, err := nonTaxPaymentEvidence(pack, order, req)
	var validation *paymentOrderValidationError
	if !errors.As(err, &validation) || len(validation.Issues) == 0 {
		t.Fatalf("evidence error = %v, want issue %s/%s", err, pointer, reason)
	}
	found := false
	for _, issue := range validation.Issues {
		if issue.Pointer == pointer && issue.Reason == reason {
			found = true
		}
	}
	if !found {
		t.Fatalf("evidence issues = %+v, want %s/%s", validation.Issues, pointer, reason)
	}
}

func TestNonTaxOrderChangedFields(t *testing.T) {
	t.Parallel()
	fields := paymentOrderChangedFields(storedPaymentOrder{
		Kind: PaymentOrderKindNonTax, RevenueCode: nonTaxTestCode, PayerText: nonTaxTestPayer,
	}, nil)
	want := []string{"kind", paymentOrderFieldState, paymentOrderFieldAmount, "valid_from", "revenue_code", "payer_text"}
	if !reflect.DeepEqual(fields, want) {
		t.Fatalf("changed fields = %v, want %v", fields, want)
	}
}
