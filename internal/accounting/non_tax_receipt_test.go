package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func TestNonTaxReceiptRuleResolvesPackAccounts(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	poster := journalPoster{pack: f.Pack}
	for _, tc := range []struct {
		name, bank, code string
		want             error
		debit, credit    string
	}{
		{"mapped code", "collections", "fees", nil, "1010", "4130"},
		{"cash bank", "cash", "interest", nil, "1030", "4110"},
		{"unknown bank", "missing", "fees", countrypack.ErrMissingPolicy, "", ""},
		{"unknown code", "collections", "missing", countrypack.ErrMissingPolicy, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rule, err := poster.nonTaxReceiptRule(postingPart{BankAccount: tc.bank, RevenueCode: tc.code})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.want == nil && (rule.Debit != tc.debit || rule.Credit != tc.credit ||
				rule.Kind != NonTaxReceiptKind || rule.BankAccount != tc.bank) {
				t.Errorf("rule = %+v, want debit %q credit %q", rule, tc.debit, tc.credit)
			}
		})
	}
}

func TestNonTaxReceiptHandlerRejectsMalformedMovement(t *testing.T) {
	t.Parallel()
	applied := func(context.Context, pgx.Tx, time.Time, InstructionApplied) error { return nil }
	handlers := ReceiptHandlers(nil, clock.NewFixedClock(time.Unix(0, 0)), &countrypack.Pack{}, nil, applied)
	var handle func(context.Context, MovementInstruction) error
	for _, h := range handlers {
		if h.Kind == NonTaxReceiptKind {
			handle = h.Handle
		}
	}
	if handle == nil {
		t.Fatal("missing non-tax receipt handler")
	}
	for _, in := range []MovementInstruction{
		{Kind: NonTaxReceiptKind},
		{Kind: NonTaxReceiptKind, EventID: "missing-receipt"},
		{Kind: paymentKind, EventID: "wrong-kind", receipt: &receiptPosting{}},
	} {
		if err := handle(t.Context(), in); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("instruction %+v: %v, want malformed payload", in, err)
		}
	}
}

