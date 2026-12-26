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
