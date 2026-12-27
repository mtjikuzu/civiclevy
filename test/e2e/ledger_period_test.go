package e2e

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

func TestJL22AccountingPeriod(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl22").url)
	ctx := t.Context()
	const path = "/api/v1/accounting-periods/2026-04"
	const officer = "accounting-a"
	get := func(token string) httpResult {
		return journeyCall(t, a, "period", http.MethodGet, path, token, "")
	}
	journeyProblem(t, "missing", get(officer), http.StatusNotFound)
	a.clock.Set(time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC))
	if _, err := accounting.OpenCurrentPeriod(ctx, a.accountingStore, a.pack, a.clock); err != nil {
		t.Fatal(err)
	}
	got := journeyDecodeResponse[accounting.Period](t, "April", get(officer), http.StatusOK)
	if got.Period != "2026-04" || got.FiscalYear != 2027 || got.Revision != 1 || got.State != "open" {
		t.Fatalf("April period = %+v", got)
	}
	journeyProblem(t, "applicant", get("applicant-1"), http.StatusForbidden)
	journeyProblem(t, "anonymous", get(""), http.StatusUnauthorized)
	var reads, denied int
	err := a.accountingStore.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE target='2026-04' AND office='A'),
		count(*) FILTER (WHERE reason='role_missing')
		FROM core.audit_record WHERE target_kind='accounting_period'`).Scan(&reads, &denied)
	if err != nil || reads != 1 || denied != 1 {
		t.Fatalf("period reads=%d, denied=%d, error=%v", reads, denied, err)
	}
}

func TestJL49TrialBalanceRequiresCurrentTotalsForFinalRead(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl49").url)
	ctx := t.Context()
	get := func(token, query string) httpResult {
		return journeyCall(t, a, "trial balance", http.MethodGet, "/api/v1/accounting-periods/2026-03/trial-balance"+query, token, "")
	}
	const reader = "accounting-a"
	const final = "?final=true"
	journeyProblem(t, "unknown month", get(reader, ""), http.StatusNotFound)
	a.clock.Set(time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC))
	if _, err := accounting.OpenCurrentPeriod(ctx, a.accountingStore, a.pack, a.clock); err != nil {
		t.Fatal(err)
	}
	journeyProblem(t, "anonymous", get("", ""), http.StatusUnauthorized)
	journeyProblem(t, "applicant", get("applicant-1", ""), http.StatusForbidden)
	empty := journeyDecodeResponse[accounting.TrialBalance](t, "empty", get(reader, final), http.StatusOK)
	if !empty.TotalsCurrent || empty.CompleteThroughJournal != "" {
		t.Fatalf("empty balance = %+v", empty)
	}

	// Even a nil entry advances the journal beyond the last counted page.
	_, err := a.accountingStore.Exec(ctx, `WITH j AS (
		INSERT INTO ledger_journal (journal_reference, recorded_at, posting_period, actor, pack_version)
		VALUES ('nil-return',$1,'2026-03','worker',$2) RETURNING id
	)
	INSERT INTO ledger_entry (journal_id, source, kind, business_reference, content_sha256, effective_on, currency, nil)
	SELECT id,'test','assessment','nil-return',repeat('a',64),'2026-03-01',$3,true FROM j`,
		a.clock.Now(), a.pack.Edition, a.pack.Currency)
	if err != nil {
		t.Fatal(err)
	}
	journeyConflict(t, "behind", get(reader, final), "/period", "totals_not_current")
	worker, err := accounting.NewJobWorker(ctx, a.accountingStore, a.clock)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.ExtendPeriodTotals(ctx, a.pack); err != nil {
		t.Fatal(err)
	}
	got := journeyDecodeResponse[accounting.TrialBalance](t, "caught up", get(reader, final), http.StatusOK)
	if !got.TotalsCurrent || got.CompleteThroughJournal != "nil-return" {
		t.Fatalf("caught up = %+v", got)
	}
	var reads, denied int
	err = a.accountingStore.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE target='2026-03' AND office='A'),
		count(*) FILTER (WHERE reason='totals_not_current')
		FROM core.audit_record WHERE target_kind='trial_balance'`).Scan(&reads, &denied)
	if err != nil || reads != 2 || denied != 1 {
		t.Fatalf("trial balance reads=%d, lag refusals=%d, error=%v", reads, denied, err)
	}
}

func TestJL22CloseRefusesRunningMonthAndOpenDifference(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl22close").url)
	ctx := t.Context()
	const month = "/api/v1/accounting-periods/2026-11"
	const supervisor = "accounting-supervisor-a"
	submit := func() httpResult {
		return journeyCall(t, a, "submit close", http.MethodPost, month+"/closes", supervisor, `{"revision":1}`)
	}
	a.clock.Set(time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	if _, err := accounting.OpenCurrentPeriod(ctx, a.accountingStore, a.pack, a.clock); err != nil {
		t.Fatal(err)
	}
	journeyConflict(t, "still running", submit(), "/period", "period_not_ended")
	a.clock.Set(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	request := journeyDecodeResponse[accounting.Request](t, "close", submit(), http.StatusOK)
	if request.Kind != "period_close" || request.State != "pending_approval" || request.Revision != 2 {
		t.Fatalf("submitted close = %+v", request)
	}
	_, err := a.accountingStore.Exec(ctx, `INSERT INTO reconciliation_difference
		(run_id,stream,subject,expected_minor,found_minor)
		SELECT id,'ledger','control',1,0 FROM job_run WHERE kind='period_opening'`)
	if err != nil {
		t.Fatal(err)
	}
	vote := journeyCall(t, a, "approve close", http.MethodPost, accounting.RequestsPath+request.Reference+"/decision",
		"chief-accountant-a", `{"revision":2,"decision":"approve"}`)
	journeyConflict(t, "open difference", vote, "/period", "difference_open")
	read := journeyCall(t, a, "closing month", http.MethodGet, month, supervisor, "")
	got := journeyDecodeResponse[accounting.Period](t, "November", read, http.StatusOK)
	if got.State != "closing" || got.Revision != 2 {
		t.Fatalf("refused vote changed the period = %+v", got)
	}
}
