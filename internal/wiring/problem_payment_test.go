package wiring

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// JL40 starts with the simulated sender and ends with a second actor's review.
func assertProblemPayments(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, st *store.Store) {
	t.Helper()
	const body = `{"message":"payment_problem_reported","payment_reference":"PAY-33","class":"dishonoured","source_party":"taxpayer"}`
	deliverInstruction(t, h, dispatcher, body)
	deliverInstruction(t, h, dispatcher, body)
	var ref string
	err := st.QueryRow(t.Context(), `SELECT p.problem_reference FROM problem_payment p
		JOIN receipt r ON r.id=p.receipt_id WHERE p.reported_by=$1 AND r.payment_reference='PAY-33'
		AND p.class='dishonoured'`, payments.Source).Scan(&ref)
	if err != nil {
		t.Fatal(err)
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='PAY-33'
		AND event_type='io.civiclevy.accounting.instruction_applied'
		AND data->>'message'='payment_problem_reported' AND data->>'reference'=$1
		AND data->>'subject'='PAY-33'`, ref) != 1 {
		t.Fatal("problem report must publish one instruction_applied")
	}
	path := "/api/v1/problem-payments/" + ref
	for _, tc := range []struct{ method, path, body, state string }{
		{http.MethodGet, path, "", "reported"},
		{http.MethodPost, path + "/verification", `{"decision":"verify","revision":1}`, "reversed"},
	} {
		checkProblemReview(t, h, tc.method, tc.path, tc.body, tc.state, "dishonoured")
	}
	const reversedClose = `{"decision":"close","revision":3,"reason":"closed after reversal"}`
	checkProblemReview(t, h, http.MethodPost, path+"/verification", reversedClose, "closed", "dishonoured")
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='PAY-33'
		AND event_type='io.civiclevy.accounting.payment_problem_closed'
		AND data->>'problem_reference'=$1 AND data->>'payment_reference'='PAY-33'
		AND data->>'outcome'='reversed'`, ref) != 1 {
		t.Fatal("closure after reversal must publish one payment_problem_closed")
	}

	// A report on an unreversed receipt closes without reversing it.
	const unclaimed = `{"message":"payment_problem_reported","payment_reference":"PAY-34","class":"unclaimed","source_party":"authority"}`
	deliverInstruction(t, h, dispatcher, unclaimed)
	deliverInstruction(t, h, dispatcher, unclaimed)
	var plain string
	err = st.QueryRow(t.Context(), `SELECT p.problem_reference FROM problem_payment p
		JOIN receipt r ON r.id=p.receipt_id WHERE p.reported_by=$1 AND r.payment_reference='PAY-34'
		AND p.class='unclaimed'`, payments.Source).Scan(&plain)
	if err != nil {
		t.Fatal(err)
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='PAY-34'
		AND event_type='io.civiclevy.accounting.instruction_applied'
		AND data->>'message'='payment_problem_reported' AND data->>'reference'=$1
		AND data->>'subject'='PAY-34'`, plain) != 1 {
		t.Fatal("each accepted report must publish one instruction_applied")
	}
	plainPath := "/api/v1/problem-payments/" + plain
	const plainClose = `{"decision":"close","revision":1,"reason":"resolved","evidence":"DOC-1"}`
	checkProblemReview(t, h, http.MethodPost, plainPath+"/verification", plainClose, "closed", "unclaimed")
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='PAY-34'
		AND event_type='io.civiclevy.accounting.payment_problem_closed'
		AND data->>'problem_reference'=$1 AND data->>'payment_reference'='PAY-34'
		AND data->>'outcome'='no_reversal'`, plain) != 1 {
		t.Fatal("no-reversal closure must publish one payment_problem_closed")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, plainPath+"/verification", strings.NewReader(plainClose))
	req.Header.Set("X-Synthetic-Principal", "accounting-a")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='PAY-34'
		AND event_type='io.civiclevy.accounting.payment_problem_closed'
		AND data->>'problem_reference'=$1`, plain) != 1 {
		t.Fatalf("repeated closure = %d %s", rec.Code, rec.Body)
	}
	assertAccountingOutboxRows(t, st, "account_balance_changed", 3)
	assertAccountingOutboxRows(t, st, "payment_reversed", 1)
}

func checkProblemReview(t *testing.T, h http.Handler, method, path, body, state, class string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("X-Synthetic-Principal", "accounting-a")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"`+state+`"`) ||
		!strings.Contains(rec.Body.String(), class) {
		t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
	}
}
