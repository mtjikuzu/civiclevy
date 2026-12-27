package accounting

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const consolidatedURL = "/api/v1/taxpayers/tp-1/account-statement"

func (f postingFixture) secondAccount(t *testing.T, taxpayer string) TaxpayerAccount {
	t.Helper()
	var account TaxpayerAccount
	err := f.store.QueryRow(t.Context(), `INSERT INTO taxpayer_account
		(registration_reference, taxpayer_reference, tax_type, currency)
		VALUES ('reg-2', $1, 'vat', $2)
		RETURNING id, account_reference, revision`, taxpayer, f.pack.Currency).
		Scan(&account.ID, &account.Reference, &account.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(t.Context(), acctest.InsertLiability, 43, account.ID); err != nil {
		t.Fatal(err)
	}
	return account
}

func (f postingFixture) accountEntry(ref string, accountID, liabilityID int64) postingEntry {
	entry := f.entry(ref)
	entry.Parts = []postingPart{{Amount: f.amount, TaxType: "vat", Component: "TAXLB",
		Debit: postingTarget{AccountID: accountID, LiabilityID: liabilityID}}}
	return entry
}

func sectionByAccount(stmt ConsolidatedStatement) map[string]ConsolidatedStatementAccount {
	sections := make(map[string]ConsolidatedStatementAccount, len(stmt.Accounts))
	for _, section := range stmt.Accounts {
		sections[section.Account] = section
	}
	return sections
}

func consolidatedStatementFixture(t *testing.T) (postingFixture, TaxpayerAccount) {
	t.Helper()
	f := newPostingFixture(t)
	ctx := t.Context()
	second := f.secondAccount(t, "tp-1")
	postAt := func(at time.Time, entries ...postingEntry) {
		t.Helper()
		f.clock = clock.NewFixedClock(at)
		if _, err := f.post(ctx, entries...); err != nil {
			t.Fatal(err)
		}
	}
	postAt(time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC), f.entry("return-1"))
	payment := f.payment()
	payment.EffectiveOn = "2026-02-16"
	postAt(time.Date(2026, 6, 16, 10, 0, 0, 0, time.UTC), payment)
	postAt(time.Date(2026, 6, 17, 10, 0, 0, 0, time.UTC), f.accountEntry("return-2a", second.ID, 43))
	postAt(time.Date(2026, 6, 20, 10, 0, 0, 0, time.UTC), f.accountEntry("return-2b", second.ID, 43))
	f.clock = clock.NewFixedClock(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	return f, second
}

func TestConsolidatedStatementMatchesInterimAndTotals(t *testing.T) {
	t.Parallel()
	f, second := consolidatedStatementFixture(t)
	actor := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	h := NewAccountHandler(f.store, f.pack, f.clock, statementLookup())
	base := "?from=2026-01-01&to=2026-12-31"
	recorded := "&recorded_before=2026-06-30T00:00:00Z"
	assertConsolidatedFull(t, h, actor, f, second, base, recorded)
	assertConsolidatedAsOf(t, h, actor, f, second, base)
	assertConsolidatedPastCutoff(t, h, actor, f, second, base)
	assertConsolidatedValidation(t, h, actor, base)
	f.pack.FractionalDigits = -1
	getLedgerResource(t, h, actor, consolidatedURL+base, http.StatusInternalServerError, nil)
}

func assertConsolidatedFull(t *testing.T, h http.Handler, actor auth.Principal, f postingFixture, second TaxpayerAccount, base, recorded string) {
	t.Helper()
	var full ConsolidatedStatement
	getLedgerResource(t, h, actor, consolidatedURL+base+recorded, http.StatusOK, &full)
	if full.Taxpayer != "tp-1" || full.Currency != f.pack.Currency ||
		full.From != "2026-01-01" || full.To != "2026-12-31" ||
		full.RecordedBefore == nil || !full.RecordedBefore.Equal(time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)) ||
		len(full.Accounts) != 2 {
		t.Fatalf("full statement = %+v", full)
	}
	for _, section := range full.Accounts {
		var interim AccountStatement
		getLedgerResource(t, h, actor, accountURL+section.Account+"/statement"+base+recorded, http.StatusOK, &interim)
		if section.OpeningBalance != interim.OpeningBalance || section.ClosingBalance != interim.ClosingBalance ||
			len(section.Lines) != len(interim.Lines) || section.Registration == "" || section.TaxType != "vat" {
			t.Fatalf("section %+v differs from interim %+v", section, interim)
		}
	}
	fullSections := sectionByAccount(full)
	if fullSections[f.account.Reference].ClosingBalance != "0.00" ||
		fullSections[second.Reference].ClosingBalance != "24.68" ||
		full.TotalOpeningBalance != "0.00" || full.TotalDebit != "37.02" || full.TotalCredit != "12.34" ||
		full.TotalClosingBalance != "24.68" || full.CollectableArrears != "37.02" ||
		full.HeldAmounts != "0.00" || full.Credit != "0.00" {
		t.Fatalf("full totals = %+v", full)
	}
}

