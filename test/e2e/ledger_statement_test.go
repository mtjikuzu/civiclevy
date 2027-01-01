package e2e

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/audit"
)

type statementResponse struct {
	Account        string `json:"account_reference"`
	OpeningBalance string `json:"opening_balance"`
	ClosingBalance string `json:"closing_balance"`
	Lines          []struct {
		EffectiveOn string `json:"effective_on"`
		Debit       string `json:"debit"`
		Credit      string `json:"credit"`
	}
}

// The historical statement fixtures below use fixed account identities.
// Officer access also needs the taxpayer's current Registry assignment.
func seedStatementTaxpayer(t *testing.T, a *app) {
	t.Helper()
	if _, err := a.store.Exec(t.Context(), `WITH application AS (
		INSERT INTO party_application (reference, kind, purpose, state, owner, source, maker, office,
			pack_version, revision, created_at, updated_at, lineage)
		VALUES ('app-statement','individual','full','draft','owner','self_service','owner','A',
			'EXAMPLE-1',1,$1,$1,'app-statement') RETURNING reference
	), registered AS (
		INSERT INTO party (reference, application, kind, owner, office, pack_version, revision,
			display_name, created_at, updated_at)
		SELECT 'party-statement',reference,'individual','owner','A','EXAMPLE-1',1,'Statement Owner',$1,$1
		FROM application RETURNING reference
	)
	INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
	SELECT 'tp-1',reference,'000000991','2026-01-01','active',$1 FROM registered`, testInstant); err != nil {
		t.Fatal(err)
	}
}

func TestJL23InterimStatementAsOf(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl23").url)
	seedStatementTaxpayer(t, a)
	if _, err := a.accountingStore.Exec(t.Context(),
		`INSERT INTO registration_view VALUES ('reg-1','vat','tp-1','A','active','active',1);
		 INSERT INTO accounting_period(period,fiscal_year) VALUES ('2026-06',2026)`); err != nil {
		t.Fatal(err)
	}
	var account string
	if err := a.accountingStore.QueryRow(t.Context(),
		`INSERT INTO taxpayer_account(registration_reference,taxpayer_reference,tax_type,currency)
		 VALUES ('reg-1','tp-1','vat','example') RETURNING account_reference`).Scan(&account); err != nil {
		t.Fatal(err)
	}
	if _, err := a.accountingStore.Exec(t.Context(), `
		WITH journals AS (
			INSERT INTO ledger_journal(journal_reference,posting_period,recorded_at,actor,pack_version)
			VALUES ('june-return','2026-06','2026-06-15T10:00:00Z','worker','test'),
			       ('june-payment','2026-06','2026-06-16T10:00:00Z','worker','test')
			RETURNING id,journal_reference
		), entries AS (
			INSERT INTO ledger_entry(journal_id,source,kind,business_reference,content_sha256,effective_on,currency)
			SELECT id,'urn:civiclevy:filing',
			       CASE WHEN journal_reference='june-return' THEN 'assessment' ELSE 'payment' END,
			       journal_reference||'/post',repeat('c',64),
			       CASE WHEN journal_reference='june-return' THEN '2026-01-25'::date ELSE '2026-02-16'::date END,
			       'example'
			FROM journals RETURNING id,business_reference
		)
		INSERT INTO ledger_line(entry_id,line_no,ledger_account,side,amount_minor,account_id,component)
		SELECT e.id,l.n,l.code,l.side,l.amount,CASE WHEN l.on_account THEN ta.id END,
		       CASE WHEN l.on_account THEN 'TAXLB' ELSE '' END
		FROM (VALUES
			('june-return/post',1,'1100','debit',1234,true),
			('june-return/post',2,'4100','credit',1234,false),
			('june-payment/post',1,'1010','debit',500,false),
			('june-payment/post',2,'1100','credit',500,true)
		) AS l(ref,n,code,side,amount,on_account)
		JOIN entries e ON e.business_reference=l.ref
		JOIN taxpayer_account ta ON ta.account_reference=$1`, account); err != nil {
		t.Fatal(err)
	}

	path := "/api/v1/taxpayer-accounts/" + account + "/statement"
	get := func(query string) httpResult {
		return journeyCall(t, a, "statement", http.MethodGet, path+query, "accounting-a", "")
	}
	before := journeyDecodeResponse[statementResponse](t, "before recorded",
		get("?from=2026-01-01&to=2026-12-31&recorded_before=2026-06-01T00:00:00Z"), http.StatusOK)
	if before.OpeningBalance != "0.00" || before.ClosingBalance != "0.00" || len(before.Lines) != 0 {
		t.Fatalf("before recording cutoff = %+v", before)
	}
	after := journeyDecodeResponse[statementResponse](t, "after recorded",
		get("?from=2026-01-01&to=2026-12-31&recorded_before=2026-06-30T00:00:00Z"), http.StatusOK)
	if len(after.Lines) != 2 || after.Lines[0].EffectiveOn != "2026-01-25" || after.Lines[0].Debit != "12.34" ||
		after.Lines[1].EffectiveOn != "2026-02-16" || after.Lines[1].Credit != "5.00" {
		t.Fatalf("after recording cutoff = %+v", after)
	}
	february := journeyDecodeResponse[statementResponse](t, "range totals",
		get("?from=2026-02-01&to=2026-02-28"), http.StatusOK)
	if february.OpeningBalance != "12.34" || february.ClosingBalance != "7.34" || len(february.Lines) != 1 {
		t.Fatalf("range statement = %+v", february)
	}
	journeyRequireProblemIssue(t, "range invalid", get("?from=2026-03-01&to=2026-02-01"),
		http.StatusUnprocessableEntity, "/from", "range_invalid")
	journeyRequireProblemIssue(t, "future cutoff",
		get("?from=2026-01-01&to=2026-12-31&recorded_before=2027-01-01T00:00:00Z"),
		http.StatusUnprocessableEntity, "/recorded_before", "cutoff_in_future")
	officer := get("?from=2026-01-01&to=2026-12-31")
	journeyStatus(t, "officer statement", officer, http.StatusOK)
	if count := journeyCount(t, a, `SELECT count(*) FROM core.audit_record WHERE target_kind='account' AND target=$1
		 AND actor='principal-accounting-a' AND office='A' AND action=$2 AND request_id=$3`,
		account, audit.ActionProtectedRead, officer.Header.Get("X-Request-ID")); count != 1 {
		t.Fatalf("protected account reads = %d", count)
	}
}

