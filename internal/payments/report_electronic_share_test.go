package payments_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	electronicShareBankPrefix    = "payment-report-bank-"
	electronicShareCashPrefix    = "payment-report-cash-"
	electronicShareLatePrefix    = "payment-report-late-"
	electronicShareRecvPrefix    = "payment-report-recv-"
	electronicShareCancelPrefix  = "payment-report-cancel-"
	electronicShareBankAccount   = "collections"
	electronicShareCashAccount   = "cash"
	electronicShareAmountMinor   = int64(1000)
	electronicShareBankCount     = 91
	electronicShareCashCount     = 10
	electronicShareReversedIndex = 1
)

type reportElectronicShareRow struct {
	Period               string `json:"period"`
	ChannelKind          string `json:"channel_kind"`
	Electronic           bool   `json:"electronic"`
	Count                int    `json:"count"`
	Value                string `json:"value"`
	ShareCount           string `json:"share_count"`
	ShareValue           string `json:"share_value"`
	ElectronicShareCount string `json:"electronic_share_count"`
	ElectronicShareValue string `json:"electronic_share_value"`
}

type reportElectronicLedger struct {
	payments.LedgerFacts
	reversals map[string][]payments.ReceiptEvidenceReference
	queries   []payments.ReceiptDayQuery
	err       error
}

func (l *reportElectronicLedger) ReceiptReferences(_ context.Context,
	query payments.ReceiptDayQuery,
) (payments.ReceiptReferencePage, error) {
	l.queries = append(l.queries, query)
	if l.err != nil {
		return payments.ReceiptReferencePage{}, l.err
	}
	return payments.ReceiptReferencePage{
		References: l.reversals[query.BankAccount+"|"+query.Cursor],
	}, nil
}

type electronicShareSeed struct {
	prefix      string
	channel     string
	account     string
	day         string
	state       string
	amountMinor int64
	count       int
}

const electronicShareSeedPaymentSQL = `INSERT INTO payments.payment
	(reference, state, channel, bank_account, value_on, amount_minor, currency,
	 fractional_digits, payer_reference, pack_version, revision, created_at, updated_at)
	SELECT $1 || lpad(i::text, 3, '0'), $5, $2, $3, $4::date, $6, $7, $8, 'payer',
		$9, 1, $10, $10
	FROM generate_series(1, $11::integer) AS i`

const electronicShareSeedOutcomeSQL = `INSERT INTO payments.payment_part_outcome
	(reference, payment_reference, part_number, amount_minor, state, revision, updated_at)
	SELECT p.reference || '-1', p.reference, 1, p.amount_minor, 'cleared', 1, p.updated_at
	FROM payments.payment p
	WHERE p.reference LIKE $1 || '%' AND p.state = 'cleared'`

func seedElectronicSharePayments(t *testing.T, f reportFixture, seed electronicShareSeed) {
	t.Helper()
	at := time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)
	_, err := f.store.Exec(t.Context(), electronicShareSeedPaymentSQL,
		seed.prefix, seed.channel, seed.account, seed.day, seed.state, seed.amountMinor,
		f.pack.Currency, f.pack.FractionalDigits, f.pack.Edition, at, seed.count)
	if err != nil {
		t.Fatalf("seed share payments %s: %v", seed.prefix, err)
	}
	if seed.state != payments.PaymentStateCleared {
		return
	}
	if _, err := f.store.Exec(t.Context(), electronicShareSeedOutcomeSQL, seed.prefix); err != nil {
		t.Fatalf("seed share outcomes %s: %v", seed.prefix, err)
	}
}

