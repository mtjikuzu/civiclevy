// Package iso20022 reads and writes deterministic ISO 20022 payment documents:
// pain.001.001.09 customer credit transfers and pain.002 payment status reports.
// It is pure: it has no storage, signing, clock or transport and does not
// wire into any Payments flow.
package iso20022

import (
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	paymentMethodTransfer = "TRF"
	notProvidedAgent      = "NOTPROVIDED"
	currencyLength        = 3
	maxAmountScale        = 5
	maxIdentifierLength   = 35
	maxCreditorNameLength = 70
	maxRemittanceLength   = 140
	maxAccountLength      = 34
)

// Errors returned when a batch cannot be written.
var (
	ErrMessageID        = errors.New("iso20022: invalid message id")
	ErrCreationTime     = errors.New("iso20022: creation instant must not be zero")
	ErrPayingAccount    = errors.New("iso20022: invalid paying account")
	ErrNoInstructions   = errors.New("iso20022: batch must contain at least one instruction")
	ErrEndToEndID       = errors.New("iso20022: invalid end to end id")
	ErrAmount           = errors.New("iso20022: invalid instruction amount")
	ErrCurrencyMismatch = errors.New("iso20022: instruction currency or scale does not match the batch")
	ErrControlSum       = errors.New("iso20022: control sum exceeds the supported range")
	ErrCreditorName     = errors.New("iso20022: invalid creditor name")
	ErrCreditorAccount  = errors.New("iso20022: invalid creditor account")
	ErrRemittance       = errors.New("iso20022: invalid remittance text")
)

// Batch is one pain.001 payment instruction batch.
type Batch struct {
	MessageID     string
	CreatedAt     time.Time
	PayingAccount string
	Instructions  []Instruction
}

// Instruction is one credit transfer in a batch.
type Instruction struct {
	EndToEndID      string
	Amount          Amount
	CreditorName    string
	CreditorAccount string
	RemittanceText  string
}

// Amount is a currency amount expressed in minor units at a fixed scale.
type Amount struct {
	Currency string
	Minor    int64
	Scale    int
}

// Write renders batch as a deterministic pain.001.001.09 XML document.
func Write(batch Batch) ([]byte, error) {
	if err := validateBatch(batch); err != nil {
		return nil, err
	}
	totals, err := sumInstructions(batch.Instructions)
	if err != nil {
		return nil, err
	}
	body, err := xml.MarshalIndent(buildDocument(batch, totals), "", "  ")
	if err != nil {
		return nil, fmt.Errorf("iso20022: marshal document: %w", err)
	}
	output := make([]byte, 0, len(xml.Header)+len(body)+1)
	output = append(output, xml.Header...)
	output = append(output, body...)
	output = append(output, '\n')
	return output, nil
}

type batchTotals struct {
	currency string
	scale    int
	minor    int64
}

func validateBatch(batch Batch) error {
	if detail := checkValue(batch.MessageID, maxIdentifierLength, isTextRune); detail != "" {
		return fieldError(ErrMessageID, detail)
	}
	if batch.CreatedAt.IsZero() {
		return ErrCreationTime
	}
	if detail := checkValue(batch.PayingAccount, maxAccountLength, isAccountRune); detail != "" {
		return fieldError(ErrPayingAccount, detail)
	}
	if len(batch.Instructions) == 0 {
		return ErrNoInstructions
	}
	return nil
}

func sumInstructions(instructions []Instruction) (batchTotals, error) {
	var totals batchTotals
	for index, instruction := range instructions {
		if index == 0 {
			totals.currency = instruction.Amount.Currency
			totals.scale = instruction.Amount.Scale
		}
		if err := validateInstruction(instruction, totals, index > 0); err != nil {
			return batchTotals{}, instructionError(index, instruction.EndToEndID, err)
		}
		sum, ok := addMinor(totals.minor, instruction.Amount.Minor)
		if !ok {
			return batchTotals{}, instructionError(index, instruction.EndToEndID, ErrControlSum)
		}
		totals.minor = sum
	}
	return totals, nil
}

