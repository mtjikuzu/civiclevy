package payments

import (
	"crypto/rand"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Cheque API paths and lifecycle vocabulary.
const (
	ChequesPath = "/api/v1/cheques"
	ChequePath  = "/api/v1/cheques/{cheque}"

	chequePathParam                = "cheque"
	chequeTargetKind               = "cheque"
	chequePurpose                  = "cheque"
	chequeReceivedAction           = "cheque_received"
	chequeDepositedAction          = "cheque_deposited"
	chequeClearedAction            = "cheque_cleared"
	chequeReferencePrefix          = "cheque-"
	chequeNumberPointer            = "/cheque_number"
	chequeDrawerPointer            = "/drawer"
	chequeDrawerBankPointer        = "/drawer_bank"
	chequeKindPointer              = "/kind"
	chequeMaturityDayPointer       = "/maturity_day"
	chequeStatePointer             = "/state"
	chequeInvalidStateDetail       = "The cheque cannot make that transition."
	chequeNumberInvalidDetail      = "Supply a valid cheque number."
	chequeDrawerRequiredDetail     = "Supply the cheque drawer."
	chequeDrawerBankRequiredDetail = "Supply the drawer bank."
	chequeKindRequiredDetail       = "Supply the cheque kind."
	chequeMaturityDayInvalidDetail = "Use a valid YYYY-MM-DD maturity day."
)

// ChequeState is the lifecycle state of one registered cheque.
type ChequeState string

// Cheque register states.
const (
	ChequeStateReceived  ChequeState = "received"
	ChequeStateDeposited ChequeState = "deposited"
	ChequeStateCleared   ChequeState = "cleared"
)

// ChequeTransitions lists every legal cheque state move. A cheque starts
// received, becomes deposited when it joins a deposit slip, and clears once
// the matching job finds the bank line that presents it.
var ChequeTransitions = map[ChequeState][]ChequeState{
	ChequeStateReceived:  {ChequeStateDeposited},
	ChequeStateDeposited: {ChequeStateCleared},
}

// Transition reports whether the cheque may move to next and returns the
// history action to record, or an invalid_state conflict.
func (s ChequeState) Transition(next ChequeState) (string, error) {
	for _, allowed := range ChequeTransitions[s] {
		if allowed == next {
			return chequeTransitionAction(next), nil
		}
	}
	return "", domain.NewConflict(domain.ReasonInvalidState, chequeStatePointer,
		chequeInvalidStateDetail)
}

func chequeTransitionAction(next ChequeState) string {
	if next == ChequeStateCleared {
		return chequeClearedAction
	}
	return chequeDepositedAction
}

// Cheque is one registered cheque and the payment it settles.
type Cheque struct {
	Reference        string    `json:"reference"`
	Payment          string    `json:"payment"`
	PaymentReference string    `json:"payment_reference"`
	Amount           string    `json:"amount"`
	Currency         string    `json:"currency"`
	Drawer           string    `json:"drawer"`
	DrawerBank       string    `json:"drawer_bank"`
	ChequeNumber     string    `json:"cheque_number"`
	Kind             string    `json:"kind"`
	MaturityDay      string    `json:"maturity_day"`
	State            string    `json:"state"`
	Revision         int       `json:"revision"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type chequeValue struct {
	Drawer       string
	DrawerBank   string
	ChequeNumber string
	Kind         string
	MaturityDay  string
}

type storedCheque struct {
	Reference    string
	Payment      string
	Drawer       string
	DrawerBank   string
	ChequeNumber string
	Kind         string
	MaturityDay  string
	State        string
	Revision     int
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func newChequeReference() string {
	return chequeReferencePrefix + strings.ToLower(rand.Text())
}

func validChequeNumber(raw string) bool {
	if raw == "" {
		return false
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func chequeIssues(req CounterPaymentRequest) []api.FieldError {
	var issues []api.FieldError
	if !validChequeNumber(req.ChequeNumber) {
		issues = append(issues, api.FieldError{
			Pointer: chequeNumberPointer, Reason: string(domain.ReasonChequeNumberInvalid),
			Detail: chequeNumberInvalidDetail,
		})
	}
	if req.Drawer == "" {
		issues = append(issues, api.FieldError{
			Pointer: chequeDrawerPointer, Reason: paymentReasonRequired,
			Detail: chequeDrawerRequiredDetail,
		})
	}
	if req.DrawerBank == "" {
		issues = append(issues, api.FieldError{
			Pointer: chequeDrawerBankPointer, Reason: paymentReasonRequired,
			Detail: chequeDrawerBankRequiredDetail,
		})
	}
	if req.Kind == "" {
		issues = append(issues, api.FieldError{
			Pointer: chequeKindPointer, Reason: paymentReasonRequired,
			Detail: chequeKindRequiredDetail,
		})
	}
	if !validPaymentDay(req.MaturityDay) {
		issues = append(issues, api.FieldError{
			Pointer: chequeMaturityDayPointer, Reason: paymentReasonInvalidDate,
			Detail: chequeMaturityDayInvalidDetail,
		})
	}
	return issues
}

func chequeValueFor(req CounterPaymentRequest) chequeValue {
	return chequeValue{
		Drawer: req.Drawer, DrawerBank: req.DrawerBank, ChequeNumber: req.ChequeNumber,
		Kind: req.Kind, MaturityDay: req.MaturityDay,
	}
}

func chequeDetailsPresent(req CounterPaymentRequest) bool {
	return req.Drawer != "" || req.DrawerBank != "" || req.ChequeNumber != "" ||
		req.Kind != "" || req.MaturityDay != ""
}

func chequeView(row chequeViewRow) (Cheque, error) {
	money, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.AmountMinor)
	if err != nil {
		return Cheque{}, err
	}
	return Cheque{
		Reference: row.Reference, Payment: row.Payment,
		PaymentReference: row.PaymentReference, Amount: money.String(),
		Currency: row.Currency, Drawer: row.Drawer, DrawerBank: row.DrawerBank,
		ChequeNumber: row.ChequeNumber, Kind: row.Kind, MaturityDay: row.MaturityDay,
		State: row.State, Revision: row.Revision,
		CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
	}, nil
}

func storedChequeView(row storedCheque, payment storedPayment) (Cheque, error) {
	return chequeView(chequeViewRow{
		Reference: row.Reference, Payment: row.Payment,
		PaymentReference: payment.PaymentReference, AmountMinor: payment.AmountMinor,
		Currency: payment.Currency, FractionalDigits: payment.FractionalDigits,
		Drawer: row.Drawer, DrawerBank: row.DrawerBank, ChequeNumber: row.ChequeNumber,
		Kind: row.Kind, MaturityDay: row.MaturityDay, State: row.State,
		Revision: row.Revision, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	})
}
