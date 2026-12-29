package iso20022

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	testMessageID     = "MSG-2026-0001"
	testPayingAccount = "XX00EXAMPLE0000000000"
	testAccountOne    = "XX00EXAMPLE0000000001"
	testAccountTwo    = "XX00EXAMPLE0000000002"
	testCreditorOne   = "Example Supplier One"
	testCreditorTwo   = "Example Supplier Two"
	testEndToEndOne   = "E2E-0001"
	testEndToEndTwo   = "E2E-0002"
	testRemittanceOne = "Invoice 2026-0001"
	testRemittanceTwo = "Invoice 2026-0002"
	testCurrency      = "XXX"
	testGoldenFile    = "testdata/pain001_example.xml"
	wantCount         = "2"
	wantControlSum    = "12800.50"
	wantAmountOne     = "12500.00"
	wantAmountTwo     = "300.50"
	wantWholeAmount   = "500"
	repeatedDigit     = "A"
)

func testBatch() Batch {
	return Batch{
		MessageID:     testMessageID,
		CreatedAt:     time.Date(2026, time.January, 15, 9, 0, 0, 0, time.UTC),
		PayingAccount: testPayingAccount,
		Instructions: []Instruction{
			{
				EndToEndID:      testEndToEndOne,
				Amount:          Amount{Currency: testCurrency, Minor: 1_250_000, Scale: 2},
				CreditorName:    testCreditorOne,
				CreditorAccount: testAccountOne,
				RemittanceText:  testRemittanceOne,
			},
			{
				EndToEndID:      testEndToEndTwo,
				Amount:          Amount{Currency: testCurrency, Minor: 30_050, Scale: 2},
				CreditorName:    testCreditorTwo,
				CreditorAccount: testAccountTwo,
				RemittanceText:  testRemittanceTwo,
			},
		},
	}
}

func TestWriteMatchesGolden(t *testing.T) {
	t.Parallel()
	got, err := Write(testBatch())
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(testGoldenFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("Write() output differs from %s\n--- got ---\n%s\n--- want ---\n%s", testGoldenFile, got, want)
	}
}

func TestWriteIsDeterministic(t *testing.T) {
	t.Parallel()
	first, err := Write(testBatch())
	if err != nil {
		t.Fatal(err)
	}
	second, err := Write(testBatch())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("Write() twice produced different bytes")
	}
}

func TestWriteCountsAndControlSum(t *testing.T) {
	t.Parallel()
	data, err := Write(testBatch())
	if err != nil {
		t.Fatal(err)
	}
	written := parseWritten(t, data)
	header := written.Initiation.GroupHeader
	if header.NumberOfTransactions != wantCount || header.ControlSum != wantControlSum {
		t.Fatalf("GrpHdr = %+v, want count %s and control sum %s", header, wantCount, wantControlSum)
	}
	payment := written.Initiation.PaymentInfo
	if payment.NumberOfTransactions != wantCount || payment.ControlSum != wantControlSum {
		t.Fatalf("PmtInf totals = %+v, want count %s and control sum %s", payment, wantCount, wantControlSum)
	}
	if len(payment.Transactions) != 2 {
		t.Fatalf("transactions = %d, want 2", len(payment.Transactions))
	}
	requireTransaction(t, payment.Transactions[0], wantAmountOne)
	requireTransaction(t, payment.Transactions[1], wantAmountTwo)
}

func TestWriteWholeUnitAmount(t *testing.T) {
	t.Parallel()
	batch := testBatch()
	batch.Instructions = batch.Instructions[:1]
	batch.Instructions[0].Amount = Amount{Currency: testCurrency, Minor: 500, Scale: 0}
	data, err := Write(batch)
	if err != nil {
		t.Fatal(err)
	}
	payment := parseWritten(t, data).Initiation.PaymentInfo
	if payment.ControlSum != wantWholeAmount {
		t.Fatalf("CtrlSum = %q, want %q", payment.ControlSum, wantWholeAmount)
	}
	got := payment.Transactions[0].Amount.InstructedAmount.Value
	if got != wantWholeAmount {
		t.Fatalf("InstdAmt = %q, want %q", got, wantWholeAmount)
	}
}

func TestWriteRejectsDisallowedCreditorName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		creditorName string
	}{
		{name: "ampersand", creditorName: "Example & Supplier"},
		{name: "non ascii", creditorName: "Example Bänk"},
		{name: "angle bracket", creditorName: "Example <Supplier>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			batch := testBatch()
			batch.Instructions[1].CreditorName = tc.creditorName
			_, err := Write(batch)
			if !errors.Is(err, ErrCreditorName) {
				t.Fatalf("Write() error = %v, want %v", err, ErrCreditorName)
			}
			requireErrorNamesInstruction(t, err, 2, testEndToEndTwo)
		})
	}
}