func validateInstruction(instruction Instruction, totals batchTotals, checkBatch bool) error {
	if detail := checkValue(instruction.EndToEndID, maxIdentifierLength, isTextRune); detail != "" {
		return fieldError(ErrEndToEndID, detail)
	}
	if err := validateAmount(instruction.Amount, totals, checkBatch); err != nil {
		return err
	}
	if detail := checkValue(instruction.CreditorName, maxCreditorNameLength, isTextRune); detail != "" {
		return fieldError(ErrCreditorName, detail)
	}
	if detail := checkValue(instruction.CreditorAccount, maxAccountLength, isAccountRune); detail != "" {
		return fieldError(ErrCreditorAccount, detail)
	}
	if detail := checkValue(instruction.RemittanceText, maxRemittanceLength, isTextRune); detail != "" {
		return fieldError(ErrRemittance, detail)
	}
	return nil
}

func validateAmount(amount Amount, totals batchTotals, checkBatch bool) error {
	if !validCurrency(amount.Currency) {
		return fieldError(ErrAmount, "currency must be a three-letter ISO 4217 code")
	}
	if amount.Scale < 0 || amount.Scale > maxAmountScale {
		return fieldError(ErrAmount, fmt.Sprintf("scale must be between 0 and %d", maxAmountScale))
	}
	if amount.Minor <= 0 {
		return fieldError(ErrAmount, "minor units must be positive")
	}
	if checkBatch && (amount.Currency != totals.currency || amount.Scale != totals.scale) {
		return ErrCurrencyMismatch
	}
	return nil
}

func checkValue(value string, maxLength int, allowed func(rune) bool) string {
	if value == "" {
		return "must not be empty"
	}
	if utf8.RuneCountInString(value) > maxLength {
		return fmt.Sprintf("exceeds %d characters", maxLength)
	}
	for _, r := range value {
		if !allowed(r) {
			return fmt.Sprintf("contains disallowed character %q", r)
		}
	}
	return ""
}

func isTextRune(r rune) bool {
	if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
		return true
	}
	switch r {
	case ' ', '/', '-', '?', ':', '(', ')', '.', ',', '\'', '+':
		return true
	}
	return false
}

