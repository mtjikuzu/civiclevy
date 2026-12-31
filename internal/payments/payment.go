package payments

import (
	"crypto/rand"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Payment API path and lifecycle vocabulary.
const (
	PaymentPath                = "/api/v1/payments/{payment}"
	ParityChecksPath           = "/api/v1/payment-parity-checks/{day}"
	PaymentCancellationPath    = PaymentPath + "/cancellation"
	PaymentProblemReportPath   = PaymentPath + "/problem-reports"
	PaymentStateReceived       = "received"
	PaymentStateCleared        = "cleared"
	PaymentStateCancelled      = "cancelled"
	PaymentStateReturnReported = "return_reported"
	PaymentStateReversed       = "reversed"

	paymentTargetKind            = "payment"
	paymentPurpose               = "payment"
	paymentReceivedAction        = "payment_received"
	paymentClearedAction         = "payment_cleared"
	paymentReturnReportedAction  = "payment_return_reported"
	paymentReversedHistoryAction = "payment_reversed"
	paymentReturnClearedAction   = "payment_return_cleared"
	paymentReferencePrefix       = "payment-"

	paymentIdentityProvider = "provider"
	paymentIdentityBank     = "bank_account"
	paymentFieldBankAccount = paymentIdentityBank
	paymentFieldValueOn     = "value_on"
	paymentFieldState       = fieldState
	paymentFieldAmount      = paymentOrderFieldAmount
)

// Payment validation pointers and reasons.
const (
	paymentAmountPointer       = "/amount"
	paymentValueOnPointer      = "/value_on"
	paymentChannelPointer      = "/channel"
	paymentBankAccountPointer  = "/bank_account"
	paymentPayerPointer        = "/payer_reference"
	paymentProviderPointer     = "/provider"
	paymentProviderRefPointer  = "/provider_reference"
	paymentEntryRefPointer     = "/entry_reference"
	paymentReasonAmountInvalid = "amount_invalid"
	paymentReasonValueFuture   = "value_day_in_future"
	paymentReasonInvalidDate   = "invalid_date"
	paymentReasonRequired      = "required"
	paymentReasonInvalid       = "invalid"
	paymentIdentityDetail      = "Supply a provider and its reference, or a bank account entry reference."
	paymentConflictDetail      = "The same payment identity was already recorded with different content."
	paymentInvalidAmountDetail = "Supply a positive amount at the pack scale."
	paymentInvalidDateDetail   = "Use a valid YYYY-MM-DD date."
	paymentFutureDateDetail    = "The value day cannot be after today."
)

// RecordPaymentRequest is the intake-neutral command to record one payment.
type RecordPaymentRequest struct {
	Channel           string `json:"channel"`
	BankAccount       string `json:"bank_account"`
	ValueOn           string `json:"value_on"`
	Amount            string `json:"amount"`
	PayerReference    string `json:"payer_reference"`
	PaymentReference  string `json:"payment_reference,omitempty"`
	Provider          string `json:"provider,omitempty"`
	ProviderReference string `json:"provider_reference,omitempty"`
	EntryReference    string `json:"entry_reference,omitempty"`
	Cleared           bool   `json:"cleared,omitempty"`
}

// Payment is one recorded payment and the arrival identity it carries.
type Payment struct {
	Reference         string        `json:"reference"`
	PaymentReference  string        `json:"payment_reference"`
	State             string        `json:"state"`
	Channel           string        `json:"channel"`
	BankAccount       string        `json:"bank_account"`
	ValueOn           string        `json:"value_on"`
	Amount            string        `json:"amount"`
	Currency          string        `json:"currency"`
	PayerReference    string        `json:"payer_reference"`
	Provider          string        `json:"provider"`
	ProviderReference string        `json:"provider_reference"`
	EntryReference    string        `json:"entry_reference"`
	Parts             []PaymentPart `json:"parts"`
	Revision          int           `json:"revision"`
	CreatedAt         time.Time     `json:"created_at"`
	UpdatedAt         time.Time     `json:"updated_at"`
}

type paymentIdentity struct {
	Kind              string
	Provider          string
	ProviderReference string
	BankAccount       string
	EntryReference    string
}

func (id paymentIdentity) lockKey() string {
	if id.Kind == paymentIdentityProvider {
		return paymentIdentityProvider + "\x1f" + id.Provider + "\x1f" + id.ProviderReference
	}
	return paymentIdentityBank + "\x1f" + id.BankAccount + "\x1f" + id.EntryReference
}

func (id paymentIdentity) conflictPointer() string {
	if id.Kind == paymentIdentityProvider {
		return paymentProviderRefPointer
	}
	return paymentEntryRefPointer
}

type paymentValue struct {
	Channel          string
	BankAccount      string
	ValueOn          string
	PayerReference   string
	PayerNumber      string
	PaymentReference string
	Currency         string
	PackVersion      string
	AmountMinor      int64
	FractionalDigits int
	Identity         paymentIdentity
}

func normalizeRecordPayment(req RecordPaymentRequest) RecordPaymentRequest {
	req.Channel = strings.TrimSpace(req.Channel)
	req.BankAccount = strings.TrimSpace(req.BankAccount)
	req.ValueOn = strings.TrimSpace(req.ValueOn)
	req.Amount = strings.TrimSpace(req.Amount)
	req.PayerReference = strings.TrimSpace(req.PayerReference)
	req.PaymentReference = strings.TrimSpace(req.PaymentReference)
	req.Provider = strings.TrimSpace(req.Provider)
	req.ProviderReference = strings.TrimSpace(req.ProviderReference)
	req.EntryReference = strings.TrimSpace(req.EntryReference)
	return req
}

func paymentValueFor(pack *countrypack.Pack, today string, req RecordPaymentRequest) (paymentValue, []api.FieldError) {
	req = normalizeRecordPayment(req)
	issues := paymentRequiredIssues(req)
	amountMinor, amountIssue := paymentAmount(pack, req.Amount)
	if amountIssue != nil {
		issues = append(issues, *amountIssue)
	}
	issues = append(issues, paymentValueDayIssues(req.ValueOn, today)...)
	identity, identityIssues := paymentIdentityFor(req)
	issues = append(issues, identityIssues...)
	if len(issues) > 0 {
		return paymentValue{}, issues
	}
	return paymentValue{
		Channel: req.Channel, BankAccount: req.BankAccount, ValueOn: req.ValueOn,
		PayerReference: req.PayerReference, PaymentReference: req.PaymentReference,
		Currency: pack.Currency, PackVersion: pack.Edition, AmountMinor: amountMinor,
		FractionalDigits: pack.FractionalDigits, Identity: identity,
	}, nil
}

func paymentRequiredIssues(req RecordPaymentRequest) []api.FieldError {
	var issues []api.FieldError
	for _, check := range []struct {
		pointer, value, detail string
	}{
		{paymentChannelPointer, req.Channel, "Supply the payment channel."},
		{paymentBankAccountPointer, req.BankAccount, "Supply the settlement bank account."},
		{paymentPayerPointer, req.PayerReference, "Supply the payer reference."},
	} {
		if check.value == "" {
			issues = append(issues, api.FieldError{
				Pointer: check.pointer, Reason: paymentReasonRequired, Detail: check.detail,
			})
		}
	}
	return issues
}

func paymentAmount(pack *countrypack.Pack, raw string) (int64, *api.FieldError) {
	money, err := pack.Money(raw)
	if err != nil || money.MinorUnits() <= 0 {
		return 0, &api.FieldError{
			Pointer: paymentAmountPointer, Reason: paymentReasonAmountInvalid,
			Detail: paymentInvalidAmountDetail,
		}
	}
	return money.MinorUnits(), nil
}

func paymentValueDayIssues(day, today string) []api.FieldError {
	if !validPaymentDay(day) {
		return []api.FieldError{{
			Pointer: paymentValueOnPointer, Reason: paymentReasonInvalidDate,
			Detail: paymentInvalidDateDetail,
		}}
	}
	if day > today {
		return []api.FieldError{{
			Pointer: paymentValueOnPointer, Reason: paymentReasonValueFuture,
			Detail: paymentFutureDateDetail,
		}}
	}
	return nil
}

func validPaymentDay(day string) bool {
	parsed, err := time.Parse(time.DateOnly, day)
	return err == nil && parsed.Format(time.DateOnly) == day
}

func paymentIdentityFor(req RecordPaymentRequest) (paymentIdentity, []api.FieldError) {
	providerPresent := req.Provider != "" || req.ProviderReference != ""
	entryPresent := req.EntryReference != ""
	switch {
	case providerPresent && entryPresent:
		return paymentIdentity{}, []api.FieldError{{
			Pointer: paymentEntryRefPointer, Reason: paymentReasonInvalid,
			Detail: "Use either a provider reference or a bank entry reference, not both.",
		}}
	case providerPresent:
		return paymentProviderIdentity(req)
	case entryPresent:
		return paymentIdentity{
			Kind: paymentIdentityBank, BankAccount: req.BankAccount, EntryReference: req.EntryReference,
		}, nil
	default:
		return paymentIdentity{}, []api.FieldError{{
			Pointer: paymentProviderRefPointer, Reason: paymentReasonRequired,
			Detail: paymentIdentityDetail,
		}}
	}
}

func paymentProviderIdentity(req RecordPaymentRequest) (paymentIdentity, []api.FieldError) {
	var issues []api.FieldError
	if req.Provider == "" {
		issues = append(issues, api.FieldError{
			Pointer: paymentProviderPointer, Reason: paymentReasonRequired,
			Detail: "Supply the provider.",
		})
	}
	if req.ProviderReference == "" {
		issues = append(issues, api.FieldError{
			Pointer: paymentProviderRefPointer, Reason: paymentReasonRequired,
			Detail: "Supply the provider reference.",
		})
	}
	if len(issues) > 0 {
		return paymentIdentity{}, issues
	}
	return paymentIdentity{
		Kind: paymentIdentityProvider, Provider: req.Provider,
		ProviderReference: req.ProviderReference,
	}, nil
}

func newPaymentReference() string {
	return paymentReferencePrefix + strings.ToLower(rand.Text())
}

func paymentView(row storedPayment) (Payment, error) {
	money, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.AmountMinor)
	if err != nil {
		return Payment{}, err
	}
	parts, err := paymentPartViews(row)
	if err != nil {
		return Payment{}, err
	}
	return Payment{
		Reference: row.Reference, PaymentReference: row.PaymentReference,
		State: row.State, Channel: row.Channel,
		BankAccount: row.BankAccount, ValueOn: row.ValueOn, Amount: money.String(),
		Currency: row.Currency, PayerReference: row.PayerReference,
		Provider: row.Part.Provider, ProviderReference: row.Part.ProviderReference,
		EntryReference: row.Part.EntryReference, Parts: parts, Revision: row.Revision,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}, nil
}

func (row storedPayment) matches(value paymentValue) bool {
	return row.Channel == value.Channel &&
		row.BankAccount == value.BankAccount &&
		row.ValueOn == value.ValueOn &&
		row.AmountMinor == value.AmountMinor &&
		row.Currency == value.Currency &&
		row.PayerReference == value.PayerReference &&
		row.PaymentReference == value.PaymentReference &&
		row.Part.matches(value.Identity)
}

func (part storedPaymentPart) matches(identity paymentIdentity) bool {
	if part.Kind != identity.Kind {
		return false
	}
	if identity.Kind == paymentIdentityProvider {
		return part.Provider == identity.Provider &&
			part.ProviderReference == identity.ProviderReference
	}
	return part.BankAccount == identity.BankAccount &&
		part.EntryReference == identity.EntryReference
}

func paymentChangedFields(identity paymentIdentity) []string {
	fields := []string{
		paymentFieldState, "channel", paymentFieldBankAccount, paymentFieldValueOn,
		paymentFieldAmount, "payer_reference", "payment_reference",
	}
	if identity.Kind == paymentIdentityProvider {
		return append(fields, "provider", "provider_reference")
	}
	return append(fields, "entry_reference")
}