func TestWriteRejectsInvalidBatch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*Batch)
		want   error
	}{
		{
			name:   "empty message id",
			mutate: func(b *Batch) { b.MessageID = "" },
			want:   ErrMessageID,
		},
		{
			name:   "disallowed message id",
			mutate: func(b *Batch) { b.MessageID = "MSG_2026" },
			want:   ErrMessageID,
		},
		{
			name:   "long message id",
			mutate: func(b *Batch) { b.MessageID = strings.Repeat(repeatedDigit, maxIdentifierLength+1) },
			want:   ErrMessageID,
		},
		{
			name:   "zero creation instant",
			mutate: func(b *Batch) { b.CreatedAt = time.Time{} },
			want:   ErrCreationTime,
		},
		{
			name:   "empty paying account",
			mutate: func(b *Batch) { b.PayingAccount = "" },
			want:   ErrPayingAccount,
		},
		{
			name:   "disallowed paying account",
			mutate: func(b *Batch) { b.PayingAccount = "xx00example" },
			want:   ErrPayingAccount,
		},
		{
			name:   "long paying account",
			mutate: func(b *Batch) { b.PayingAccount = strings.Repeat(repeatedDigit, maxAccountLength+1) },
			want:   ErrPayingAccount,
		},
		{
			name:   "no instructions",
			mutate: func(b *Batch) { b.Instructions = nil },
			want:   ErrNoInstructions,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			batch := testBatch()
			tc.mutate(&batch)
			if _, err := Write(batch); !errors.Is(err, tc.want) {
				t.Fatalf("Write() error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestWriteRejectsInvalidInstruction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*Instruction)
		want   error
	}{
		{
			name:   "empty end to end id",
			mutate: func(i *Instruction) { i.EndToEndID = "" },
			want:   ErrEndToEndID,
		},
		{
			name:   "long end to end id",
			mutate: func(i *Instruction) { i.EndToEndID = strings.Repeat(repeatedDigit, maxIdentifierLength+1) },
			want:   ErrEndToEndID,
		},
		{
			name:   "disallowed end to end id",
			mutate: func(i *Instruction) { i.EndToEndID = "E2E_0001" },
			want:   ErrEndToEndID,
		},
		{
			name:   "short currency",
			mutate: func(i *Instruction) { i.Amount.Currency = "XX" },
			want:   ErrAmount,
		},
		{
			name:   "lowercase currency",
			mutate: func(i *Instruction) { i.Amount.Currency = "xxx" },
			want:   ErrAmount,
		},
		{
			name:   "negative scale",
			mutate: func(i *Instruction) { i.Amount.Scale = -1 },
			want:   ErrAmount,
		},
		{
			name:   "large scale",
			mutate: func(i *Instruction) { i.Amount.Scale = maxAmountScale + 1 },
			want:   ErrAmount,
		},
		{
			name:   "zero amount",
			mutate: func(i *Instruction) { i.Amount.Minor = 0 },
			want:   ErrAmount,
		},
		{
			name:   "negative amount",
			mutate: func(i *Instruction) { i.Amount.Minor = -1 },
			want:   ErrAmount,
		},
		{
			name:   "empty creditor name",
			mutate: func(i *Instruction) { i.CreditorName = "" },
			want:   ErrCreditorName,
		},
		{
			name:   "long creditor name",
			mutate: func(i *Instruction) { i.CreditorName = strings.Repeat(repeatedDigit, maxCreditorNameLength+1) },
			want:   ErrCreditorName,
		},
		{
			name:   "disallowed creditor name",
			mutate: func(i *Instruction) { i.CreditorName = "Example & Co" },
			want:   ErrCreditorName,
		},
		{
			name:   "empty creditor account",
			mutate: func(i *Instruction) { i.CreditorAccount = "" },
			want:   ErrCreditorAccount,
		},
		{
			name:   "disallowed creditor account",
			mutate: func(i *Instruction) { i.CreditorAccount = "xx00example" },
			want:   ErrCreditorAccount,
		},
		{
			name:   "long creditor account",
			mutate: func(i *Instruction) { i.CreditorAccount = strings.Repeat(repeatedDigit, maxAccountLength+1) },
			want:   ErrCreditorAccount,
		},
		{
			name:   "empty remittance",
			mutate: func(i *Instruction) { i.RemittanceText = "" },
			want:   ErrRemittance,
		},
		{
			name:   "long remittance",
			mutate: func(i *Instruction) { i.RemittanceText = strings.Repeat(repeatedDigit, maxRemittanceLength+1) },
			want:   ErrRemittance,
		},
		{
			name:   "disallowed remittance",
			mutate: func(i *Instruction) { i.RemittanceText = "Invoice <1>" },
			want:   ErrRemittance,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			batch := testBatch()
			tc.mutate(&batch.Instructions[0])
			_, err := Write(batch)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Write() error = %v, want %v", err, tc.want)
			}
			requireErrorNamesInstruction(t, err, 1, batch.Instructions[0].EndToEndID)
		})
	}
}