func assertConsolidatedAsOf(t *testing.T, h http.Handler, actor auth.Principal, f postingFixture, second TaxpayerAccount, base string) {
	t.Helper()
	var asOf ConsolidatedStatement
	getLedgerResource(t, h, actor, consolidatedURL+base+"&as_of=2026-01-31", http.StatusOK, &asOf)
	if asOf.AsOf != "2026-01-31" || asOf.TotalClosingBalance != "37.02" || asOf.TotalDebit != "37.02" ||
		asOf.TotalCredit != "0.00" || asOf.CollectableArrears != "37.02" || asOf.Credit != "0.00" {
		t.Fatalf("as_of statement = %+v", asOf)
	}
	var capped ConsolidatedStatement
	getLedgerResource(t, h, actor, consolidatedURL+"?from=2026-02-01&to=2026-02-28&as_of=2026-01-31", http.StatusOK, &capped)
	cappedSections := sectionByAccount(capped)
	if len(capped.Accounts) != 2 ||
		cappedSections[f.account.Reference].OpeningBalance != "12.34" ||
		cappedSections[f.account.Reference].ClosingBalance != "12.34" ||
		len(cappedSections[f.account.Reference].Lines) != 0 ||
		cappedSections[second.Reference].OpeningBalance != "24.68" ||
		cappedSections[second.Reference].ClosingBalance != "24.68" ||
		capped.TotalOpeningBalance != "37.02" || capped.TotalClosingBalance != "37.02" ||
		capped.TotalDebit != "0.00" || capped.TotalCredit != "0.00" || capped.CollectableArrears != "37.02" {
		t.Fatalf("capped statement = %+v", capped)
	}
}

func assertConsolidatedPastCutoff(t *testing.T, h http.Handler, actor auth.Principal, f postingFixture, second TaxpayerAccount, base string) {
	t.Helper()
	cutoff := time.Date(2026, 6, 18, 0, 0, 0, 0, time.UTC)
	var past ConsolidatedStatement
	getLedgerResource(t, h, actor, consolidatedURL+base+"&recorded_before="+cutoff.Format(time.RFC3339), http.StatusOK, &past)
	pastSections := sectionByAccount(past)
	if len(past.Accounts) != 2 ||
		pastSections[f.account.Reference].ClosingBalance != "0.00" ||
		pastSections[second.Reference].ClosingBalance != "12.34" ||
		len(pastSections[second.Reference].Lines) != 1 ||
		past.TotalDebit != "24.68" || past.TotalCredit != "12.34" ||
		past.TotalClosingBalance != "12.34" || past.CollectableArrears != "24.68" {
		t.Fatalf("past cutoff statement = %+v", past)
	}
	assertNoLinesAfter(t, past, cutoff)
}

func assertNoLinesAfter(t *testing.T, stmt ConsolidatedStatement, cutoff time.Time) {
	t.Helper()
	for _, section := range stmt.Accounts {
		for _, line := range section.Lines {
			if line.RecordedAt.After(cutoff) || line.BusinessReference == "return-2b" {
				t.Fatalf("line after recording cutoff: %+v", line)
			}
		}
	}
}

func assertConsolidatedValidation(t *testing.T, h http.Handler, actor auth.Principal, base string) {
	t.Helper()
	var problem api.Problem
	for _, tc := range []struct{ query, pointer, reason string }{
		{"?from=2026-03-01&to=2026-02-01", "/from", "range_invalid"},
		{"?to=2026-12-31", "/from", "range_invalid"},
		{"?from=not-a-date&to=2026-12-31", "/from", "range_invalid"},
		{"?from=2026-01-01", "/to", "range_invalid"},
		{base + "&as_of=bad", "/as_of", "range_invalid"},
		{base + "&recorded_before=2026-06-01", "/recorded_before", "invalid_format"},
		{base + "&recorded_before=2026-07-02T00:00:00Z", "/recorded_before", "cutoff_in_future"},
	} {
		problem = api.Problem{}
		getLedgerResource(t, h, actor, consolidatedURL+tc.query, http.StatusUnprocessableEntity, &problem)
		requireStatementIssue(t, problem, tc.pointer, tc.reason)
	}
}