const consolidatedStatementPath = "/api/v1/taxpayers/tp-1/account-statement"

func TestJL44ConsolidatedStatement(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl44").url)
	vatRef, payeRef := seedConsolidatedStatement(t, a)
	assertConsolidatedStatement(t, a, vatRef, payeRef)
}

func seedConsolidatedStatement(t *testing.T, a *app) (string, string) {
	t.Helper()
	seedStatementTaxpayer(t, a)
	ctx := t.Context()
	if _, err := a.accountingStore.Exec(ctx,
		`INSERT INTO registration_view VALUES ('reg-1','vat','tp-1','A','active','active',1),
		 ('reg-1','paye','tp-1','A','active','active',1);
		 INSERT INTO accounting_period(period,fiscal_year) VALUES ('2026-06',2026)`); err != nil {
		t.Fatal(err)
	}
	var vatID, payeID int64
	var vatRef, payeRef string
	if err := a.accountingStore.QueryRow(ctx, `INSERT INTO taxpayer_account(registration_reference,taxpayer_reference,tax_type,currency)
		VALUES ('reg-1','tp-1','vat','example') RETURNING id, account_reference`).Scan(&vatID, &vatRef); err != nil {
		t.Fatal(err)
	}
	if err := a.accountingStore.QueryRow(ctx, `INSERT INTO taxpayer_account(registration_reference,taxpayer_reference,tax_type,currency)
		VALUES ('reg-1','tp-1','paye','example') RETURNING id, account_reference`).Scan(&payeID, &payeRef); err != nil {
		t.Fatal(err)
	}
	if _, err := a.accountingStore.Exec(ctx, `WITH liabilities AS (
			INSERT INTO liability(id,account_id,origin,origin_reference,period_start,period_end,settlement)
			OVERRIDING SYSTEM VALUE VALUES (42,$1,'return','vat-return','2026-01-01','2026-02-01','open'),
				(43,$2,'return','paye-return','2026-01-01','2026-02-01','open')
			RETURNING id)
		INSERT INTO liability_due_date(liability_id,due_on,statutory_due_on,cause,recorded_at)
		SELECT id,'2026-01-25','2026-01-25','first_posting','2026-01-01T00:00:00Z' FROM liabilities`,
		vatID, payeID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.accountingStore.Exec(ctx, `WITH journals AS (
			INSERT INTO ledger_journal(journal_reference,posting_period,recorded_at,actor,pack_version)
			VALUES ('june-one','2026-06','2026-06-15T10:00:00Z','worker','test'),
			       ('june-two','2026-06','2026-06-20T10:00:00Z','worker','test')
			RETURNING id,journal_reference
		), entries AS (
			INSERT INTO ledger_entry(journal_id,source,kind,business_reference,content_sha256,effective_on,currency)
			SELECT id,'urn:civiclevy:filing','assessment',journal_reference||'/post',
			       repeat(CASE journal_reference WHEN 'june-one' THEN 'c' ELSE 'd' END,64),
			       '2026-01-25'::date,'example'
			FROM journals RETURNING id,business_reference,journal_id
		), chains AS (
			INSERT INTO account_chain(account_id,revision,journal_id,previous_sha256,sha256)
			SELECT CASE j.journal_reference WHEN 'june-one' THEN $1::bigint ELSE $2::bigint END,1,j.id,
			       decode(repeat('00',32),'hex'),
			       decode(repeat(CASE j.journal_reference WHEN 'june-one' THEN 'aa' ELSE 'bb' END,32),'hex')
			FROM journals j
		)
		INSERT INTO ledger_line(entry_id,line_no,ledger_account,side,amount_minor,account_id,liability_id,component)
		SELECT e.id,1,'1100','debit',
		       CASE e.business_reference WHEN 'june-one/post' THEN 1234 ELSE 2468 END,
		       CASE e.business_reference WHEN 'june-one/post' THEN $1::bigint ELSE $2::bigint END,
		       CASE e.business_reference WHEN 'june-one/post' THEN 42 ELSE 43 END,
		       'TAXLB'
		FROM entries e
		UNION ALL
		SELECT e.id,2,'4100','credit',
		       CASE e.business_reference WHEN 'june-one/post' THEN 1234 ELSE 2468 END,
		       NULL::bigint,NULL::bigint,''
		FROM entries e`, vatID, payeID); err != nil {
		t.Fatal(err)
	}
	return vatRef, payeRef
}

func assertConsolidatedStatement(t *testing.T, a *app, vatRef, payeRef string) {
	t.Helper()
	fullResp := journeyCall(t, a, "consolidated statement", http.MethodGet,
		consolidatedStatementPath+"?from=2026-01-01&to=2026-12-31", "accounting-a", "")
	full := journeyDecodeResponse[accounting.ConsolidatedStatement](t, "full statement", fullResp, http.StatusOK)
	assertConsolidatedFullStatement(t, full)
	assertConsolidatedInterimSections(t, a, full, vatRef, payeRef)
	assertConsolidatedPastCutoff(t, a, vatRef, payeRef)
	journeyRequireProblemIssue(t, "range invalid",
		journeyCall(t, a, "consolidated statement", http.MethodGet,
			consolidatedStatementPath+"?from=2026-03-01&to=2026-02-01", "accounting-a", ""),
		http.StatusUnprocessableEntity, "/from", "range_invalid")
	if count := journeyCount(t, a, `SELECT count(*) FROM core.audit_record WHERE target_kind='account'
		 AND target IN ($1,$2) AND actor='principal-accounting-a' AND office='A' AND action=$3 AND request_id=$4`,
		vatRef, payeRef, audit.ActionProtectedRead, fullResp.Header.Get("X-Request-ID")); count != 2 {
		t.Fatalf("protected account reads = %d, want 2", count)
	}
}

func assertConsolidatedFullStatement(t *testing.T, full accounting.ConsolidatedStatement) {
	t.Helper()
	if full.Taxpayer != "tp-1" || len(full.Accounts) != 2 || full.TotalOpeningBalance != "0.00" ||
		full.TotalDebit != "37.02" || full.TotalCredit != "0.00" || full.TotalClosingBalance != "37.02" ||
		full.CollectableArrears != "37.02" || full.HeldAmounts != "0.00" || full.Credit != "0.00" {
		t.Fatalf("full statement = %+v", full)
	}
}

func assertConsolidatedInterimSections(t *testing.T, a *app, full accounting.ConsolidatedStatement, vatRef, payeRef string) {
	t.Helper()
	closings := map[string]string{}
	for _, section := range full.Accounts {
		interim := journeyDecodeResponse[accounting.AccountStatement](t, "interim statement",
			journeyCall(t, a, "interim statement", http.MethodGet,
				"/api/v1/taxpayer-accounts/"+section.Account+"/statement?from=2026-01-01&to=2026-12-31",
				"accounting-a", ""), http.StatusOK)
		if section.OpeningBalance != interim.OpeningBalance || section.ClosingBalance != interim.ClosingBalance ||
			len(section.Lines) != len(interim.Lines) {
			t.Fatalf("section %+v differs from interim %+v", section, interim)
		}
		closings[section.Account] = section.ClosingBalance
	}
	if closings[vatRef] != "12.34" || closings[payeRef] != "24.68" {
		t.Fatalf("closings = %v", closings)
	}
}

func assertConsolidatedPastCutoff(t *testing.T, a *app, vatRef, payeRef string) {
	t.Helper()
	cutoff := time.Date(2026, 6, 18, 0, 0, 0, 0, time.UTC)
	past := journeyDecodeResponse[accounting.ConsolidatedStatement](t, "past cutoff",
		journeyCall(t, a, "consolidated statement", http.MethodGet,
			consolidatedStatementPath+"?from=2026-01-01&to=2026-12-31&recorded_before="+cutoff.Format(time.RFC3339),
			"accounting-a", ""), http.StatusOK)
	pastClosings := map[string]string{}
	for _, section := range past.Accounts {
		for _, line := range section.Lines {
			if line.RecordedAt.After(cutoff) || line.BusinessReference == "june-two/post" {
				t.Fatalf("line after cutoff = %+v", line)
			}
		}
		pastClosings[section.Account] = section.ClosingBalance
	}
	if pastClosings[vatRef] != "12.34" || pastClosings[payeRef] != "0.00" || past.TotalClosingBalance != "12.34" {
		t.Fatalf("past statement = %+v", past)
	}
}
