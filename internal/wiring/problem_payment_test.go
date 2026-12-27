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
	err := st.QueryRow(t.Context(), `SELECT (SELECT p.problem_reference FROM problem_payment p
		JOIN receipt r ON r.id=p.receipt_id WHERE p.reported_by=$1 AND r.payment_reference='PAY-33')`, payments.Source).Scan(&ref)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/problem-payments/" + ref
	for _, tc := range []struct{ method, path, body, state string }{
		{http.MethodGet, path, "", "reported"},
		{http.MethodPost, path + "/verification", `{"decision":"verify","revision":1}`, "reversed"},
	} {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-Synthetic-Principal", "accounting-a")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"`+tc.state+`"`) || !strings.Contains(rec.Body.String(), "dishonoured") {
			t.Fatalf("%s = %d %s", tc.path, rec.Code, rec.Body)
		}
	}
	assertAccountingOutboxRows(t, st, "account_balance_changed", 3)
	assertAccountingOutboxRows(t, st, "payment_reversed", 1)
}
