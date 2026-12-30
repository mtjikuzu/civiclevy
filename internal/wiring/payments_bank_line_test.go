package wiring

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const statementOrder = "RF61EXV00017"

func TestStatementCreditsClearOnceThroughDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	services, ledger := paymentJobServices(t)
	st := services.PaymentsStore
	c, pack := wiringPack(t)
	_, err := st.Exec(ctx, `INSERT INTO payments.payment_order
		(reference, kind, state, currency, amount_minor, due_date, account_revision,
		 revenue_code, payer_text, created_at, updated_at)
		VALUES ($1,'non_tax','issued',$2,120000,'2026-12-15',0,'fees','Sample payer',$3,$3)`,
		statementOrder, pack.Currency, c.Now())
	if err != nil {
		t.Fatal(err)
	}
	handler := accounting.NewBankStatementHandler(ledger, pack, c)
	uploadPaymentStatement(t, handler, http.StatusOK)
	if _, err := services.Dispatcher.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	assertStatementClearance(t, st)
	uploadPaymentStatement(t, handler, http.StatusConflict)
	if err := services.PaymentsJobs.RunEvent(ctx, payments.BankStatementLoadedEventType, c.Now()); err != nil {
		t.Fatal(err)
	}
	assertStatementClearance(t, st)
	assertPaymentsJobRuns(t, st, payments.JobBankLineMatching, 2)
}

func uploadPaymentStatement(t *testing.T, handler http.Handler, want int) {
	t.Helper()
	const csv = "sequence_no,statement_on,opening_balance,closing_balance\n1,2026-12-15,0.00,1699.00\n" +
		"entry_reference,value_on,amount,reference_text,reference\n" +
		"SHORT,2026-12-13,500.00," + statementOrder + ",\n" +
		"FULL,2026-12-14,1200.00,Transfer," + statementOrder + "\n" +
		"FEE,2026-12-14,-1.00,Fee,\n"
	uploadBankCSV(t, handler, "collections", csv, want)
}

func uploadBankCSV(t *testing.T, handler http.Handler, account, csv string, want int) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("bank_account", account); err != nil {
		t.Fatal(err)
	}
	file, err := form.CreateFormFile("file", "payments.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(csv)); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{
		ID: "treasury-a", Roles: []auth.Role{"treasury_officer"}, Office: "A", Offices: []auth.Office{"A"},
	})
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, accounting.BankStatementsPath, &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("upload = %d %s, want %d", rec.Code, rec.Body, want)
	}
}

func assertStatementClearance(t *testing.T, st *store.Store) {
	t.Helper()
	var paid, matched, messages, evidence int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.payment),
		(SELECT count(*) FROM payments.payment p JOIN payments.payment_part pt ON pt.payment_reference=p.reference
		 WHERE p.state='cleared' AND p.value_on='2026-12-14' AND p.amount_minor=120000
		 AND p.payment_reference=$1 AND pt.bank_account='collections' AND pt.entry_reference='FULL'),
		(SELECT count(*) FROM payments.outbox WHERE event_type=$2),
		(SELECT count(*) FROM payments.outbox WHERE event_type=$2
		 AND data->>'value_date'='2026-12-14' AND data->>'amount'='1200.00')`,
		statementOrder, payments.PaymentClearedType).Scan(&paid, &matched, &messages, &evidence)
	if err != nil || paid != 1 || matched != 1 || messages != 1 || evidence != 1 {
		t.Fatalf("payments=%d matching=%d messages=%d evidence=%d, %v", paid, matched, messages, evidence, err)
	}
	var total, cleared, short, ignored int
	err = st.QueryRow(t.Context(), `SELECT count(*),
		count(*) FILTER (WHERE entry_reference='FULL' AND outcome='matched' AND payment_reference IS NOT NULL),
		count(*) FILTER (WHERE entry_reference='SHORT' AND outcome='unmatched' AND reason='amount_not_allowed'),
		count(*) FILTER (WHERE entry_reference='FEE' AND outcome='ignored')
		FROM payments.bank_line`).Scan(&total, &cleared, &short, &ignored)
	if err != nil || total != 3 || cleared != 1 || short != 1 || ignored != 1 {
		t.Fatalf("lines=%d matched=%d short=%d ignored=%d, %v", total, cleared, short, ignored, err)
	}
}
