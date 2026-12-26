package wiring

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func assertSuspenseIntake(t *testing.T, h http.Handler, st *store.Store) {
	t.Helper()
	assertAccountingOutboxRows(t, st, "payment_held_in_suspense", 1)
	assertAccountingOutboxRows(t, st, "account_balance_changed", 2)
	var lines, accounts, revision, credits int
	err := st.QueryRow(t.Context(), `SELECT count(*), (SELECT count(*) FROM taxpayer_account),
		(SELECT sum(revision) FROM taxpayer_account), (SELECT count(*) FROM credit)
		FROM receipt r JOIN ledger_entry e ON e.id=r.entry_id JOIN ledger_line l ON l.entry_id=e.id
		JOIN suspense_item i ON i.receipt_id=r.id JOIN outbox o ON o.subject=r.payment_reference
		WHERE r.payment_reference='PAY-12' AND r.state='suspense' AND r.credit_id IS NULL
		  AND r.value_on='2026-12-12' AND e.effective_on=r.value_on AND i.value_on=r.value_on
		  AND i.amount_minor=12525 AND l.amount_minor=i.amount_minor AND l.account_id IS NULL
		  AND ((l.side='debit' AND l.ledger_account='1010') OR (l.side='credit' AND l.ledger_account='2200'))
		  AND o.data->>'suspense_reference'=i.suspense_reference AND o.data->>'payment_reference'=r.payment_reference
		  AND o.data->>'schema_id'='PaymentHeldInSuspense' AND o.data->>'schema_version'='1'
		  AND NOT (o.data ? 'payer_text')`).Scan(&lines, &accounts, &revision, &credits)
	if err != nil || lines != 2 || accounts != 1 || revision != 2 || credits != 2 {
		t.Fatalf("matched lines=%d accounts=%d revision=%d credits=%d err=%v", lines, accounts, revision, credits, err)
	}
	assertSuspenseQueue(t, h)
}

func assertSuspenseQueue(t *testing.T, h http.Handler) {
	t.Helper()
	const queue = "/api/v1/suspense-items"
	read := func(path, actor string, status int) []byte {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("X-Synthetic-Principal", actor)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	const officer = "accounting-a"
	var items []map[string]any
	if err := json.Unmarshal(read(queue, officer, http.StatusOK), &items); err != nil || len(items) != 1 {
		t.Fatalf("queue = %v, %v", items, err)
	}
	item := items[0]
	if item["amount"] != "125.25" || item["value_on"] != "2026-12-12" || item["state"] != "unallocated" || item["revision"] != float64(1) || item["payer_text"] != "Example remittance" {
		t.Fatalf("item = %v", item)
	}
	detail := queue + "/" + item["suspense_reference"].(string)
	var one map[string]any
	if err := json.Unmarshal(read(detail, officer, http.StatusOK), &one); err != nil || one["payment_reference"] != "PAY-12" {
		t.Fatalf("detail = %v, %v", one, err)
	}
	read(queue+"/unknown", officer, http.StatusNotFound)
	read(detail, "service", http.StatusForbidden)
}
