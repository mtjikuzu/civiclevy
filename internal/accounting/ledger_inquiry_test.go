package accounting

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func (f postingFixture) inquire(t *testing.T, code, query string, want int) ledgerInquiry {
	t.Helper()
	actor := auth.Principal{ID: "staff", Roles: []auth.Role{"accounting_officer"}, Office: "A", Offices: []auth.Office{"A", "B"}}
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "inquiry"), actor)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, LedgerAccountsPath+"/"+code+"/ledger?"+query, nil)
	w := httptest.NewRecorder()
	NewChartHandler(f.store, f.pack, audit.NewWriter(f.clock)).ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("ledger %s returned %d: %s", code, w.Code, w.Body)
	}
	var got ledgerInquiry
	if want == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
	}
	return got
}

const (
	februaryInquiry = "period=2026-02&subsidiary=true&journals=true"
	receivableCode  = "1100"
)

func checkPartialInquiry(t *testing.T, f postingFixture, first postedJournal) {
	t.Helper()
	got := f.inquire(t, "4000", februaryInquiry, http.StatusOK)
	if got.Through == nil || *got.Through != first.Reference || got.NormalSide != "credit" ||
		len(got.Months) != 13 || got.Months[12] != (ledgerMonth{february, "0.00", "0.00", "12.34", "12.34"}) ||
		len(got.Journals) != 1 || got.Journals[0].Reference != first.Reference || got.Subsidiary != nil {
		t.Fatalf("credit-normal parent at first checkpoint = %+v", got)
	}
	receivable := f.inquire(t, receivableCode, februaryInquiry, http.StatusOK)
	if len(receivable.Subsidiary) != 1 || receivable.Subsidiary[0] != (ledgerShare{Balance: "12.34"}) {
		t.Fatalf("unassigned share at first checkpoint = %+v", receivable.Subsidiary)
	}
}

func TestInquiryOfficeScopeAndJournalFilter(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.inquire(t, receivableCode, "period=2026-00", http.StatusUnprocessableEntity)
	f.inquire(t, "unknown", februaryInquiry, http.StatusNotFound)
	other := f.entry("other")
	other.Parts[0].Debit = postingTarget{AccountID: f.openSecondAccount(t), LiabilityID: 43}
	_, err := f.store.Exec(ctx, `INSERT INTO registration_view VALUES
		('reg-1','vat','tp-1','A','active','active',1), ('reg-2','vat','tp-2','B','active','active',1)`)
	if err != nil {
		t.Fatal(err)
	}
	first, err := f.post(ctx, f.entry("local"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.post(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := jobWorker(t, f.store, f.clock.Now()).ExtendPeriodTotals(ctx, f.pack); err != nil {
		t.Fatal(err)
	}
	got := f.inquire(t, receivableCode, februaryInquiry+"&journal_reference="+first.Reference, http.StatusOK)
	if len(got.Journals) != 1 || got.Journals[0].Reference != first.Reference || got.Months[12].Closing != "24.68" {
		t.Fatalf("reference filter changed balance or returned extra journals: %+v", got)
	}
	if len(got.Subsidiary) != 2 || got.Subsidiary[0].Account != "" ||
		got.Subsidiary[1] != (ledgerShare{Account: f.account.Reference, Balance: "12.34"}) {
		t.Fatalf("office shares = %+v", got.Subsidiary)
	}
	var visible, hidden, invalid int
	err = f.store.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE target_kind='account' AND target=$1),
		count(*) FILTER (WHERE target_kind='account' AND target<>$1),
		count(*) FILTER (WHERE target_kind='ledger_inquiry' AND reason='period_invalid')
		FROM core.audit_record WHERE request_id='inquiry'`, f.account.Reference).Scan(&visible, &hidden, &invalid)
	if err != nil || visible != 1 || hidden != 0 || invalid != 1 {
		t.Fatalf("audit visible=%d hidden=%d invalid=%d err=%v", visible, hidden, invalid, err)
	}
}

func TestInquiryFailsClosedOnInvalidMoneyOrCheckpoint(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	f.pack.FractionalDigits = -1
	f.inquire(t, receivableCode, februaryInquiry, http.StatusInternalServerError)
	f.pack.FractionalDigits = 2
	_, err := f.store.Exec(t.Context(), `INSERT INTO job_run
		(kind, as_of, cutoff, pack_version, state, processed, checkpoint, started_at)
		VALUES ($1, '2026-02-01', $2, $3, 'stopped', 1, 'invalid', $2)`, periodTotals, f.clock.Now(), f.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	f.inquire(t, receivableCode, februaryInquiry, http.StatusInternalServerError)
}
