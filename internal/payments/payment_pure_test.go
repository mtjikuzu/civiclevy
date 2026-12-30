package payments

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	paymentTestChannel   = "bank_transfer"
	paymentTestBank      = "collections"
	paymentTestBankRef   = "E-001"
	paymentTestProvider  = "example_card"
	paymentTestProvRef   = "provider-1"
	paymentTestPayer     = "Example payer"
	paymentTestAmount    = "125.25"
	paymentTestDay       = "2026-12-15"
	paymentTestFutureDay = "2026-12-16"
	paymentTestOther     = "other"
)

func paymentTestPack(t *testing.T) (*countrypack.Pack, clock.Clock) {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return pack, c
}

func bankPaymentRequest() RecordPaymentRequest {
	return RecordPaymentRequest{
		Channel: paymentTestChannel, BankAccount: paymentTestBank,
		ValueOn: paymentTestDay, Amount: paymentTestAmount,
		PayerReference: paymentTestPayer, EntryReference: paymentTestBankRef,
	}
}

func providerPaymentRequest() RecordPaymentRequest {
	req := bankPaymentRequest()
	req.Provider = paymentTestProvider
	req.ProviderReference = paymentTestProvRef
	req.EntryReference = ""
	return req
}

func TestPaymentValueForValidIdentities(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	cases := []struct {
		name string
		req  RecordPaymentRequest
		want string
	}{
		{"bank entry", RecordPaymentRequest{
			Channel: " " + paymentTestChannel + " ", BankAccount: " " + paymentTestBank + " ",
			ValueOn: " " + paymentTestDay + " ", Amount: " " + paymentTestAmount + " ",
			PayerReference: " " + paymentTestPayer + " ", EntryReference: " " + paymentTestBankRef + " ",
		}, paymentIdentityBank},
		{"provider callback", providerPaymentRequest(), paymentIdentityProvider},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			value, issues := paymentValueFor(pack, paymentTestDay, tc.req)
			if len(issues) != 0 || value.Identity.Kind != tc.want ||
				value.Channel != paymentTestChannel || value.BankAccount != paymentTestBank ||
				value.AmountMinor != 12525 || value.Currency != pack.Currency ||
				value.ValueOn != paymentTestDay || value.PayerReference != paymentTestPayer {
				t.Fatalf("value = %+v issues = %+v", value, issues)
			}
		})
	}
}

func TestPaymentValueForIssues(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	cases := []struct {
		name    string
		mutate  func(*RecordPaymentRequest)
		pointer string
		reason  string
	}{
		{"zero amount", func(r *RecordPaymentRequest) { r.Amount = "0.00" }, paymentAmountPointer, paymentReasonAmountInvalid},
		{"negative amount", func(r *RecordPaymentRequest) { r.Amount = "-1.00" }, paymentAmountPointer, paymentReasonAmountInvalid},
		{"scale amount", func(r *RecordPaymentRequest) { r.Amount = "1.001" }, paymentAmountPointer, paymentReasonAmountInvalid},
		{"bad amount", func(r *RecordPaymentRequest) { r.Amount = "abc" }, paymentAmountPointer, paymentReasonAmountInvalid},
		{"bad date", func(r *RecordPaymentRequest) { r.ValueOn = "15/12/2026" }, paymentValueOnPointer, paymentReasonInvalidDate},
		{"future date", func(r *RecordPaymentRequest) { r.ValueOn = paymentTestFutureDay }, paymentValueOnPointer, paymentReasonValueFuture},
		{"missing channel", func(r *RecordPaymentRequest) { r.Channel = " " }, paymentChannelPointer, paymentReasonRequired},
		{"missing bank account", func(r *RecordPaymentRequest) { r.BankAccount = "" }, paymentBankAccountPointer, paymentReasonRequired},
		{"missing payer", func(r *RecordPaymentRequest) { r.PayerReference = "" }, paymentPayerPointer, paymentReasonRequired},
		{"missing identity", func(r *RecordPaymentRequest) { r.EntryReference = "" }, paymentProviderRefPointer, paymentReasonRequired},
		{"provider without name", func(r *RecordPaymentRequest) {
			r.EntryReference = ""
			r.ProviderReference = paymentTestProvRef
		}, paymentProviderPointer, paymentReasonRequired},
		{"provider without reference", func(r *RecordPaymentRequest) {
			r.EntryReference = ""
			r.Provider = paymentTestProvider
		}, paymentProviderRefPointer, paymentReasonRequired},
		{"both identities", func(r *RecordPaymentRequest) {
			r.Provider = paymentTestProvider
			r.ProviderReference = paymentTestProvRef
		}, paymentEntryRefPointer, paymentReasonInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := bankPaymentRequest()
			tc.mutate(&req)
			_, issues := paymentValueFor(pack, paymentTestDay, req)
			assertPaymentIssue(t, issues, tc.pointer, tc.reason)
		})
	}
}

func assertPaymentIssue(t *testing.T, issues []api.FieldError, pointer, reason string) {
	t.Helper()
	if len(issues) != 1 || issues[0].Pointer != pointer || issues[0].Reason != reason {
		t.Fatalf("issues = %+v, want %s at %s", issues, reason, pointer)
	}
}

