package payments

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const coChequeBody = `{"mode":"cheque","amount":"125.50"}`

func TestCashOfficeHandlerRecordsAndRefusesPastSunset(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := OpenStore(ctx, storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	principal := auth.Principal{
		ID: "cashier-1", Roles: []auth.Role{RoleCashier}, Office: "A", Offices: []auth.Office{"A"},
	}
	disabledPack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	rec := serveCashOffice(t, NewCashOfficeHandler(st, disabledPack, clock.NewFixedClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))),
		principal, coChequeBody)
	assertCashOfficeProblem(t, rec, http.StatusNotFound, "")
	if rows := cashOfficeHistoryRows(t, st); rows != 0 {
		t.Fatalf("disabled cash office wrote %d history rows", rows)
	}
	pack := cashOfficePack(t, "2026-05-31")
	past := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	rec = serveCashOffice(t, NewCashOfficeHandler(st, pack, clock.NewFixedClock(past)),
		principal, coChequeBody)
	assertCashOfficeProblem(t, rec, http.StatusConflict, string(domain.ReasonModeSunset))
	if rows := cashOfficeHistoryRows(t, st); rows != 0 {
		t.Fatalf("refused payment wrote %d history rows", rows)
	}
	before := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	rec = serveCashOffice(t, NewCashOfficeHandler(st, pack, clock.NewFixedClock(before)),
		principal, coChequeBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("accepted cash office payment = %d %s", rec.Code, rec.Body)
	}
	var payment CashOfficePayment
	if err := json.Unmarshal(rec.Body.Bytes(), &payment); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(payment.Reference, cashOfficeReferencePrefix) ||
		payment.Mode != coChequeMode || payment.Amount != "125.50" || payment.RecordedOn != "2026-05-30" {
		t.Fatalf("payment = %+v", payment)
	}
	if rows := cashOfficeHistoryRows(t, st); rows != 1 {
		t.Fatalf("accepted payment wrote %d history rows, want 1", rows)
	}
	var action, nextState, actor string
	if err := st.QueryRow(ctx, `SELECT action, next_state, actor FROM history_record
		WHERE target = $1 AND target_kind = 'cash_office_payment'`,
		payment.Reference).Scan(&action, &nextState, &actor); err != nil {
		t.Fatal(err)
	}
	if action != cashOfficeRecordAction || nextState != "recorded" || actor != "cashier-1" {
		t.Fatalf("history = %s %s %s", action, nextState, actor)
	}
	cancelled, cancel := context.WithCancel(cashOfficeContext(t, principal))
	cancel()
	req := httptest.NewRequestWithContext(cancelled, http.MethodPost, CashOfficePaymentsPath,
		strings.NewReader(coChequeBody))
	cancelledRec := httptest.NewRecorder()
	NewCashOfficeHandler(st, pack, clock.NewFixedClock(before)).ServeHTTP(cancelledRec, req)
	if cancelledRec.Code != http.StatusInternalServerError {
		t.Fatalf("cancelled record = %d %s, want 500", cancelledRec.Code, cancelledRec.Body)
	}
}

func cashOfficeHistoryRows(t *testing.T, st *Store) int {
	t.Helper()
	var rows int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'cash_office_payment'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}
