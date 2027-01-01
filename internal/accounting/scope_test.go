package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestAccountReadScope(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := clock.NewFixedClock(time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	p, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(ctx, storetest.AccountingURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(ctx); err != nil {
		t.Fatal(err)
	}
	read := AccountRead{
		Taxpayer: "client-1", Owner: "owner", TaxType: "vat",
		Actor: auth.Principal{ID: "owner", Roles: []auth.Role{auth.RoleApplicant}},
	}
	err = st.QueryRow(ctx, `INSERT INTO taxpayer_account
		(registration_reference, tax_type, taxpayer_reference, currency)
		VALUES ('reg-1', $1, $2, $3) RETURNING account_reference`, read.TaxType, read.Taxpayer, p.Currency).Scan(&read.Account)
	if err != nil {
		t.Fatal(err)
	}
	check := func(id string, want error, reason domain.Code) {
		t.Helper()
		read.RequestID = id
		err := read.Authorize(ctx, st, p, c, projectedOffice)
		if !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", id, err, want)
		}
		var problem *domain.Error
		if reason != "" && (!errors.As(err, &problem) || problem.Reason() != reason) {
			t.Fatalf("%s: got %v, want reason %q", id, err, reason)
		}
	}

	check("owner", nil, "")
	read.Actor.ID = "agent"
	check("another-taxpayer", domain.ErrNotFound, "")
	m := AccountMandate{
		Representative: read.Actor.ID, Client: read.Taxpayer, State: "accepted",
		ValidFrom: "2026-06-15", ValidUntil: "2026-06-16",
		Actions: []string{"read_profile"}, TaxTypes: []string{read.TaxType},
	}
	const missing domain.Code = "mandate_action_missing"
	read.Mandates = []AccountMandate{m}
	check("missing-action", domain.ErrForbidden, missing)
	m.Actions = []string{"read_account"}
	read.Mandates = append(read.Mandates, m)
	check("covered", nil, "")
	read.Mandates = nil

	read.Actor = auth.Principal{ID: "staff", Roles: []auth.Role{auth.RoleMaker}, Office: "A", Offices: []auth.Office{"A", "B"}}
	check("unrelated-role", domain.ErrForbidden, domain.ReasonRoleMissing)
	read.Actor.Roles = []auth.Role{"accounting_officer"}
	account := read.Account
	read.Account = "unknown-account"
	check("unknown-account", domain.ErrNotFound, "")
	read.Account = ""
	check("missing-account", domain.ErrNotFound, "")
	read.Account = account
	checkMissingOffice(t, read, st, p, c)
	_, err = st.Exec(ctx, `INSERT INTO registration_view
		(registration_reference, tax_type, taxpayer_reference, office, registration_status, tax_type_status, registry_revision)
		VALUES ('reg-1', $1, $2, 'B', 'active', 'active', 1)`, read.TaxType, read.Taxpayer)
	if err != nil {
		t.Fatal(err)
	}
	check("inactive-office", domain.ErrNotFound, "")
	checkReadAudit(t, st, "inactive-office", audit.ActionRefusal, "account", audit.OutcomeDenied)
	if _, err := st.Exec(ctx, "UPDATE registration_view SET office='A'"); err != nil {
		t.Fatal(err)
	}
	check("officer", nil, "")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := read.Authorize(cancelled, st, p, c, projectedOffice); !errors.Is(err, context.Canceled) {
		t.Fatalf("officer read without a committed audit = %v, want cancellation", err)
	}
	delete(p.Permissions, readAccount)
	check("permission-removed", domain.ErrForbidden, domain.ReasonRoleMissing)
	checkReadAudit(t, st, "officer", audit.ActionProtectedRead, read.Account, audit.OutcomeSuccess)
}

func checkMissingOffice(t *testing.T, read AccountRead, st *Store, p *countrypack.Pack, c clock.Clock) {
	t.Helper()
	ctx := t.Context()
	read.RequestID = "unknown"
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	api.WriteErrorProblem(rec, req, read.Authorize(ctx, st, p, c, projectedOffice))
	var body api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusForbidden ||
		len(body.Errors) != 1 || body.Errors[0].Reason != "office_scope_unknown" {
		t.Fatalf("missing registration: %d %s", rec.Code, rec.Body)
	}
	checkReadAudit(t, st, "unknown", audit.ActionRefusal, "account", audit.OutcomeDenied)
}

func checkReadAudit(t *testing.T, st *Store, id, action, target, outcome string) {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM core.audit_record
		WHERE request_id=$1 AND action=$2 AND target=$3 AND outcome=$4
		AND actor='staff' AND office='A' AND channel='staff' AND target_kind='account'`,
		id, action, target, outcome).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("%s audit count = %d, %v", id, count, err)
	}
}

func TestAccountMandateScope(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	p, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	read := AccountRead{Actor: auth.Principal{ID: "agent"}, Taxpayer: "client", TaxType: "vat"}
	const today = "2026-06-15"
	for _, tc := range []struct {
		name   string
		change func(*AccountMandate)
		want   domain.Code
	}{
		{"all enabled types", func(m *AccountMandate) { m.TaxTypes = nil }, ""},
		{"another type", func(m *AccountMandate) { m.TaxTypes = []string{"paye"} }, domain.CodeForbidden},
		{"exclusive end", func(m *AccountMandate) { m.ValidUntil = today }, domain.CodeForbidden},
		{"future", func(m *AccountMandate) { m.ValidFrom = "2026-06-16" }, domain.CodeForbidden},
		{"revoked", func(m *AccountMandate) { m.State = "revoked" }, domain.CodeForbidden},
		{"another agent", func(m *AccountMandate) { m.Representative = "other" }, domain.CodeNotFound},
		{"another client", func(m *AccountMandate) { m.Client = "other" }, domain.CodeNotFound},
	} {
		m := AccountMandate{
			Representative: read.Actor.ID, Client: read.Taxpayer, State: "accepted",
			ValidFrom: "2026-06-01", ValidUntil: "2026-06-30",
			Actions: []string{readAccount}, TaxTypes: []string{read.TaxType},
		}
		tc.change(&m)
		read.Mandates = []AccountMandate{m}
		var got domain.Code
		if denied := read.checkMandates(p, today); denied != nil {
			got = denied.Code()
		}
		if got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
