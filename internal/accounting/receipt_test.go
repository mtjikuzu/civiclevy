package accounting

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

type receiptFixture struct {
	acctest.Fixtures
	st      *Store
	service *Service
}

func newReceiptFixture(t *testing.T, publish publishRefusal) receiptFixture {
	t.Helper()
	f := acctest.New(t)
	st := accountStore(t)
	ctx := t.Context()
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	if err := LoadChart(ctx, st, f.Pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	_, err := st.Exec(ctx, `INSERT INTO registration_view
		(registration_reference,tax_type,taxpayer_reference,office,registration_status,tax_type_status,registry_revision)
		VALUES ($1,'vat',$2,'office','deregistering','active',1)`, f.Registration, f.Taxpayer)
	if err != nil {
		t.Fatal(err)
	}
	handlers := append(ReceiptHandlers(st, f.Clock, f.Pack, publish), AllocationHandler())
	service, err := NewService(func(kind string) bool {
		return kind == paymentKind || kind == fxDifferenceKind || kind == allocationKind
	}, handlers...)
	if err != nil {
		t.Fatal(err)
	}
	return receiptFixture{f, st, service}
}

func (f receiptFixture) deliver(t *testing.T, event string, payload acctest.Payload) error {
	t.Helper()
	return f.service.ReceivePayment(t.Context(), paymentcontract.Source, event, handoffJSON(t, payload))
}

func TestReceiptConcurrentReplayBeforeActivationAndRefusalRollback(t *testing.T) {
	t.Parallel()
	unavailable := errors.New("refusal outbox unavailable")
	f := newReceiptFixture(t, func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, r InstructionRefused) error {
		if r.Reason != "instruction_reference_conflict" {
			t.Errorf("unexpected refusal: %+v", r)
		}
		return unavailable
	})
	p := f.ClearedPayment("PAY-33", 150000)
	p["bank_account"] = refundBank
	if err := f.deliver(t, "misrouted", p); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("debit outside the bank's cash account: %v", err)
	}
	f.checkRows(t, 0)
	p["bank_account"] = "collections"
	var wg sync.WaitGroup
	for _, id := range []string{"one", "two"} {
		wg.Go(func() {
			if err := f.deliver(t, id, p); err != nil {
				t.Errorf("payment %s: %v", id, err)
			}
		})
	}
	wg.Wait()
	p["target"].(acctest.Payload)["purpose"] = "changed"
	if err := f.deliver(t, "changed", p); !errors.Is(err, unavailable) {
		t.Fatalf("change of purpose did not require a committed refusal: %v", err)
	}
	f.checkRows(t, 1)
}

func (f receiptFixture) checkRows(t *testing.T, want int) {
	t.Helper()
	var accounts, receipts, credits, entries, refusals, applied, history int
	err := f.st.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM taxpayer_account),
		(SELECT count(*) FROM receipt), (SELECT count(*) FROM credit), (SELECT count(*) FROM ledger_entry),
		(SELECT count(*) FROM instruction_refusal), (SELECT count(*) FROM instruction),
		(SELECT count(*) FROM core.history_record WHERE action='receipt_applied')`).
		Scan(&accounts, &receipts, &credits, &entries, &refusals, &applied, &history)
	if err != nil || accounts != want || receipts != want || credits != want || entries != want || refusals != 0 || applied != want || history != want {
		t.Fatalf("accounts=%d receipts=%d credits=%d entries=%d refusals=%d applied=%d history=%d, %v",
			accounts, receipts, credits, entries, refusals, applied, history, err)
	}
}

func TestReceiptChannelsAndLiabilityTarget(t *testing.T) {
	t.Parallel()
	f := newReceiptFixture(t, func(context.Context, pgx.Tx, string, time.Time, InstructionRefused) error {
		return errors.New("unexpected payment refusal")
	})
	checkUnappliedEvidence(t, f)
	for _, channel := range []string{"bank_transfer", "rtgs", "mobile_money", "cheque", "card", "cash"} {
		p := f.ClearedPayment("payment-"+channel, 1234)
		p["channel"] = channel
		if channel == "cash" {
			p["bank_account"] = channel
			p["target"] = acctest.Payload{"liability_reference": "LIAB-42"}
		}
		if err := f.deliver(t, channel, p); err != nil {
			t.Fatal(err)
		}
		if channel == "bank_transfer" {
			var accountID int64
			if err := f.st.QueryRow(t.Context(), "SELECT id FROM taxpayer_account").Scan(&accountID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.st.Exec(t.Context(), acctest.InsertLiability, 42, accountID); err != nil {
				t.Fatal(err)
			}
		}
	}
	var channels, debits int
	err := f.st.QueryRow(t.Context(), `SELECT count(DISTINCT r.channel), count(*)
		FROM receipt r JOIN ledger_line l ON l.entry_id=r.entry_id
		WHERE l.side='debit' AND l.amount_minor=1234 AND l.bank_account=r.bank_account
		  AND ((r.channel='cash' AND l.ledger_account='1030' AND r.liability_reference='LIAB-42')
		    OR (r.channel<>'cash' AND l.ledger_account='1010' AND r.registration_reference=$1))`, f.Registration).
		Scan(&channels, &debits)
	if err != nil || channels != 6 || debits != 6 {
		t.Fatalf("channels=%d debits=%d, %v", channels, debits, err)
	}
}

func checkUnappliedEvidence(t *testing.T, f receiptFixture) {
	t.Helper()
	ctx := t.Context()
	if err := f.service.ReceivePayment(ctx, testFiling, "other", nil); !errors.Is(err, ErrSourceNotAuthorised) {
		t.Fatalf("wrong source: %v", err)
	}
	if err := f.service.ReceivePayment(ctx, paymentcontract.Source, "malformed", nil); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing evidence: %v", err)
	}
	p := f.ClearedPayment("bad-payment", 100)
	if err := f.deliver(t, "", p); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing event ID: %v", err)
	}
	p["amount"] = "1.001"
	if err := f.deliver(t, "scale", p); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("excess precision: %v", err)
	}
	p["amount"] = "1.00"
	for _, target := range []acctest.Payload{nil, {"liability_reference": "unknown"}, {"registration_reference": "unknown", "tax_type": "vat"}} {
		p["target"] = target
		if err := f.deliver(t, "unknown", p); err != nil {
			t.Fatal(err)
		}
	}
	f.checkRows(t, 0)
}
