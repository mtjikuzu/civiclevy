package accounting

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const balanceURL = "/api/v1/taxpayers/tp-1/account-balance"

func TestConsolidatedBalanceAtOneCutoff(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("assessed"), f.payment()); err != nil {
		t.Fatal(err)
	}
	_, err := f.store.Exec(ctx, `INSERT INTO taxpayer_account(registration_reference,taxpayer_reference,tax_type,currency)
		VALUES ('reg-2','tp-1','paye',$1)`, f.pack.Currency)
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(context.Context, string, domain.PrincipalID) (domain.PrincipalID, []AccountMandate, error) {
		return "owner", nil, nil
	}
	h := NewAccountHandler(f.store, f.pack, f.clock, lookup)
	actor := auth.Principal{ID: "owner", Roles: []auth.Role{auth.RoleApplicant}}
	var b ConsolidatedBalance
	getLedgerResource(t, h, actor, balanceURL, http.StatusOK, &b)
	if len(b.Accounts) != 2 || b.Accounts[0].Revision != 0 || b.Accounts[1].Revision != 1 || b.Balance != "0.00" ||
		b.CollectableArrears != f.amount.String() || !b.Accounts[1].Unpaid {
		t.Fatalf("unassigned credit changed arrears: %+v", b)
	}
	past := f.clock.Now().Add(-time.Second)
	getLedgerResource(t, h, actor, balanceURL+"?recorded_at="+past.Format(time.RFC3339), http.StatusOK, &b)
	if !b.Cutoff.Equal(past) || b.Accounts[1].Revision != 0 || b.CollectableArrears != b.Balance {
		t.Fatalf("historical answer = %+v", b)
	}
	getLedgerResource(t, h, actor, balanceURL+"?recorded_at=invalid", http.StatusUnprocessableEntity, nil)
	getLedgerResource(t, h, actor, "/api/v1/taxpayers/unknown/account-balance", http.StatusNotFound, nil)
	f.pack.FractionalDigits = -1
	getLedgerResource(t, h, actor, balanceURL, http.StatusServiceUnavailable, nil)
	actor.ID = "stranger"
	getLedgerResource(t, h, actor, balanceURL, http.StatusNotFound, nil)
}

func TestConsolidatedBalanceOfficeAndIncompleteRead(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	h := NewAccountHandler(f.store, f.pack, f.clock, nil)
	getLedgerResource(t, h, auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}, balanceURL, http.StatusServiceUnavailable, nil)
	actor := accountOfficer()
	getLedgerResource(t, h, auth.Principal{ID: "unrelated", Roles: []auth.Role{auth.RoleMaker}}, balanceURL, http.StatusForbidden, nil)
	getLedgerResource(t, h, actor, balanceURL, http.StatusForbidden, nil)
	if _, err := f.store.Exec(t.Context(), "INSERT INTO registration_view VALUES ('reg-1','vat','tp-1','A','active','active',1)"); err != nil {
		t.Fatal(err)
	}
	getLedgerResource(t, h, actor, balanceURL, http.StatusOK, nil)
	checkReadAudit(t, f.store, balanceURL, audit.ActionProtectedRead, f.account.Reference, audit.OutcomeSuccess)
	f.balanceFixtureSQL(t, "CREATE TABLE accounting.import_progress (state text); GRANT SELECT ON accounting.import_progress TO civiclevy_accounting_runtime")
	var p api.Problem
	getLedgerResource(t, h, actor, balanceURL, http.StatusServiceUnavailable, &p)
	if len(p.Errors) != 1 || p.Errors[0].Reason != "balance_incomplete" {
		t.Fatalf("missing import progress = %+v", p)
	}
}

func TestBalanceReadOnlyAndUnavailable(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	h := NewAccountHandler(nil, f.Pack, f.Clock, nil)
	var p api.Problem
	getLedgerResource(t, h, auth.Principal{}, balanceURL, http.StatusServiceUnavailable, &p)
	if len(p.Errors) != 1 || p.Errors[0].Reason != "balance_unavailable" {
		t.Fatalf("unavailable store = %+v", p)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, balanceURL, nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST = %d", w.Code)
	}
}
