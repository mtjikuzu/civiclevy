package accounting

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func statementLookup() ScopeLookup {
	return func(context.Context, string, domain.PrincipalID) (domain.PrincipalID, []AccountMandate, error) {
		return accountOwner, nil, nil
	}
}

func requireStatementIssue(t *testing.T, problem api.Problem, pointer, reason string) {
	t.Helper()
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("problem issues = %+v, want %s %s", problem.Errors, pointer, reason)
}

func TestStatementQueryParsing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	query, err := parseStatementQuery(url.Values{
		"from": {"2026-01-01"}, "to": {"2026-12-31"}, "as_of": {"2026-06-30"},
		"recorded_before": {"2026-06-30T01:00:00+01:00"},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if query.from != "2026-01-01" || query.to != "2026-12-31" || query.asOf == nil || *query.asOf != "2026-06-30" ||
		query.recordedBefore == nil || !query.recordedBefore.Equal(time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("parsed query = %+v", query)
	}
	_, err = parseStatementQuery(url.Values{"from": {"2026-02-01"}, "to": {"2026-01-01"}}, now)
	if err == nil || err.Error() != "range_invalid" {
		t.Fatalf("inverted range error = %v", err)
	}
}

func TestInterimStatementAsOfRangeAndTotals(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.clock = clock.NewFixedClock(time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC))
	if _, err := f.post(ctx, f.entry("return")); err != nil {
		t.Fatal(err)
	}
	f.clock = clock.NewFixedClock(time.Date(2026, 6, 16, 10, 0, 0, 0, time.UTC))
	payment := f.payment()
	payment.EffectiveOn = "2026-02-16"
	if _, err := f.post(ctx, payment); err != nil {
		t.Fatal(err)
	}
	f.clock = clock.NewFixedClock(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	actor := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	h := NewAccountHandler(f.store, f.pack, f.clock, statementLookup(), projectedOffice)
	base := accountURL + f.account.Reference + "/statement"
	get := func(query string) AccountStatement {
		t.Helper()
		var got AccountStatement
		getLedgerResource(t, h, actor, base+"?"+query, http.StatusOK, &got)
		return got
	}

	before := get("from=2026-01-01&to=2026-12-31&recorded_before=2026-06-01T00:00:00Z")
	if before.OpeningBalance != "0.00" || before.ClosingBalance != "0.00" || len(before.Lines) != 0 ||
		before.RecordedBefore == nil || !before.RecordedBefore.Equal(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("before recording cutoff = %+v", before)
	}
	after := get("from=2026-01-01&to=2026-12-31&recorded_before=2026-06-30T00:00:00Z")
	if after.OpeningBalance != "0.00" || after.ClosingBalance != "0.00" || len(after.Lines) != 2 {
		t.Fatalf("after recording cutoff = %+v", after)
	}
	first, second := after.Lines[0], after.Lines[1]
	if first.EffectiveOn != "2026-01-25" || first.Debit != "12.34" || first.Credit != "0.00" ||
		first.BusinessReference != "return" || first.Source != testFiling || first.Component != "TAXLB" ||
		second.EffectiveOn != "2026-02-16" || second.Debit != "0.00" || second.Credit != "12.34" ||
		second.Kind != "payment" {
		t.Fatalf("ordered lines = %+v", after.Lines)
	}

	rangeOnly := get("from=2026-02-01&to=2026-02-28")
	if rangeOnly.OpeningBalance != "12.34" || rangeOnly.ClosingBalance != "0.00" ||
		len(rangeOnly.Lines) != 1 || rangeOnly.Lines[0].EffectiveOn != "2026-02-16" ||
		rangeOnly.AsOf != "" || rangeOnly.RecordedBefore != nil {
		t.Fatalf("range statement = %+v", rangeOnly)
	}
	asOf := get("from=2026-01-01&to=2026-12-31&as_of=2026-01-31")
	if asOf.AsOf != "2026-01-31" || asOf.ClosingBalance != "12.34" ||
		len(asOf.Lines) != 1 || asOf.Lines[0].EffectiveOn != "2026-01-25" {
		t.Fatalf("as_of statement = %+v", asOf)
	}
	capped := get("from=2026-02-01&to=2026-02-28&as_of=2026-01-31")
	if capped.OpeningBalance != "12.34" || capped.ClosingBalance != "12.34" || len(capped.Lines) != 0 {
		t.Fatalf("as_of before range = %+v", capped)
	}

	var problem api.Problem
	getLedgerResource(t, h, actor, base+"?from=2026-03-01&to=2026-02-01", http.StatusUnprocessableEntity, &problem)
	requireStatementIssue(t, problem, "/from", "range_invalid")
	problem = api.Problem{}
	getLedgerResource(t, h, actor, base+"?from=2026-01-01&to=2026-12-31&recorded_before=2026-07-02T00:00:00Z",
		http.StatusUnprocessableEntity, &problem)
	requireStatementIssue(t, problem, "/recorded_before", "cutoff_in_future")

	for _, tc := range []struct{ query, pointer, reason string }{
		{"to=2026-12-31", "/from", "range_invalid"},
		{"from=not-a-date&to=2026-12-31", "/from", "range_invalid"},
		{"from=2026-01-01", "/to", "range_invalid"},
		{"from=2026-01-01&to=2026-12-31&as_of=bad", "/as_of", "range_invalid"},
		{"from=2026-01-01&to=2026-12-31&recorded_before=2026-06-01", "/recorded_before", "invalid_format"},
	} {
		problem = api.Problem{}
		getLedgerResource(t, h, actor, base+"?"+tc.query, http.StatusUnprocessableEntity, &problem)
		requireStatementIssue(t, problem, tc.pointer, tc.reason)
	}
	f.pack.FractionalDigits = -1
	getLedgerResource(t, h, actor, base+"?from=2026-01-01&to=2026-12-31", http.StatusInternalServerError, nil)
}

func TestInterimStatementScopeAndAudit(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	actor := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	h := NewAccountHandler(f.store, f.pack, f.clock, statementLookup(), projectedOffice)
	base := accountURL + f.account.Reference + "/statement"
	query := "?from=2026-01-01&to=2026-01-31"
	var statement AccountStatement
	getLedgerResource(t, h, actor, base+query, http.StatusOK, &statement)
	if statement.Account != f.account.Reference || statement.Currency != f.pack.Currency ||
		statement.Lines == nil || len(statement.Lines) != 0 {
		t.Fatalf("empty statement = %+v", statement)
	}
	other := actor
	other.ID = "other"
	getLedgerResource(t, h, other, base+query, http.StatusNotFound, nil)
	getLedgerResource(t, h, auth.Principal{ID: "maker", Roles: []auth.Role{auth.RoleMaker}},
		base+query, http.StatusForbidden, nil)
	getLedgerResource(t, h, actor, accountURL+"unknown/statement"+query, http.StatusNotFound, nil)
	getLedgerResource(t, NewAccountHandler(nil, f.pack, f.clock, nil, projectedOffice), actor, base+query, http.StatusServiceUnavailable, nil)
	rec := httptest.NewRecorder()
	NewAccountHandler(nil, f.pack, f.clock, nil, projectedOffice).ServeHTTP(rec,
		httptest.NewRequestWithContext(t.Context(), http.MethodPost, base+query, nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("statement POST = %d", rec.Code)
	}
	getLedgerResource(t, NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice), actor, base+query, http.StatusServiceUnavailable, nil)

	if _, err := f.store.Exec(ctx, "INSERT INTO registration_view VALUES ('reg-1','vat','tp-1','A','active','active',1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.post(ctx, f.entry("return")); err != nil {
		t.Fatal(err)
	}
	officer := accountOfficer()
	getLedgerResource(t, h, officer, base+query, http.StatusOK, &statement)
	if len(statement.Lines) != 1 || statement.Lines[0].EffectiveOn != "2026-01-25" ||
		statement.ClosingBalance != "12.34" {
		t.Fatalf("officer statement = %+v", statement)
	}
	var reads int
	err := f.store.QueryRow(ctx, `SELECT count(*) FROM core.audit_record WHERE target_kind='account' AND target=$1
		AND actor='staff' AND office='A' AND action=$2 AND reason=$3`,
		f.account.Reference, audit.ActionProtectedRead, readAccount).Scan(&reads)
	if err != nil || reads != 1 {
		t.Fatalf("protected reads = %d, err = %v", reads, err)
	}
	if _, err := f.store.Exec(ctx, "UPDATE registration_view SET office='B'"); err != nil {
		t.Fatal(err)
	}
	getLedgerResource(t, h, officer, base+query, http.StatusNotFound, nil)
}
