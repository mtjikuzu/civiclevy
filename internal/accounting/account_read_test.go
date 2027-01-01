package accounting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	accountURL = "/api/v1/taxpayer-accounts/"
	journalURL = "/api/v1/journals/"
)

func accountOfficer() auth.Principal {
	return auth.Principal{ID: "staff", Roles: []auth.Role{"accounting_officer"}, Office: "A", Offices: []auth.Office{"A", "B"}}
}

func getLedgerResource(t *testing.T, h http.Handler, actor auth.Principal, path string, status int, body any) {
	t.Helper()
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), path), actor)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
	if rec.Code != status {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
	}
	if status == http.StatusOK && rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("cacheable account data")
	}
	if body != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), body); err != nil {
			t.Fatal(err)
		}
	}
}

const accountOwner = "owner"

func TestAccountComponentsAndMandate(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	path := accountURL + f.account.Reference
	actor := auth.Principal{ID: "agent", Roles: []auth.Role{auth.RoleApplicant}}
	m := AccountMandate{Representative: actor.ID, Client: "tp-1", State: "accepted", ValidFrom: "2026-01-01", ValidUntil: "2027-01-01"}
	lookup := func(context.Context, string, domain.PrincipalID) (domain.PrincipalID, []AccountMandate, error) {
		return accountOwner, []AccountMandate{m}, nil
	}
	h := NewAccountHandler(f.store, f.pack, f.clock, lookup, projectedOffice)
	var p api.Problem
	getLedgerResource(t, h, actor, path, http.StatusForbidden, &p)
	if len(p.Errors) != 1 || p.Errors[0].Reason != "mandate_action_missing" {
		t.Fatalf("agent refusal = %+v", p)
	}
	m.Actions = []string{readAccount}
	var account accountDetail
	getLedgerResource(t, h, actor, path, http.StatusOK, &account)
	if account.Revision != 0 || account.Components == nil || len(account.Components) != 0 {
		t.Fatalf("empty account = %+v", account)
	}
	if _, err := f.post(t.Context(), f.entry("return")); err != nil {
		t.Fatal(err)
	}
	payment, err := f.post(t.Context(), f.payment())
	if err != nil {
		t.Fatal(err)
	}
	getLedgerResource(t, h, actor, path, http.StatusOK, &account)
	if account.Revision != 2 || len(account.Components) != 2 || account.Components[0].Balance != "-12.34" ||
		account.Components[1] != (componentBalance{"TAXLB", "12.34", "0.00", "12.34"}) {
		t.Fatalf("agent balance = %+v", account)
	}
	f.pack.FractionalDigits = -1
	getLedgerResource(t, h, actor, path, http.StatusInternalServerError, nil)
	f.pack.FractionalDigits = 2
	getLedgerResource(t, h, auth.Principal{ID: "maker", Roles: []auth.Role{auth.RoleMaker}}, path, http.StatusForbidden, nil)
	actor.ID = "other"
	getLedgerResource(t, h, actor, path, http.StatusNotFound, nil)
	getLedgerResource(t, h, actor, accountURL+"unknown", http.StatusNotFound, nil)
	if _, err := f.store.Exec(t.Context(), "INSERT INTO registration_view VALUES ('reg-1','vat','tp-1','A','active','active',1)"); err != nil {
		t.Fatal(err)
	}
	var j journalDetail
	getLedgerResource(t, h, accountOfficer(), journalURL+payment.Reference, http.StatusOK, &j)
	if len(j.Entries) != 1 || len(j.Entries[0].Lines) != 2 || j.Entries[0].Lines[1].Credit != "CR-7" {
		t.Fatalf("payment journal = %+v", j)
	}
	actor.ID = accountOwner
	getLedgerResource(t, h, actor, path, http.StatusOK, nil)
	h = NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	getLedgerResource(t, h, actor, path, http.StatusServiceUnavailable, nil)
	h = NewAccountHandler(nil, f.pack, f.clock, nil, projectedOffice)
	getLedgerResource(t, h, actor, path, http.StatusServiceUnavailable, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("account POST = %d", rec.Code)
	}
}

