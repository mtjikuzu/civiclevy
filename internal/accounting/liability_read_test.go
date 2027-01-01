package accounting

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	liabilityURL       = "/api/v1/liabilities/"
	accountLiabilities = "/liabilities"
)

type liabilityReadFixture struct {
	postingFixture
}

func newLiabilityReadFixture(t *testing.T) liabilityReadFixture {
	t.Helper()
	f := newPostingFixture(t)
	noop := func(context.Context, MovementInstruction) error { return nil }
	handlers := []MovementHandler{
		{Kind: "assessment", Handle: noop},
		{Kind: "waiver", Handle: noop},
		{Kind: "write_off", Handle: noop},
	}
	handlers = append(handlers, ChargeHandlers(f.pack, f.clock)...)
	service, err := NewService(func(kind string) bool {
		_, err := f.pack.ResolvePostingRule(countrypack.PostingKey{Kind: kind}, f.pack.ValidFrom)
		return err == nil
	}, handlers...)
	if err != nil {
		t.Fatal(err)
	}
	f.service = service
	return liabilityReadFixture{f}
}

func (f liabilityReadFixture) money(t *testing.T, input string) domain.Money {
	t.Helper()
	money, err := f.pack.Money(input)
	if err != nil {
		t.Fatal(err)
	}
	return money
}

func (f liabilityReadFixture) postTax(t *testing.T, amount string) {
	t.Helper()
	entry := postingEntry{
		MovementInstruction: MovementInstruction{Kind: "assessment", Source: testFiling},
		BusinessReference:   "tax-1",
		EffectiveOn:         "2026-01-25",
		Parts: []postingPart{{Amount: f.money(t, amount), TaxType: "vat", Component: "TAXLB",
			Debit: postingTarget{AccountID: f.account.ID, LiabilityID: 42}}},
	}
	if _, err := f.post(t.Context(), entry); err != nil {
		t.Fatal(err)
	}
}

func (f liabilityReadFixture) postCharge(t *testing.T, component, due string) {
	t.Helper()
	request := ChargeRequest{
		LiabilityReference: "LIAB-42", Component: component,
		CoversFrom: "2026-01-01", CoversTo: "2026-01-31",
		Basis: f.money(t, "100.00"), Due: f.money(t, due),
	}
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := f.service.PostCharge(ctx, tx, request)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f liabilityReadFixture) creditEntry(t *testing.T, kind, reference, component, amount string) {
	t.Helper()
	entry := postingEntry{
		MovementInstruction: MovementInstruction{Kind: kind, Source: testAccounting},
		BusinessReference:   reference,
		EffectiveOn:         "2026-01-26",
		Parts: []postingPart{{Amount: f.money(t, amount), TaxType: "vat", Component: component,
			Credit: postingTarget{AccountID: f.account.ID, LiabilityID: 42}}},
	}
	if _, err := f.post(t.Context(), entry); err != nil {
		t.Fatal(err)
	}
}

func (f liabilityReadFixture) bill(t *testing.T) {
	t.Helper()
	f.postTax(t, "120.00")
	f.postCharge(t, "LPPEN", "15.00")
	f.postCharge(t, "INTRES", "5.00")
	f.creditEntry(t, "write_off", "clear-tax", "TAXLB", "20.00")
	f.creditEntry(t, "waiver", "clear-penalty", "LPPEN", "5.00")
}

func (f liabilityReadFixture) showOffice(t *testing.T) {
	t.Helper()
	if _, err := f.store.Exec(t.Context(), `INSERT INTO registration_view VALUES
		('reg-1','vat','tp-1','A','active','active',1)`); err != nil {
		t.Fatal(err)
	}
}

type holdSeed struct {
	source, reference, kind     string
	amount                      *int64
	stopsInterest, stopsPenalty bool
	stopsCollection             bool
	from                        string
	to                          *string
	state                       string
}