func isAccountRune(r rune) bool {
	return r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

func validCurrency(value string) bool {
	if len(value) != currencyLength {
		return false
	}
	for i := range len(value) {
		if value[i] < 'A' || value[i] > 'Z' {
			return false
		}
	}
	return true
}

func fieldError(sentinel error, detail string) error {
	return fmt.Errorf("%w: %s", sentinel, detail)
}

func instructionError(index int, endToEndID string, err error) error {
	label := "missing end to end id"
	if endToEndID != "" {
		label = fmt.Sprintf("%q", endToEndID)
	}
	return fmt.Errorf("iso20022: instruction %d (%s): %w", index+1, label, err)
}

func addMinor(total, value int64) (int64, bool) {
	if total > math.MaxInt64-value {
		return 0, false
	}
	return total + value, true
}

func formatAmount(minor int64, scale int) string {
	digits := strconv.FormatInt(minor, 10)
	if scale == 0 {
		return digits
	}
	padded := strings.Repeat("0", max(0, scale+1-len(digits))) + digits
	cut := len(padded) - scale
	return padded[:cut] + "." + padded[cut:]
}

type document struct {
	XMLName    xml.Name                         `xml:"urn:iso:std:iso:20022:tech:xsd:pain.001.001.09 Document"`
	Initiation customerCreditTransferInitiation `xml:"CstmrCdtTrfInitn"`
}

type customerCreditTransferInitiation struct {
	GroupHeader groupHeader `xml:"GrpHdr"`
	PaymentInfo paymentInfo `xml:"PmtInf"`
}

type groupHeader struct {
	MessageID            string `xml:"MsgId"`
	CreationDateTime     string `xml:"CreDtTm"`
	NumberOfTransactions string `xml:"NbOfTxs"`
	ControlSum           string `xml:"CtrlSum"`
	InitiatingParty      party  `xml:"InitgPty"`
}

type party struct {
	Name string `xml:"Nm,omitempty"`
}

type paymentInfo struct {
	PaymentInfoID          string           `xml:"PmtInfId"`
	PaymentMethod          string           `xml:"PmtMtd"`
	NumberOfTransactions   string           `xml:"NbOfTxs"`
	ControlSum             string           `xml:"CtrlSum"`
	RequestedExecutionDate dateChoice       `xml:"ReqdExctnDt"`
	Debtor                 party            `xml:"Dbtr"`
	DebtorAccount          cashAccount      `xml:"DbtrAcct"`
	DebtorAgent            agent            `xml:"DbtrAgt"`
	Transactions           []creditTransfer `xml:"CdtTrfTxInf"`
}

type dateChoice struct {
	Date string `xml:"Dt"`
}

type cashAccount struct {
	Identification accountIdentification `xml:"Id"`
}

type accountIdentification struct {
	IBAN string `xml:"IBAN"`
}

type agent struct {
	FinancialInstitutionID financialInstitutionID `xml:"FinInstnId"`
}

type financialInstitutionID struct {
	Other genericID `xml:"Othr"`
}

type genericID struct {
	ID string `xml:"Id"`
}

type creditTransfer struct {
	PaymentID       paymentID   `xml:"PmtId"`
	Amount          amount      `xml:"Amt"`
	Creditor        party       `xml:"Cdtr"`
	CreditorAccount cashAccount `xml:"CdtrAcct"`
	Remittance      remittance  `xml:"RmtInf"`
}

type paymentID struct {
	EndToEndID string `xml:"EndToEndId"`
}

type amount struct {
	InstructedAmount InstructedAmount `xml:"InstdAmt"`
}

// InstructedAmount preserves the decimal text and currency on a transfer.
type InstructedAmount struct {
	Value    string `xml:",chardata"`
	Currency string `xml:"Ccy,attr"`
}

type remittance struct {
	Unstructured string `xml:"Ustrd"`
}

func buildDocument(batch Batch, totals batchTotals) document {
	transactions := make([]creditTransfer, 0, len(batch.Instructions))
	for _, instruction := range batch.Instructions {
		transactions = append(transactions, buildTransaction(instruction))
	}
	count := strconv.Itoa(len(batch.Instructions))
	controlSum := formatAmount(totals.minor, totals.scale)
	return document{
		Initiation: customerCreditTransferInitiation{
			GroupHeader: groupHeader{
				MessageID:            batch.MessageID,
				CreationDateTime:     batch.CreatedAt.Format(time.RFC3339),
				NumberOfTransactions: count,
				ControlSum:           controlSum,
				InitiatingParty:      party{},
			},
			PaymentInfo: paymentInfo{
				PaymentInfoID:          batch.MessageID,
				PaymentMethod:          paymentMethodTransfer,
				NumberOfTransactions:   count,
				ControlSum:             controlSum,
				RequestedExecutionDate: dateChoice{Date: batch.CreatedAt.Format(time.DateOnly)},
				Debtor:                 party{},
				DebtorAccount:          newCashAccount(batch.PayingAccount),
				DebtorAgent:            newAgent(),
				Transactions:           transactions,
			},
		},
	}
}

func buildTransaction(instruction Instruction) creditTransfer {
	return creditTransfer{
		PaymentID: paymentID{EndToEndID: instruction.EndToEndID},
		Amount: amount{InstructedAmount: InstructedAmount{
			Value:    formatAmount(instruction.Amount.Minor, instruction.Amount.Scale),
			Currency: instruction.Amount.Currency,
		}},
		Creditor:        party{Name: instruction.CreditorName},
		CreditorAccount: newCashAccount(instruction.CreditorAccount),
		Remittance:      remittance{Unstructured: instruction.RemittanceText},
	}
}

func newCashAccount(iban string) cashAccount {
	return cashAccount{Identification: accountIdentification{IBAN: iban}}
}

func newAgent() agent {
	return agent{FinancialInstitutionID: financialInstitutionID{
		Other: genericID{ID: notProvidedAgent},
	}}
}

// FileCurrency reads the single currency enforced by Write from a frozen pain.001.
func FileCurrency(data []byte) (string, error) {
	var doc document
	if err := xml.Unmarshal(data, &doc); err != nil {
		return "", err
	}
	lines := doc.Initiation.PaymentInfo.Transactions
	if len(lines) == 0 {
		return "", ErrNoInstructions
	}
	return lines[0].Amount.InstructedAmount.Currency, nil
}