func seedElectronicShareFixture(t *testing.T, f reportFixture) *reportElectronicLedger {
	t.Helper()
	seedElectronicSharePayments(t, f, electronicShareSeed{
		prefix: electronicShareBankPrefix, channel: countrypack.PaymentChannelBankTransfer,
		account: electronicShareBankAccount, day: reportDayOne,
		state: payments.PaymentStateCleared, amountMinor: electronicShareAmountMinor,
		count: electronicShareBankCount,
	})
	seedElectronicSharePayments(t, f, electronicShareSeed{
		prefix: electronicShareCashPrefix, channel: countrypack.PaymentChannelCash,
		account: electronicShareCashAccount, day: reportDayOne,
		state: payments.PaymentStateCleared, amountMinor: electronicShareAmountMinor,
		count: electronicShareCashCount,
	})
	seedElectronicSharePayments(t, f, electronicShareSeed{
		prefix: electronicShareLatePrefix, channel: countrypack.PaymentChannelCash,
		account: electronicShareCashAccount, day: reportDayTwo,
		state: payments.PaymentStateCleared, amountMinor: electronicShareAmountMinor, count: 1,
	})
	for _, seed := range []electronicShareSeed{
		{prefix: electronicShareRecvPrefix, channel: countrypack.PaymentChannelBankTransfer,
			account: electronicShareBankAccount, day: reportDayOne,
			state: payments.PaymentStateReceived, amountMinor: electronicShareAmountMinor, count: 2},
		{prefix: electronicShareCancelPrefix, channel: countrypack.PaymentChannelCash,
			account: electronicShareCashAccount, day: reportDayOne,
			state: payments.PaymentStateCancelled, amountMinor: electronicShareAmountMinor, count: 2},
	} {
		seedElectronicSharePayments(t, f, seed)
	}
	reversedReference := fmt.Sprintf("%s%03d-1", electronicShareBankPrefix,
		electronicShareReversedIndex)
	return &reportElectronicLedger{reversals: map[string][]payments.ReceiptEvidenceReference{
		electronicShareBankAccount + "|": {
			{Kind: payments.ReceiptEvidenceKindReceipt, Reference: reversedReference},
			{Kind: payments.ReceiptEvidenceKindReversal, Reference: reversedReference},
		},
	}}
}

func decodeElectronicShareRows(t *testing.T, raw string) []reportElectronicShareRow {
	t.Helper()
	var rows []reportElectronicShareRow
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		t.Fatalf("decode electronic share rows %s: %v", raw, err)
	}
	return rows
}

func TestReportBuildElectronicShareCountsClearedPayments(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	f.pack.Payments.Reports.Kinds = []string{payments.ReportKindElectronicShare}
	ledger := seedElectronicShareFixture(t, f)
	job := payments.ReportBuild{
		Store: f.store, Pack: f.pack, Clock: f.clock, Ledger: ledger,
	}
	if err := job.Build(t.Context(), reportDayOne); err != nil {
		t.Fatal(err)
	}
	rows := decodeElectronicShareRows(t,
		readReportRow(t, f, payments.ReportKindElectronicShare, reportDayOne).rows)
	if len(rows) != 2 {
		t.Fatalf("electronic share rows = %+v", rows)
	}
	wantBank := reportElectronicShareRow{
		Period: reportDayOne, ChannelKind: countrypack.PaymentChannelBankTransfer,
		Electronic: true, Count: 90, Value: "900.00",
		ShareCount: "0.9", ShareValue: "0.9",
		ElectronicShareCount: "0.9", ElectronicShareValue: "0.9",
	}
	if rows[0] != wantBank {
		t.Fatalf("bank row = %+v, want %+v", rows[0], wantBank)
	}
	wantCash := reportElectronicShareRow{
		Period: reportDayOne, ChannelKind: countrypack.PaymentChannelCash,
		Electronic: false, Count: 10, Value: "100.00",
		ShareCount: "0.1", ShareValue: "0.1",
		ElectronicShareCount: "0.9", ElectronicShareValue: "0.9",
	}
	if rows[1] != wantCash {
		t.Fatalf("cash row = %+v, want %+v", rows[1], wantCash)
	}
	if len(ledger.queries) != 2 || ledger.queries[0].BankAccount != electronicShareCashAccount ||
		ledger.queries[1].BankAccount != electronicShareBankAccount ||
		ledger.queries[0].Source != payments.Source || ledger.queries[0].Day != reportDayOne {
		t.Fatalf("ledger queries = %+v", ledger.queries)
	}
}