func TestPaymentIdentityHelpers(t *testing.T) {
	t.Parallel()
	bank := paymentIdentity{Kind: paymentIdentityBank, BankAccount: "a", EntryReference: "1"}
	provider := paymentIdentity{Kind: paymentIdentityProvider, Provider: "p", ProviderReference: "2"}
	if bank.lockKey() == provider.lockKey() || !strings.Contains(bank.lockKey(), "a") {
		t.Fatalf("identity keys = %q / %q", bank.lockKey(), provider.lockKey())
	}
	if bank.conflictPointer() != paymentEntryRefPointer ||
		provider.conflictPointer() != paymentProviderRefPointer {
		t.Fatalf("conflict pointers = %q / %q", bank.conflictPointer(), provider.conflictPointer())
	}
	if fields := paymentChangedFields(provider); len(fields) != 9 || fields[6] != "payment_reference" ||
		fields[7] != "provider" {
		t.Fatalf("provider fields = %v", fields)
	}
	if fields := paymentChangedFields(bank); len(fields) != 8 || fields[6] != "payment_reference" ||
		fields[7] != "entry_reference" {
		t.Fatalf("bank fields = %v", fields)
	}
	if ref := newPaymentReference(); !strings.HasPrefix(ref, paymentReferencePrefix) ||
		len(ref) <= len(paymentReferencePrefix) {
		t.Fatalf("reference = %q", ref)
	}
}

func TestPaymentViewAndContentMatch(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	value, issues := paymentValueFor(pack, paymentTestDay, providerPaymentRequest())
	if len(issues) != 0 {
		t.Fatalf("value issues = %+v", issues)
	}
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	row := storedPayment{
		Reference: "payment-1", State: PaymentStateReceived, Channel: value.Channel,
		BankAccount: value.BankAccount, ValueOn: value.ValueOn, AmountMinor: value.AmountMinor,
		Currency: value.Currency, FractionalDigits: value.FractionalDigits,
		PayerReference: value.PayerReference, PackVersion: value.PackVersion,
		Revision: 1, CreatedAt: at, UpdatedAt: at,
		Part: paymentPartFor("payment-1", value, at),
	}
	view, err := paymentView(row)
	if err != nil || view.Amount != paymentTestAmount || view.Provider != paymentTestProvider ||
		view.ProviderReference != paymentTestProvRef || view.EntryReference != "" ||
		!row.matches(value) {
		t.Fatalf("view = %+v err=%v matches=%t", view, err, row.matches(value))
	}
	assertPaymentMismatch(t, row, value)
	broken := row
	broken.Currency = ""
	if _, err := paymentView(broken); err == nil {
		t.Fatal("invalid currency rendered")
	}
}

func assertPaymentMismatch(t *testing.T, row storedPayment, value paymentValue) {
	t.Helper()
	mutations := []func(*storedPayment){
		func(r *storedPayment) { r.Channel = paymentTestOther },
		func(r *storedPayment) { r.BankAccount = paymentTestOther },
		func(r *storedPayment) { r.ValueOn = "2026-12-14" },
		func(r *storedPayment) { r.AmountMinor++ },
		func(r *storedPayment) { r.Currency = paymentTestOther },
		func(r *storedPayment) { r.PayerReference = paymentTestOther },
		func(r *storedPayment) { r.PaymentReference = paymentTestOther },
		func(r *storedPayment) { r.Part.Provider = paymentTestOther },
		func(r *storedPayment) { r.Part.ProviderReference = paymentTestOther },
		func(r *storedPayment) { r.Part.Kind = paymentIdentityBank },
	}
	for _, mutate := range mutations {
		changed := row
		mutate(&changed)
		if changed.matches(value) {
			t.Fatalf("changed row %+v still matched", changed)
		}
	}
}

func TestPaymentBankPartMatch(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	value, issues := paymentValueFor(pack, paymentTestDay, bankPaymentRequest())
	if len(issues) != 0 {
		t.Fatalf("value issues = %+v", issues)
	}
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	part := paymentPartFor("payment-1", value, at)
	if part.Kind != paymentIdentityBank || part.BankAccount != paymentTestBank ||
		part.EntryReference != paymentTestBankRef || part.Provider != "" {
		t.Fatalf("bank part = %+v", part)
	}
	if !part.matches(value.Identity) {
		t.Fatal("bank identity did not match its part")
	}
	part.EntryReference = paymentTestOther
	if part.matches(value.Identity) {
		t.Fatal("changed bank entry reference still matched")
	}
}

func TestPaymentServiceUnavailable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		svc  *PaymentService
	}{
		{"nil receiver", nil},
		{"empty", &PaymentService{}},
		{"missing store", &PaymentService{pack: &countrypack.Pack{}, clock: clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)), writer: nil}},
	}
	req := bankPaymentRequest()
	for _, tc := range cases {
		if _, err := tc.svc.Record(t.Context(), auth.Principal{}, "req", req); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s record = %v", tc.name, err)
		}
		if _, err := tc.svc.Get(t.Context(), auth.Principal{}, "req", "payment-1"); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s read = %v", tc.name, err)
		}
		if _, err := tc.svc.Cancel(t.Context(), auth.Principal{}, "req", "payment-1",
			PaymentCancellationRequest{Reason: "Duplicate intake"}); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s cancel = %v", tc.name, err)
		}
	}
}
