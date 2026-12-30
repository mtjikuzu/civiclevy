package payments

import (
	"errors"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// CounterPaymentsPath records a received counter payment at an open cashier
// session when the country pack enables the cash office.
const CounterPaymentsPath = "/api/v1/counter-payments"

const (
	counterPaymentSessionPointer     = "/session"
	counterPaymentModePointer        = cashOfficeModePointer
	counterPaymentAmountPointer      = cashOfficeAmountPointer
	counterPaymentReferencePointer   = paymentReferencePointer
	counterPaymentCashOnHandPurpose  = "cash_on_hand"
	counterPaymentProvider           = "counter"
	counterPaymentSessionRequiredMsg = "Supply the till session reference."
	counterPaymentModeUnknownMsg     = "Choose a cash office mode configured by the pack."
	counterPaymentModeSunsetMsg      = "The cash office mode is past its sunset day."
	counterPaymentAmountInvalidMsg   = "Supply a positive amount at the pack scale."
	counterPaymentTillNotOpenMsg     = "The till session is not open."
	counterPaymentChequeBlockedMsg   = "The cashier has reached the cheque strike limit."
)

// CounterPaymentRequest records a counter payment at an open till session.
// A cheque payment also supplies its drawer, drawer bank, number, kind and
// maturity day so the cheque joins the deposit slip.
type CounterPaymentRequest struct {
	Session      string `json:"session"`
	Mode         string `json:"mode"`
	Amount       string `json:"amount"`
	Reference    string `json:"reference"`
	Drawer       string `json:"drawer,omitempty"`
	DrawerBank   string `json:"drawer_bank,omitempty"`
	ChequeNumber string `json:"cheque_number,omitempty"`
	Kind         string `json:"kind,omitempty"`
	MaturityDay  string `json:"maturity_day,omitempty"`
}

// CounterPayment is the recorded counter payment returned by the handler.
type CounterPayment struct {
	Reference        string    `json:"reference"`
	Session          string    `json:"session"`
	Mode             string    `json:"mode"`
	PaymentReference string    `json:"payment_reference"`
	Amount           string    `json:"amount"`
	Currency         string    `json:"currency"`
	State            string    `json:"state"`
	RecordedAt       time.Time `json:"recorded_at"`
}

type counterPaymentValue struct {
	Session          string
	Mode             string
	Amount           string
	Reference        string
	Day              string
	Currency         string
	PackVersion      string
	AmountMinor      int64
	FractionalDigits int
	Cheque           chequeValue
	ChequePresent    bool
}

func normalizeCounterPaymentRequest(req CounterPaymentRequest) CounterPaymentRequest {
	req.Session = strings.TrimSpace(req.Session)
	req.Mode = strings.TrimSpace(req.Mode)
	req.Amount = strings.TrimSpace(req.Amount)
	req.Reference = strings.TrimSpace(req.Reference)
	req.Drawer = strings.TrimSpace(req.Drawer)
	req.DrawerBank = strings.TrimSpace(req.DrawerBank)
	req.ChequeNumber = strings.TrimSpace(req.ChequeNumber)
	req.Kind = strings.TrimSpace(req.Kind)
	req.MaturityDay = strings.TrimSpace(req.MaturityDay)
	return req
}

func counterPaymentValueFor(pack *countrypack.Pack, day string,
	req CounterPaymentRequest,
) (counterPaymentValue, []api.FieldError, error) {
	req = normalizeCounterPaymentRequest(req)
	if _, ok := pack.CashOfficeModeSunsetDay(req.Mode); ok &&
		pack.CashOfficeModePastSunset(req.Mode, day) {
		return counterPaymentValue{}, nil, domain.NewConflict(domain.ReasonModeSunset,
			counterPaymentModePointer, counterPaymentModeSunsetMsg)
	}
	issues := counterPaymentIssues(pack, req)
	if len(issues) > 0 {
		return counterPaymentValue{}, issues, nil
	}
	money, _ := pack.Money(req.Amount)
	return counterPaymentValue{
		Session: req.Session, Mode: req.Mode, Amount: money.String(),
		Reference: req.Reference, Day: day, Currency: pack.Currency,
		PackVersion: pack.Edition, AmountMinor: money.MinorUnits(),
		FractionalDigits: pack.FractionalDigits, Cheque: chequeValueFor(req),
		ChequePresent: chequeDetailsPresent(req),
	}, nil, nil
}

func counterPaymentIssues(pack *countrypack.Pack, req CounterPaymentRequest) []api.FieldError {
	var issues []api.FieldError
	if req.Session == "" {
		issues = append(issues, counterPaymentIssue(counterPaymentSessionPointer,
			paymentReasonRequired, counterPaymentSessionRequiredMsg))
	}
	issues = append(issues, counterPaymentModeIssues(pack, req.Mode)...)
	if money, err := pack.Money(req.Amount); err != nil || money.MinorUnits() <= 0 {
		issues = append(issues, counterPaymentIssue(counterPaymentAmountPointer,
			reasonCashOfficeAmount, counterPaymentAmountInvalidMsg))
	}
	if !paymentReferenceValid(pack, req.Reference) {
		issues = append(issues, counterPaymentIssue(counterPaymentReferencePointer,
			reasonPaymentReferenceInvalid, paymentReferenceInvalidDetail))
	}
	if req.Mode == countrypack.CashOfficeModeCheque && chequeDetailsPresent(req) {
		issues = append(issues, chequeIssues(req)...)
	}
	return issues
}

func counterPaymentModeIssues(pack *countrypack.Pack, mode string) []api.FieldError {
	if _, ok := pack.CashOfficeModeSunsetDay(mode); ok {
		return nil
	}
	return []api.FieldError{counterPaymentIssue(counterPaymentModePointer,
		reasonCashOfficeMode, counterPaymentModeUnknownMsg)}
}

func counterPaymentIssue(pointer, reason, detail string) api.FieldError {
	return api.FieldError{Pointer: pointer, Reason: reason, Detail: detail}
}

func counterPaymentBankAccount(pack *countrypack.Pack, mode string) (string, error) {
	if pack == nil {
		return "", domain.ErrUnavailable
	}
	if mode == countrypack.CashOfficeModeCheque {
		for _, channel := range pack.Payments.Channels {
			if channel.Kind == countrypack.PaymentChannelCheque && channel.BankAccount != "" {
				return channel.BankAccount, nil
			}
		}
	}
	for _, account := range pack.Accounting.BankAccounts {
		if account.Purpose == counterPaymentCashOnHandPurpose {
			return account.Code, nil
		}
	}
	return "", domain.ErrUnavailable
}

func addExpectedCash(pack *countrypack.Pack, current, amount string) (string, error) {
	if pack == nil {
		return "", domain.ErrUnavailable
	}
	currentMoney, err := pack.Money(current)
	if err != nil {
		return "", err
	}
	delta, err := pack.Money(amount)
	if err != nil {
		return "", err
	}
	total, err := currentMoney.Add(delta)
	if err != nil {
		return "", err
	}
	return total.String(), nil
}

func chequeStrikeWindowStart(day string, windowDays int) (string, error) {
	if windowDays < 1 {
		return "", errors.New("cheque strike window must be positive")
	}
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return "", err
	}
	return parsed.AddDate(0, 0, -(windowDays - 1)).Format(time.DateOnly), nil
}

func chequeStrikesBlock(strikes, limit int) bool {
	return limit > 0 && strikes >= limit
}

func counterPaymentView(value counterPaymentValue, reference string, at time.Time) CounterPayment {
	return CounterPayment{
		Reference: reference, Session: value.Session, Mode: value.Mode,
		PaymentReference: value.Reference, Amount: value.Amount,
		Currency: value.Currency, State: PaymentStateReceived, RecordedAt: at,
	}
}
