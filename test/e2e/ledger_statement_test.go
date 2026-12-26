package e2e

import (
	"net/http"
	"testing"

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

func TestJL23InterimStatementAsOf(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl23").url)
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
