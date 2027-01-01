package payments_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func TestSimulatedPaymentsRefusesSwitchedFamily(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	if _, err := st.Exec(t.Context(), `UPDATE payments.sender_family
		SET state = 'real', switched_at = '2026-12-29T12:00:00Z', revision = revision + 1
		WHERE family = 'refund'`); err != nil {
		t.Fatal(err)
	}
	h := payments.NewHandler(st, clock.NewFixedClock(time.Unix(1, 0)), 2, payments.ModeSimulated, wiring.EnqueueSimulatedPayment)
	rec := send(t, h, http.MethodPost, auth.RoleService,
		`{"message":"refund_approved","refund_reference":"REF-2","amount":"25.50"}`)
	var problem api.Problem
	if rec.Code != http.StatusForbidden || json.Unmarshal(rec.Body.Bytes(), &problem) != nil ||
		len(problem.Errors) != 1 || problem.Errors[0].Reason != "family_switched" ||
		problem.Errors[0].Pointer != "/family" || !strings.Contains(rec.Body.String(), "family_switched") {
		t.Fatalf("switched family response = %d %s", rec.Code, rec.Body)
	}
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("refused message appended %d events, err=%v", count, err)
	}
	rec = send(t, h, http.MethodPost, auth.RoleService, clearedBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("simulated clearing message = %d %s", rec.Code, rec.Body)
	}
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("simulated message count = %d, err=%v", count, err)
	}
}
