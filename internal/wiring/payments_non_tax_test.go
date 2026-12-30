package wiring

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	nonTaxOrderReqBody = `{"kind":"non_tax","revenue_code":"fees","payer_text":"Sample payer","amount":"50.00"}`
	nonTaxOrderPayBody = `{"channel":"bank_transfer","bank_account":"collections","value_date":"2026-12-15"}`
	nonTaxReceiptCode  = "fees"
	nonTaxReceiptPayer = "Sample payer"
	nonTaxReceiptSum   = "50.00"
)

func TestNonTaxOrderPaymentReceipt(t *testing.T) {
	t.Parallel()
	base, registry, filing, accounting := openAccountingModuleStores(t)
	st, err := OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	stores := &Stores{Registry: registry, Filing: filing, Accounting: accounting, Payments: st}
	if err := stores.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	services, err := Build(registry, pack, c, func(string) string { return "" },
		slog.New(slog.DiscardHandler), WithFilingStore(filing),
		WithAccountingStore(accounting), WithPaymentsStore(st))
	if err != nil {
		t.Fatal(err)
	}
	handler := server.New(c, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()),
		Routes(pack, services)...)
	order := createNonTaxOrderOverHTTP(t, handler)
	payNonTaxOrderOverHTTP(t, handler, order.Reference)
	drainPaymentAnswers(t, services.Dispatcher)
	assertNonTaxReceipt(t, accounting, order.Reference)
}

func createNonTaxOrderOverHTTP(t *testing.T, handler http.Handler) paymentsmodule.PaymentOrder {
	t.Helper()
	rec := serve(t, handler, http.MethodPost, paymentsmodule.PaymentOrdersPath,
		"payments-maker", nonTaxOrderReqBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create non-tax order = %d %s", rec.Code, rec.Body)
	}
	var order paymentsmodule.PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil || order.Reference == "" {
		t.Fatalf("decode non-tax order = %s, %v", rec.Body, err)
	}
	if order.Kind != paymentsmodule.PaymentOrderKindNonTax || order.State != paymentsmodule.PaymentOrderStateIssued ||
		order.Amount != nonTaxReceiptSum || order.RevenueCode != nonTaxReceiptCode ||
		order.PayerText != nonTaxReceiptPayer ||
		order.AccountReference != "" || order.RegistrationReference != "" || order.TaxType != "" {
		t.Fatalf("non-tax order = %+v", order)
	}
	return order
}

func payNonTaxOrderOverHTTP(t *testing.T, handler http.Handler, reference string) {
	t.Helper()
	rec := serve(t, handler, http.MethodPost,
		paymentsmodule.PaymentOrdersPath+"/"+reference+"/payment", "payments-maker", nonTaxOrderPayBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("pay non-tax order = %d %s", rec.Code, rec.Body)
	}
	var paid paymentsmodule.PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &paid); err != nil ||
		paid.State != paymentsmodule.PaymentOrderStatePaid || paid.RevenueCode != nonTaxReceiptCode {
		t.Fatalf("paid non-tax order = %+v, %v", paid, err)
	}
}

func assertNonTaxReceipt(t *testing.T, accounting *store.Store, reference string) {
	t.Helper()
	var receipt, entry, debit, creditLine, credits, accounts, receipts int
	err := accounting.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM non_tax_receipt WHERE payment_reference = $1
		 AND currency = 'example' AND bank_chart_account = '1010'
		 AND bank_account = 'collections' AND revenue_account = '4130' AND amount_minor = 5000),
		(SELECT count(*) FROM ledger_entry WHERE business_reference = $1 AND kind = 'non_tax_receipt'),
		(SELECT count(*) FROM ledger_line WHERE line_no = 1 AND side = 'debit'
		 AND bank_account = 'collections' AND amount_minor = 5000 AND account_id IS NULL),
		(SELECT count(*) FROM ledger_line WHERE line_no = 2 AND side = 'credit'
		 AND ledger_account = '4130' AND amount_minor = 5000 AND account_id IS NULL),
		(SELECT count(*) FROM credit),
		(SELECT count(*) FROM taxpayer_account),
		(SELECT count(*) FROM receipt)`, reference).
		Scan(&receipt, &entry, &debit, &creditLine, &credits, &accounts, &receipts)
	if err != nil || receipt != 1 || entry != 1 || debit != 1 || creditLine != 1 ||
		credits != 0 || accounts != 0 || receipts != 0 {
		t.Fatalf("receipt=%d entry=%d debit=%d credit=%d lines=%d accounts=%d receipts=%d err=%v",
			receipt, entry, debit, creditLine, credits, accounts, receipts, err)
	}
}