func TestJournalRequiresEveryOffice(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	other := f.entry("remote")
	other.Parts[0].Debit = postingTarget{AccountID: f.openSecondAccount(t), LiabilityID: 43}
	j, err := f.post(ctx, f.entry("local"), other)
	if err != nil {
		t.Fatal(err)
	}
	path := journalURL + j.Reference
	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	actor := accountOfficer()
	getLedgerResource(t, h, actor, journalURL+"unknown", http.StatusNotFound, nil)
	getLedgerResource(t, h, auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}, path, http.StatusForbidden, nil)
	getLedgerResource(t, h, actor, path, http.StatusForbidden, nil)
	_, err = f.store.Exec(ctx, `INSERT INTO registration_view VALUES
		('reg-1','vat','tp-1','A','active','active',1),('reg-2','vat','tp-2','B','active','active',1)`)
	if err != nil {
		t.Fatal(err)
	}
	getLedgerResource(t, h, actor, path, http.StatusNotFound, nil)
	if _, err := f.store.Exec(ctx, "UPDATE registration_view SET office='A' WHERE office='B'"); err != nil {
		t.Fatal(err)
	}
	var detail journalDetail
	getLedgerResource(t, h, actor, path, http.StatusOK, &detail)
	if detail.Reference != j.Reference || !detail.RecordedAt.Equal(j.RecordedAt) || len(detail.Entries) != 2 ||
		detail.Entries[0].BusinessReference != "local" || detail.Entries[1].BusinessReference != "remote" {
		t.Fatalf("journal = %+v", detail)
	}
	lines := detail.Entries[0].Lines
	if len(lines) != 2 || lines[0].Side != "debit" || lines[0].Amount != "12.34" || lines[0].Account != f.account.Reference ||
		lines[0].Liability != "LIAB-42" || lines[1].Side != "credit" || lines[1].Account != "" {
		t.Fatalf("lines = %+v", lines)
	}
	f.pack.FractionalDigits = -1
	getLedgerResource(t, h, actor, path, http.StatusInternalServerError, nil)
	checkReadAudit(t, f.store, path, audit.ActionProtectedRead, f.account.Reference, audit.OutcomeSuccess)
}

func TestNilAssessmentJournalUsesLiabilityOffice(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("NIL", 0))
	var ref, account string
	if err := f.store.QueryRow(t.Context(), "SELECT journal_reference, account_reference FROM ledger_journal CROSS JOIN taxpayer_account").Scan(&ref, &account); err != nil {
		t.Fatal(err)
	}
	h := NewAccountHandler(f.store, f.Pack, f.Clock, nil, projectedOffice)
	actor := accountOfficer()
	path := journalURL + ref
	list := "/api/v1/registrations/" + f.Registration + "/taxpayer-accounts"
	_, err := f.store.Exec(t.Context(), `INSERT INTO registration_view VALUES ($1,'vat',$2,'B','active','active',1)`, f.Registration, f.Taxpayer)
	if err != nil {
		t.Fatal(err)
	}
	for _, resource := range []string{list, accountURL + account, path} {
		getLedgerResource(t, h, actor, resource, http.StatusNotFound, nil)
	}
	actor.Office = "B"
	var accounts []accountSummary
	getLedgerResource(t, h, actor, list, http.StatusOK, &accounts)
	if len(accounts) != 1 || accounts[0].Reference != account {
		t.Fatalf("list = %+v", accounts)
	}
	var j journalDetail
	getLedgerResource(t, h, actor, path, http.StatusOK, &j)
	if len(j.Entries) != 1 || !j.Entries[0].Nil || j.Entries[0].Lines == nil || len(j.Entries[0].Lines) != 0 {
		t.Fatalf("nil entry = %+v", j)
	}
}