func TestWriteRejectsMismatchedAmountUnit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*Instruction)
	}{
		{name: "currency", mutate: func(i *Instruction) { i.Amount.Currency = "YYY" }},
		{name: "scale", mutate: func(i *Instruction) { i.Amount.Scale = 3 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			batch := testBatch()
			tc.mutate(&batch.Instructions[1])
			_, err := Write(batch)
			if !errors.Is(err, ErrCurrencyMismatch) {
				t.Fatalf("Write() error = %v, want %v", err, ErrCurrencyMismatch)
			}
			requireErrorNamesInstruction(t, err, 2, testEndToEndTwo)
		})
	}
}

func TestWriteRejectsControlSumOverflow(t *testing.T) {
	t.Parallel()
	batch := testBatch()
	batch.Instructions[0].Amount.Minor = math.MaxInt64
	batch.Instructions[1].Amount.Minor = 1
	_, err := Write(batch)
	if !errors.Is(err, ErrControlSum) {
		t.Fatalf("Write() error = %v, want %v", err, ErrControlSum)
	}
	requireErrorNamesInstruction(t, err, 2, testEndToEndTwo)
}

func requireErrorNamesInstruction(t *testing.T, err error, number int, endToEndID string) {
	t.Helper()
	if err == nil {
		t.Fatal("Write() error = nil")
	}
	text := err.Error()
	if !strings.Contains(text, fmt.Sprintf("instruction %d", number)) {
		t.Fatalf("error %q does not name instruction %d", text, number)
	}
	if endToEndID != "" && !strings.Contains(text, endToEndID) {
		t.Fatalf("error %q does not name end to end id %q", text, endToEndID)
	}
}

func requireTransaction(t *testing.T, transaction writtenTransaction, wantValue string) {
	t.Helper()
	instructed := transaction.Amount.InstructedAmount
	if instructed.Value != wantValue {
		t.Fatalf("InstdAmt = %q, want %q", instructed.Value, wantValue)
	}
	if instructed.Currency != testCurrency {
		t.Fatalf("Ccy = %q, want %q", instructed.Currency, testCurrency)
	}
}

func parseWritten(t *testing.T, data []byte) writtenDocument {
	t.Helper()
	var written writtenDocument
	if err := xml.Unmarshal(data, &written); err != nil {
		t.Fatalf("unmarshal written document: %v", err)
	}
	return written
}

type writtenDocument struct {
	Initiation writtenInitiation `xml:"CstmrCdtTrfInitn"`
}

type writtenInitiation struct {
	GroupHeader writtenHeader  `xml:"GrpHdr"`
	PaymentInfo writtenPayment `xml:"PmtInf"`
}

type writtenHeader struct {
	NumberOfTransactions string `xml:"NbOfTxs"`
	ControlSum           string `xml:"CtrlSum"`
}

type writtenPayment struct {
	NumberOfTransactions string               `xml:"NbOfTxs"`
	ControlSum           string               `xml:"CtrlSum"`
	Transactions         []writtenTransaction `xml:"CdtTrfTxInf"`
}

type writtenTransaction struct {
	Amount struct {
		InstructedAmount writtenAmount `xml:"InstdAmt"`
	} `xml:"Amt"`
	Creditor struct {
		Name string `xml:"Nm"`
	} `xml:"Cdtr"`
	CreditorAccount struct {
		Identification struct {
			IBAN string `xml:"IBAN"`
		} `xml:"Id"`
	} `xml:"CdtrAcct"`
	Remittance struct {
		Unstructured string `xml:"Ustrd"`
	} `xml:"RmtInf"`
}

type writtenAmount struct {
	Value    string `xml:",chardata"`
	Currency string `xml:"Ccy,attr"`
}
