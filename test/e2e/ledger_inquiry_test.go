package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

const inquiryPath = "/api/v1/ledger-accounts/1100/ledger"

type inquiryMonth struct {
	Period  string
	Opening string
	Debits  string
	Credits string
	Closing string
}

type inquiryResponse struct {
	Through  string `json:"through_journal_reference"`
	Months   []inquiryMonth
	Journals []struct {
		Reference string `json:"journal_reference"`
		Voucher   string `json:"voucher_number"`
	}
	Subsidiary []struct {
		Account string `json:"account_reference"`
		Balance string
	}
}

func TestJL46LedgerInquiry(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl46").url)
	get := func(query string) httpResult {
		return journeyCall(t, a, "ledger", http.MethodGet, inquiryPath+query, "accounting-a", "")
	}
	for _, query := range []string{"", "?period=2026-13", "?period=2026-2", "?period=0000-01"} {
		journeyRequireProblemIssue(t, "invalid period", get(query), http.StatusUnprocessableEntity, "/period", "period_invalid")
	}
	const period = "?period=2026-02"
	denied := journeyCall(t, a, "ledger", http.MethodGet, inquiryPath+period, "applicant-1", "")
	journeyProblem(t, "applicant", denied, http.StatusForbidden)
	seedInquiry(t, a)
	before := journeyDecodeResponse[inquiryResponse](t, "before catch-up", get(period+"&journals=true"), http.StatusOK)
	if before.Through != "" || len(before.Months) != 13 || before.Months[12].Closing != "0.00" || len(before.Journals) != 0 {
		t.Fatalf("uncounted journals visible: %+v", before)
	}
	worker, err := accounting.NewJobWorker(t.Context(), a.accountingStore, a.clock)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.ExtendPeriodTotals(t.Context(), a.pack); err != nil {
		t.Fatal(err)
	}
	got := journeyDecodeResponse[inquiryResponse](t, "receivable", get(period+"&subsidiary=true&journals=true"), http.StatusOK)
	checkInquiry(t, got)
	previous := journeyDecodeResponse[inquiryResponse](t, "previous", get("?period=2026-01&voucher_number=26TR000001"), http.StatusOK)
	if len(previous.Months) != 13 || len(previous.Journals) != 1 || previous.Journals[0].Voucher != "26TR000001" ||
		previous.Journals[0].Reference != "jan" || previous.Months[12].Closing != got.Months[12].Opening {
		t.Fatalf("January drill-down = %+v", previous)
	}
}

func checkInquiry(t *testing.T, got inquiryResponse) {
	t.Helper()
	if got.Through != "unrelated" || len(got.Months) != 13 ||
		got.Months[0] != (inquiryMonth{"2025-02", "10.00", "0.00", "0.00", "10.00"}) ||
		got.Months[12] != (inquiryMonth{"2026-02", "15.00", "3.00", "1.25", "16.75"}) {
		t.Fatalf("monthly balances = %+v", got)
	}
	for i, month := range got.Months[1:] {
		if month.Opening != got.Months[i].Closing {
			t.Fatalf("opening for %s differs from previous close", month.Period)
		}
	}
	if len(got.Subsidiary) != 2 || got.Subsidiary[0].Account == got.Subsidiary[1].Account ||
		got.Subsidiary[0].Balance != "8.75" || got.Subsidiary[1].Balance != "8.00" {
		t.Fatalf("subsidiary shares = %+v", got.Subsidiary)
	}
	if len(got.Journals) != 1 || got.Journals[0].Reference != "feb" || got.Journals[0].Voucher != "" {
		t.Fatalf("February journals = %+v", got.Journals)
	}
}

// Exercise posting months independently of effective dates. Two lines in
// February touch receivables but belong to just one journal.
func seedInquiry(t *testing.T, a *app) {
	t.Helper()
	_, err := a.accountingStore.Exec(t.Context(), `
		INSERT INTO accounting_period(period, fiscal_year) VALUES ('2025-01',2025),('2026-01',2026),('2026-02',2026);
		INSERT INTO registration_view VALUES
			('r1','vat','t1','A','active','active',1),('r2','vat','t2','A','active','active',1);
		INSERT INTO taxpayer_account(registration_reference,taxpayer_reference,tax_type,currency)
			SELECT registration_reference,taxpayer_reference,tax_type,'example' FROM registration_view ORDER BY registration_reference;
		WITH journals AS (
			INSERT INTO ledger_journal(journal_reference,posting_period,voucher_number,recorded_at,actor,pack_version)
			SELECT ref,period,voucher,'2025-01-01','worker','test' FROM (VALUES
				('old','2025-01',NULL),('jan','2026-01','26TR000001'),
				('feb','2026-02',NULL),('unrelated','2026-02',NULL)) j(ref,period,voucher) ORDER BY period,ref
			RETURNING id,journal_reference
		), entries AS (
			INSERT INTO ledger_entry(journal_id,source,kind,business_reference,content_sha256,effective_on,currency)
			SELECT id,'test','adjustment',journal_reference,repeat('b',64),'2025-01-01','example' FROM journals
			RETURNING id,business_reference
		)
		INSERT INTO ledger_line(entry_id,line_no,ledger_account,side,amount_minor,account_id)
		SELECT e.id,n,code,side,amount,a.id FROM (VALUES
			('old',1,'1100','debit',1000,'r1'),('old',2,'4100','credit',1000,NULL),
			('jan',1,'1100','debit',500,'r2'),('jan',2,'4100','credit',500,NULL),
			('feb',1,'1100','debit',300,'r2'),('feb',2,'1100','credit',125,'r1'),('feb',3,'4100','credit',175,NULL),
			('unrelated',1,'1010','debit',20,NULL),('unrelated',2,'4100','credit',20,NULL)
		) l(ref,n,code,side,amount,reg)
		JOIN entries e ON e.business_reference=l.ref
		LEFT JOIN taxpayer_account a ON a.registration_reference=l.reg`)
	if err != nil {
		t.Fatal(err)
	}
}