func TestNonTaxReceiptPostsGeneralLedgerAndRefusesUnknownCode(t *testing.T) {
	t.Parallel()
	var refused []InstructionRefused
	f := newReceiptFixture(t, func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, r InstructionRefused) error {
		refused = append(refused, r)
		return nil
	})
	known := nonTaxPayment(f, "NTR-1", "fees")
	if err := f.deliver(t, "known", known); err != nil {
		t.Fatal(err)
	}
	if err := f.deliver(t, "replay", known); err != nil {
		t.Fatal(err)
	}
	assertNonTaxJournal(t, f)

	changed := nonTaxPayment(f, "NTR-1", "fines")
	if err := f.deliver(t, "changed", changed); err != nil {
		t.Fatal(err)
	}
	unknown := nonTaxPayment(f, "NTR-2", "unknown")
	if err := f.deliver(t, "unknown", unknown); err != nil {
		t.Fatal(err)
	}
	foreign := nonTaxPayment(f, "NTR-3", "fees")
	foreign["currency"] = "other"
	if err := f.deliver(t, "foreign", foreign); err != nil {
		t.Fatal(err)
	}
	badBank := nonTaxPayment(f, "NTR-4", "fees")
	badBank["bank_account"] = "missing"
	if err := f.deliver(t, "bad-bank", badBank); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("unknown bank = %v", err)
	}
	assertMalformedNonTaxReceipt(t, f)
	var journals, refusals, rows, unknownRows int
	err := f.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_journal),
		(SELECT count(*) FROM instruction_refusal WHERE message='payment_cleared' AND reference='NTR-2'
		 AND reason=$1),
		(SELECT count(*) FROM instruction_refusal WHERE reference='NTR-1' AND reason='instruction_reference_conflict'),
		(SELECT count(*) FROM instruction_refusal WHERE reference='NTR-3' AND reason='fx_rate_missing')`,
		RevenueCodeUnknown).Scan(&journals, &refusals, &rows, &unknownRows)
	if err != nil || journals != 1 || refusals != 1 || rows != 1 || unknownRows != 1 {
		t.Fatalf("journals=%d refusals=%d conflicts=%d fx=%d, err=%v", journals, refusals, rows, unknownRows, err)
	}
	if len(refused) != 3 || refused[0].Reason != "instruction_reference_conflict" ||
		refused[1].Message != "payment_cleared" || refused[1].Reference != "NTR-2" ||
		refused[1].Reason != RevenueCodeUnknown || refused[2].Reason != "fx_rate_missing" {
		t.Fatalf("refused = %+v", refused)
	}
	assertNoTaxpayerReceipt(t, f)
}

func assertMalformedNonTaxReceipt(t *testing.T, f receiptFixture) {
	t.Helper()
	ctx := t.Context()
	for _, tc := range []struct {
		name    string
		receipt *receiptPosting
	}{
		{"missing target", &receiptPosting{
			PaymentCleared: PaymentCleared{PaymentReference: "NTR-BAD-1"},
			service:        f.service, digest: "bad-1",
		}},
		{"bad amount", &receiptPosting{
			PaymentCleared: PaymentCleared{PaymentReference: "NTR-BAD-2", Amount: "bad", Currency: "example",
				ValueDate: "2026-02-16", BankAccount: "collections",
				Target: &PaymentTarget{Purpose: "non_tax", RevenueCode: "fees"}},
			service: f.service, digest: "bad-2",
		}},
	} {
		err := f.service.DispatchMovement(ctx, MovementInstruction{
			Kind: NonTaxReceiptKind, Source: paymentcontract.Source, EventID: tc.name, receipt: tc.receipt,
		})
		if !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s: %v, want malformed payload", tc.name, err)
		}
	}
}

func nonTaxPayment(f receiptFixture, reference, code string) acctest.Payload {
	p := f.ClearedPayment(reference, 5000)
	p["target"] = acctest.Payload{"purpose": "non_tax", "revenue_code": code}
	return p
}

func assertNonTaxJournal(t *testing.T, f receiptFixture) {
	t.Helper()
	var journals, entries, lines, receiptView, refundView, credits, accounts, receipts, instruction int
	err := f.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_journal),
		(SELECT count(*) FROM ledger_entry WHERE source='urn:civiclevy:payments' AND kind='non_tax_receipt'
		 AND business_reference='NTR-1'),
		(SELECT count(*) FROM ledger_line),
		(SELECT count(*) FROM non_tax_receipt WHERE payment_reference='NTR-1' AND currency='example'
		 AND bank_chart_account='1010' AND bank_account='collections' AND revenue_account='4130' AND amount_minor=5000),
		(SELECT count(*) FROM ledger_line WHERE line_no=1 AND side='debit' AND ledger_account='1010'
		 AND bank_account='collections' AND amount_minor=5000 AND account_id IS NULL),
		(SELECT count(*) FROM credit),
		(SELECT count(*) FROM taxpayer_account),
		(SELECT count(*) FROM receipt),
		(SELECT count(*) FROM instruction WHERE source='urn:civiclevy:payments' AND message='payment_cleared'
		 AND reference='NTR-1')`).Scan(&journals, &entries, &lines, &receiptView, &refundView,
		&credits, &accounts, &receipts, &instruction)
	if err != nil || journals != 1 || entries != 1 || lines != 2 || receiptView != 1 || refundView != 1 ||
		credits != 0 || accounts != 0 || receipts != 0 || instruction != 1 {
		t.Fatalf("journals=%d entries=%d lines=%d view=%d debit=%d credits=%d accounts=%d receipts=%d instruction=%d, %v",
			journals, entries, lines, receiptView, refundView, credits, accounts, receipts, instruction, err)
	}
}

func assertNoTaxpayerReceipt(t *testing.T, f receiptFixture) {
	t.Helper()
	var lines int
	err := f.st.QueryRow(t.Context(), `SELECT count(*) FROM ledger_line WHERE line_no=2
		AND side='credit' AND ledger_account='4130' AND amount_minor=5000 AND account_id IS NULL`).Scan(&lines)
	if err != nil || lines != 1 {
		t.Fatalf("credit line count = %d, err = %v", lines, err)
	}
}
