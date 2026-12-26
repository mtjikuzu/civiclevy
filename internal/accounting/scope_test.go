package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestAccountReadScope(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := clock.NewFixedClock(time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	p, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(ctx, storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(ctx); err != nil {
		t.Fatal(err)
	}
	read := AccountRead{
		Account: "account-1", Taxpayer: "client-1", Owner: "owner", TaxType: "vat", Office: "A",
		Actor: auth.Principal{ID: "owner", Roles: []auth.Role{auth.RoleApplicant}},
	}
	check := func(id string, want error, reason domain.Code) {
		t.Helper()
		read.RequestID = id
		err := read.Authorize(ctx, st, p, c)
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
	read.Account = ""
	check("missing-account", domain.ErrNotFound, "")
	read.Account = "account-1"
	read.Office = "B"
	check("inactive-office", domain.ErrNotFound, "")
	read.Office = "A"
	check("officer", nil, "")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := read.Authorize(cancelled, st, p, c); !errors.Is(err, context.Canceled) {
		t.Fatalf("officer read without a committed audit = %v, want cancellation", err)
	}
	delete(p.Permissions, readAccount)
	check("permission-removed", domain.ErrForbidden, domain.ReasonRoleMissing)
	checkReadAudit(t, st, "officer", audit.ActionProtectedRead, read.Account, audit.OutcomeSuccess)
	checkReadAudit(t, st, "inactive-office", audit.ActionRefusal, "account", audit.OutcomeDenied)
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
	p, err := countrypack.Default(c)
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
