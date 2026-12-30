package wiring

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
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
	seedStatementOrder(t, st, 120000)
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

func seedStatementOrder(t *testing.T, st *store.Store, amount int64) {
	t.Helper()
	ctx := t.Context()
	c, pack := wiringPack(t)
	_, err := st.Exec(ctx, `INSERT INTO payments.payment_order
		(reference, kind, state, currency, amount_minor, due_date, account_revision,
		 revenue_code, payer_text, created_at, updated_at)
		VALUES ($1,'non_tax','issued',$2,$4,'2026-12-15',0,'fees','Sample payer',$3,$3)`,
		statementOrder, pack.Currency, c.Now(), amount)
	if err != nil {
		t.Fatal(err)
	}
}

func uploadBankCSV(t *testing.T, handler http.Handler, account, csv string, want int) {
	t.Helper()
	uploadPaymentFile(t, handler, account, []byte(csv), want)
}

func uploadPaymentFile(t *testing.T, handler http.Handler, account string, content []byte, want int) {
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
	if _, err := file.Write(content); err != nil {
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
	if err != nil || paid != 2 || matched != 1 || messages != 2 || evidence != 1 {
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

func TestBankReportDelivery(t *testing.T) {
	t.Parallel()
	notification := paymentReport(t, "camt054/republic_of_example_notification_1.xml", "1000.00", "")
	intraday := paymentReport(t, "camt052/republic_of_example_intraday_1.xml", "1000.00", "")
	const statementFile = "camt053/republic_of_example_statement_1.xml"
	statement := paymentReport(t, statementFile, "1000.00", "1850.00")
	short := paymentReport(t, statementFile, "900.00", "1750.00")
	noReference := strings.Replace(statement, statementOrder, "", 1)
	for _, tc := range []struct {
		name, first, second    string
		firstState, finalState string
		matched, differs       int
	}{
		{"intraday then statement", intraday, noReference, payments.PaymentStateReceived, payments.PaymentStateCleared, 2, 0},
		{"statement then notification", statement, notification, payments.PaymentStateCleared, payments.PaymentStateCleared, 2, 0},
		{"notification and daily scan", notification, "", payments.PaymentStateReceived, payments.PaymentStateReceived, 1, 0},
		{"short statement", notification, short, payments.PaymentStateReceived, payments.PaymentStateReceived, 1, 1},
		{"notification then statement", notification, statement, payments.PaymentStateReceived, payments.PaymentStateCleared, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			services, ledger := paymentJobServices(t)
			st := services.PaymentsStore
			seedStatementOrder(t, st, 100000)
			c, pack := wiringPack(t)
			pack.Accounting.BankAccounts[0].StatementFormat = "camt"
			handler := accounting.NewBankStatementHandler(ledger, pack, c)
			deliverPaymentReport(t, services, handler, tc.first)
			assertReportedPayment(t, st, tc.firstState, 1, 0)
			if tc.second != "" {
				deliverPaymentReport(t, services, handler, tc.second)
			}
			if err := services.PaymentsJobs.BankLines.RunDaily(t.Context(), "2026-12-15"); err != nil {
				t.Fatal(err)
			}
			assertReportedPayment(t, st, tc.finalState, tc.matched, tc.differs)
		})
	}
}

func deliverPaymentReport(t *testing.T, services *Services, handler http.Handler, content string) {
	t.Helper()
	uploadPaymentFile(t, handler, "collections", []byte(content), http.StatusOK)
	if _, err := services.Dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func paymentReport(t *testing.T, file, amount, closing string) string {
	t.Helper()
	data, err := os.ReadFile("../accounting/bankfile/testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReplacer("EXAMPLE-I-001", "EXAMPLE-E-001", "Intraday receipt", statementOrder,
		"Receipt from Example taxpayer", statementOrder, ">500.00<", ">"+amount+"<",
		">1200.00<", ">"+amount+"<", ">2050.00<", ">"+closing+"<").Replace(string(data))
}

func assertReportedPayment(t *testing.T, st *store.Store, state string, matched, differs int) {
	t.Helper()
	var count, messages, linked, mismatches int
	var got string
	err := st.QueryRow(t.Context(), `SELECT count(*), coalesce(min(state), ''),
		(SELECT count(*) FROM payments.outbox WHERE event_type=$1),
		(SELECT count(*) FROM payments.bank_line WHERE outcome='matched' AND payment_reference IN
			(SELECT reference FROM payments.payment WHERE amount_minor=100000)),
		(SELECT count(*) FROM payments.bank_line WHERE outcome='unmatched' AND reason='amount_differs' AND amount_minor=90000)
		FROM payments.payment`, payments.PaymentClearedType).Scan(&count, &got, &messages, &linked, &mismatches)
	want := 0
	if state == payments.PaymentStateCleared {
		want = 1
	}
	if err != nil || count != 1 || got != state || messages != want || linked != matched || mismatches != differs {
		t.Fatalf("payments=%d state=%q messages=%d linked=%d mismatches=%d, %v", count, got, messages, linked, mismatches, err)
	}
}