func seedHold(t *testing.T, st *Store, accountID int64, seed holdSeed) {
	t.Helper()
	var amountValue any
	if seed.amount != nil {
		amountValue = *seed.amount
	}
	toValue := ""
	if seed.to != nil {
		toValue = *seed.to
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO accounting.hold
			(source, hold_reference, kind, account_id, liability_id, amount_minor,
			 stops_interest, stops_penalty, stops_collection, effective_from, effective_to, state, revision)
			VALUES ($1,$2,$3,$4,42,$5,$6,$7,$8,$9::text::timestamptz,NULLIF($10,'')::text::timestamptz,$11,1)`,
			seed.source, seed.reference, seed.kind, accountID, amountValue,
			seed.stopsInterest, seed.stopsPenalty, seed.stopsCollection,
			seed.from, toValue, seed.state); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func assertMethodNotAllowed(t *testing.T, h http.Handler, path string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("%s POST = %d %s", path, rec.Code, rec.Body)
	}
}

func TestLiabilityReadShowsComponentsMatchingLines(t *testing.T) {
	t.Parallel()
	f := newLiabilityReadFixture(t)
	f.bill(t)
	f.showOffice(t)
	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	detailPath := liabilityURL + "LIAB-42"
	var detail liabilityDetail
	getLedgerResource(t, h, accountOfficer(), detailPath, http.StatusOK, &detail)
	if detail.LiabilityReference != "LIAB-42" || detail.AccountReference != f.account.Reference ||
		detail.Origin != "return" || detail.OriginReference != "vat_monthly" ||
		detail.PeriodStart != "2026-01-01" || detail.PeriodEnd != "2026-02-01" ||
		detail.Settlement != "open" || detail.DueOn != "2026-01-25" || detail.Revision != 1 ||
		detail.RegistrationReference != "reg-1" || detail.TaxpayerReference != "tp-1" ||
		detail.TaxType != "vat" || detail.Currency != f.pack.Currency {
		t.Fatalf("liability header = %+v", detail)
	}
	wantComponents := []liabilityComponent{
		{Component: "INTRES", Assessed: "5.00", Cleared: "0.00", Open: "5.00"},
		{Component: "LPPEN", Assessed: "15.00", Cleared: "5.00", Open: "10.00"},
		{Component: "TAXLB", Assessed: "120.00", Cleared: "20.00", Open: "100.00"},
	}
	if !slices.Equal(detail.Components, wantComponents) {
		t.Fatalf("components = %+v, want %+v", detail.Components, wantComponents)
	}
	if detail.Assessed != "140.00" || detail.Cleared != "25.00" || detail.Open != "115.00" ||
		detail.Held != "0.00" || detail.Collectable != "115.00" {
		t.Fatalf("liability totals = %+v", detail.liabilitySummary)
	}
	if len(detail.DueDates) != 1 || detail.DueDates[0].DueOn != "2026-01-25" ||
		detail.DueDates[0].StatutoryDueOn != "2026-01-25" || detail.DueDates[0].Cause != "first_posting" ||
		!detail.DueDates[0].RecordedAt.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("due dates = %+v", detail.DueDates)
	}
	var lppenJournal, intresJournal string
	err := f.store.QueryRow(t.Context(), `SELECT
		coalesce(max(j.journal_reference) FILTER (WHERE c.component='LPPEN'),''),
		coalesce(max(j.journal_reference) FILTER (WHERE c.component='INTRES'),'')
		FROM charge c JOIN ledger_entry e ON e.id=c.entry_id
		JOIN ledger_journal j ON j.id=e.journal_id`).Scan(&lppenJournal, &intresJournal)
	if err != nil || lppenJournal == "" || intresJournal == "" {
		t.Fatalf("charge journals = %q, %q, %v", lppenJournal, intresJournal, err)
	}
	wantCharges := []liabilityCharge{
		{Component: "LPPEN", CoversFrom: "2026-01-01", CoversTo: "2026-01-31",
			Basis: "100.00", Due: "15.00", Posted: "15.00", Capped: false, JournalReference: lppenJournal},
		{Component: "INTRES", CoversFrom: "2026-01-01", CoversTo: "2026-01-31",
			Basis: "100.00", Due: "5.00", Posted: "5.00", Capped: false, JournalReference: intresJournal},
	}
	if !slices.Equal(detail.Charges, wantCharges) {
		t.Fatalf("charges = %+v, want %+v", detail.Charges, wantCharges)
	}
	if detail.Holds == nil || len(detail.Holds) != 0 {
		t.Fatalf("empty holds = %+v", detail.Holds)
	}
	checkReadAudit(t, f.store, detailPath, audit.ActionProtectedRead, f.account.Reference, audit.OutcomeSuccess)

	listPath := accountURL + f.account.Reference + accountLiabilities
	var summaries []liabilitySummary
	getLedgerResource(t, h, accountOfficer(), listPath, http.StatusOK, &summaries)
	if len(summaries) != 1 || summaries[0] != detail.liabilitySummary {
		t.Fatalf("liability list = %+v", summaries)
	}
	checkReadAudit(t, f.store, listPath, audit.ActionProtectedRead, f.account.Reference, audit.OutcomeSuccess)
}

func TestLiabilityReadShowsDisputeHold(t *testing.T) {
	t.Parallel()
	f := newLiabilityReadFixture(t)
	f.bill(t)
	f.showOffice(t)
	ctx := t.Context()
	if _, err := f.store.Exec(ctx, `INSERT INTO liability_due_date
		(liability_id,due_on,statutory_due_on,cause,recorded_at)
		VALUES (42,'2026-03-10','2026-01-25','extension','2026-02-01T12:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	disputed := int64(3500)
	seedHold(t, f.store, f.account.ID, holdSeed{
		source: "urn:civiclevy:audit", reference: "DISPUTE-1", kind: "dispute", amount: &disputed,
		stopsInterest: true, stopsPenalty: true, stopsCollection: true,
		from: "2026-02-01T00:00:00Z", state: "active",
	})
	lifted := int64(5000)
	liftedEnd := "2026-02-05T00:00:00Z"
	seedHold(t, f.store, f.account.ID, holdSeed{
		source: "urn:civiclevy:enforcement", reference: "RELIEF-1", kind: "relief", amount: &lifted,
		stopsInterest: true, stopsPenalty: true, stopsCollection: false,
		from: "2026-01-10T00:00:00Z", to: &liftedEnd, state: "lifted",
	})
	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	detailPath := liabilityURL + "LIAB-42"
	var detail liabilityDetail
	getLedgerResource(t, h, accountOfficer(), detailPath, http.StatusOK, &detail)
	if detail.Open != "115.00" || detail.Held != "35.00" || detail.Collectable != "80.00" {
		t.Fatalf("held and collectable = %+v", detail.liabilitySummary)
	}
	wantHolds := []liabilityHold{
		{Source: "urn:civiclevy:audit", Reference: "DISPUTE-1", Kind: "dispute", Amount: "35.00",
			StopsInterest: true, StopsPenalty: true, StopsCollection: true,
			EffectiveFrom: "2026-02-01T00:00:00Z", EffectiveTo: "", State: "active", Revision: 1},
		{Source: "urn:civiclevy:enforcement", Reference: "RELIEF-1", Kind: "relief", Amount: "50.00",
			StopsInterest: true, StopsPenalty: true, StopsCollection: false,
			EffectiveFrom: "2026-01-10T00:00:00Z", EffectiveTo: "2026-02-05T00:00:00Z", State: "lifted", Revision: 1},
	}
	if !slices.Equal(detail.Holds, wantHolds) {
		t.Fatalf("holds = %+v, want %+v", detail.Holds, wantHolds)
	}
	if detail.DueOn != "2026-03-10" || len(detail.DueDates) != 2 ||
		detail.DueDates[0].DueOn != "2026-01-25" || detail.DueDates[1].DueOn != "2026-03-10" ||
		detail.DueDates[1].StatutoryDueOn != "2026-01-25" || detail.DueDates[1].Cause != "extension" ||
		!detail.DueDates[1].RecordedAt.Equal(time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("due date history = %+v, due %s", detail.DueDates, detail.DueOn)
	}
	seedHold(t, f.store, f.account.ID, holdSeed{
		source: "urn:civiclevy:enforcement", reference: "RELIEF-2", kind: "relief",
		stopsInterest: true, stopsPenalty: true, stopsCollection: true,
		from: "2026-02-02T00:00:00Z", state: "active",
	})
	getLedgerResource(t, h, accountOfficer(), detailPath, http.StatusOK, &detail)
	if detail.Held != "115.00" || detail.Collectable != "0.00" ||
		len(detail.Holds) != 3 || detail.Holds[2].Amount != "115.00" {
		t.Fatalf("whole-liability hold = %+v", detail)
	}
	listPath := accountURL + f.account.Reference + accountLiabilities
	var summaries []liabilitySummary
	getLedgerResource(t, h, accountOfficer(), listPath, http.StatusOK, &summaries)
	if len(summaries) != 1 || summaries[0].Held != "115.00" || summaries[0].Collectable != "0.00" {
		t.Fatalf("held liability list = %+v", summaries)
	}
}

func TestHeldFromHoldsCoversWholeAndCapsAtOpen(t *testing.T) {
	t.Parallel()
	stated := int64(30)
	large := int64(100)
	zero := int64(0)
	for _, tc := range []struct {
		name  string
		open  int64
		holds []liabilityHoldRecord
		want  int64
	}{
		{"zero open", 0, []liabilityHoldRecord{{state: "active", amount: &stated}}, 0},
		{"no holds", 500, nil, 0},
		{"lifted ignored", 500, []liabilityHoldRecord{{state: "lifted", amount: &large}}, 0},
		{"stated slice", 500, []liabilityHoldRecord{{state: "active", amount: &stated}}, 30},
		{"zero amount", 500, []liabilityHoldRecord{{state: "active", amount: &zero}}, 0},
		{"whole liability", 500, []liabilityHoldRecord{{state: "active"}}, 500},
		{"capped at open", 50, []liabilityHoldRecord{{state: "active", amount: &stated}, {state: "active", amount: &large}}, 50},
		{"whole after stated", 500, []liabilityHoldRecord{{state: "active", amount: &stated}, {state: "active"}}, 500},
	} {
		if got := heldFromHolds(tc.open, tc.holds); got != tc.want {
			t.Errorf("%s: held = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func expectLiabilityReads(t *testing.T, h http.Handler, actor auth.Principal, paths []string, status int) {
	t.Helper()
	for _, path := range paths {
		getLedgerResource(t, h, actor, path, status, nil)
	}
}

func expectLiabilityRefusal(t *testing.T, h http.Handler, actor auth.Principal, paths []string, status int, reason string) {
	t.Helper()
	for _, path := range paths {
		var problem api.Problem
		getLedgerResource(t, h, actor, path, status, &problem)
		if len(problem.Errors) != 1 || problem.Errors[0].Reason != reason {
			t.Fatalf("%s refusal = %+v, want %q", path, problem, reason)
		}
	}
}

func expectProtectedReadAudits(t *testing.T, h http.Handler, st *Store, account string, actor auth.Principal, paths []string) {
	t.Helper()
	for _, path := range paths {
		getLedgerResource(t, h, actor, path, http.StatusOK, nil)
		checkReadAudit(t, st, path, audit.ActionProtectedRead, account, audit.OutcomeSuccess)
	}
}

func checkDeniedReadAudit(t *testing.T, st *Store, path, actor, office string) {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM core.audit_record
		WHERE request_id=$1 AND action=$2 AND target='account' AND outcome=$3
		AND actor=$4 AND office=$5 AND channel='staff' AND target_kind='account'`,
		path, audit.ActionRefusal, audit.OutcomeDenied, actor, office).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("refusal audit for %s = %d, %v", path, count, err)
	}
}

func expectDeniedReadAudits(t *testing.T, h http.Handler, st *Store, actor auth.Principal, paths []string) {
	t.Helper()
	for _, path := range paths {
		getLedgerResource(t, h, actor, path, http.StatusNotFound, nil)
		checkDeniedReadAudit(t, st, path, string(actor.ID), string(actor.Office))
	}
}

func expectMethodNotAllowedReads(t *testing.T, h http.Handler, paths []string) {
	t.Helper()
	for _, path := range paths {
		assertMethodNotAllowed(t, h, path)
	}
}

func TestLiabilityReadScopeAndAudit(t *testing.T) {
	t.Parallel()
	f := newLiabilityReadFixture(t)
	f.postTax(t, "120.00")
	f.showOffice(t)
	detailPath := liabilityURL + "LIAB-42"
	paths := []string{accountURL + f.account.Reference + accountLiabilities, detailPath}
	mandate := AccountMandate{Representative: "agent", Client: "tp-1", State: "accepted",
		ValidFrom: "2026-01-01", ValidUntil: "2027-01-01"}
	var scopeErr error
	lookup := func(context.Context, string, domain.PrincipalID) (domain.PrincipalID, []AccountMandate, error) {
		return accountOwner, []AccountMandate{mandate}, scopeErr
	}
	h := NewAccountHandler(f.store, f.pack, f.clock, lookup, projectedOffice)
	owner := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	expectLiabilityReads(t, h, owner, paths, http.StatusOK)
	other := owner
	other.ID = "other"
	expectLiabilityReads(t, h, other, paths, http.StatusNotFound)
	agent := auth.Principal{ID: "agent", Roles: []auth.Role{auth.RoleApplicant}}
	expectLiabilityRefusal(t, h, agent, paths, http.StatusForbidden, "mandate_action_missing")
	mandate.Actions = []string{readAccount}
	expectLiabilityReads(t, h, agent, paths, http.StatusOK)
	officer := accountOfficer()
	expectProtectedReadAudits(t, h, f.store, f.account.Reference, officer, paths)
	outOfOffice := auth.Principal{ID: "staff2", Roles: []auth.Role{"accounting_officer"},
		Office: "B", Offices: []auth.Office{"B"}}
	expectDeniedReadAudits(t, h, f.store, outOfOffice, paths)
	maker := auth.Principal{ID: "maker", Roles: []auth.Role{auth.RoleMaker}}
	expectLiabilityRefusal(t, h, maker, paths, http.StatusForbidden, string(domain.ReasonRoleMissing))
	getLedgerResource(t, h, owner, accountURL+"unknown"+accountLiabilities, http.StatusNotFound, nil)
	getLedgerResource(t, h, owner, liabilityURL+"LIAB-999", http.StatusNotFound, nil)
	expectMethodNotAllowedReads(t, h, paths)
	h = NewAccountHandler(nil, f.pack, f.clock, nil, projectedOffice)
	expectLiabilityReads(t, h, owner, paths, http.StatusServiceUnavailable)
	h = NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	expectLiabilityReads(t, h, owner, paths, http.StatusServiceUnavailable)
	h = NewAccountHandler(f.store, f.pack, f.clock, lookup, projectedOffice)
	f.pack.FractionalDigits = -1
	expectLiabilityReads(t, h, officer, paths, http.StatusInternalServerError)
	f.pack.FractionalDigits = 2
	scopeErr = domain.ErrUnavailable
	getLedgerResource(t, h, owner, detailPath, http.StatusServiceUnavailable, nil)
}