func TestConsolidatedStatementScopeAuditAndClosingFacts(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	second := f.secondAccount(t, "tp-1")
	if _, err := f.store.Exec(ctx, `INSERT INTO registration_view VALUES
		('reg-1','vat','tp-1','A','active','active',1),
		('reg-2','vat','tp-1','A','active','active',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.post(ctx, f.payment()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(ctx, `INSERT INTO credit_reservation (credit_id,purpose,reference,amount_minor,reserved_at)
		VALUES (7,'refund','refund-1',500,$1)`, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.post(ctx, f.accountEntry("return-2", second.ID, 43)); err != nil {
		t.Fatal(err)
	}
	f.balanceFixtureSQL(t, `
		CREATE TABLE IF NOT EXISTS accounting.hold (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			source text NOT NULL,
			hold_reference text NOT NULL,
			kind text NOT NULL,
			account_id bigint NOT NULL REFERENCES accounting.taxpayer_account(id),
			liability_id bigint REFERENCES accounting.liability(id),
			amount_minor bigint,
			stops_interest boolean NOT NULL,
			stops_penalty boolean NOT NULL,
			stops_collection boolean NOT NULL,
			effective_from date NOT NULL,
			effective_to date,
			state text NOT NULL,
			revision integer NOT NULL DEFAULT 1,
			UNIQUE (source, hold_reference)
		);
		GRANT SELECT, INSERT ON accounting.hold TO civiclevy_accounting_runtime;`)
	if _, err := f.store.Exec(ctx, `INSERT INTO accounting.hold (source,hold_reference,kind,account_id,liability_id,
			amount_minor,stops_interest,stops_penalty,stops_collection,effective_from,state)
		VALUES ('audit','H-1','dispute',$1,43,200,false,false,true,'2026-01-01','active')`, second.ID); err != nil {
		t.Fatal(err)
	}

	actor := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	h := NewAccountHandler(f.store, f.pack, f.clock, statementLookup())
	query := "?from=2026-01-01&to=2026-12-31"
	var got ConsolidatedStatement
	getLedgerResource(t, h, actor, consolidatedURL+query, http.StatusOK, &got)
	sections := sectionByAccount(got)
	if len(got.Accounts) != 2 || sections[f.account.Reference].ClosingBalance != "-12.34" ||
		sections[second.Reference].ClosingBalance != "12.34" ||
		got.TotalOpeningBalance != "0.00" || got.TotalDebit != "12.34" || got.TotalCredit != "12.34" ||
		got.TotalClosingBalance != "0.00" || got.CollectableArrears != "12.34" ||
		got.HeldAmounts != "2.00" || got.Credit != "7.34" {
		t.Fatalf("statement = %+v", got)
	}

	other := actor
	other.ID = "other"
	getLedgerResource(t, h, other, consolidatedURL+query, http.StatusNotFound, nil)
	getLedgerResource(t, h, auth.Principal{ID: "maker", Roles: []auth.Role{auth.RoleMaker}},
		consolidatedURL+query, http.StatusForbidden, nil)
	getLedgerResource(t, h, actor, "/api/v1/taxpayers/unknown/account-statement"+query, http.StatusNotFound, nil)
	getLedgerResource(t, NewAccountHandler(nil, f.pack, f.clock, nil), actor, consolidatedURL+query, http.StatusServiceUnavailable, nil)
	getLedgerResource(t, NewAccountHandler(f.store, f.pack, f.clock, nil), actor, consolidatedURL+query, http.StatusServiceUnavailable, nil)
	rec := httptest.NewRecorder()
	NewAccountHandler(nil, f.pack, f.clock, nil).ServeHTTP(rec,
		httptest.NewRequestWithContext(ctx, http.MethodPost, consolidatedURL+query, nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("consolidated POST = %d", rec.Code)
	}

	officer := accountOfficer()
	getLedgerResource(t, h, officer, consolidatedURL+query, http.StatusOK, nil)
	var reads int
	err := f.store.QueryRow(ctx, `SELECT count(*) FROM core.audit_record WHERE target_kind='account'
		AND target IN ($1,$2) AND actor='staff' AND office='A' AND action=$3 AND reason=$4`,
		f.account.Reference, second.Reference, audit.ActionProtectedRead, readAccount).Scan(&reads)
	if err != nil || reads != 2 {
		t.Fatalf("protected reads = %d, err = %v", reads, err)
	}
	if _, err := f.store.Exec(ctx, "UPDATE registration_view SET office='C' WHERE registration_reference='reg-2'"); err != nil {
		t.Fatal(err)
	}
	getLedgerResource(t, h, officer, consolidatedURL+query, http.StatusNotFound, nil)
}
