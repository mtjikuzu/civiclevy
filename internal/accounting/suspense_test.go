package accounting

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestSuspenseAgesFromValueDateOnlyOncePastPackAge(t *testing.T) {
	t.Parallel()
	f := newReceiptFixture(t, nil)
	f.Pack.Accounting.Suspense.AlertAfterDays = 5
	ctx := t.Context()
	job := SuspenseAgeing{Store: f.st, Pack: f.Pack, Clock: f.Clock}
	checkSuspenseCutoff(t, f, job)
	for range 2 {
		if err := job.RunDaily(ctx, "daily"); err != nil {
			t.Fatal(err)
		}
	}
	assertAlertCount(t, f.st, job.Name())
	handler := NewChartHandler(f.st, f.Pack, audit.NewWriter(f.Clock))
	var items []suspenseItem
	suspenseRead(t, handler, "", http.StatusOK, &items)
	if len(items) != 3 || items[0].PaymentReference != "old" || items[1].AlertedAt != nil || items[2].AlertedAt != nil {
		t.Fatalf("suspense queue = %+v", items)
	}
	old := items[0]
	if old.AlertedAt == nil || !old.AlertedAt.Equal(f.Clock.Now()) || old.Revision != 2 || old.State != "unallocated" {
		t.Fatalf("ageing = %+v", old)
	}
	job.Clock = clock.NewFixedClock(f.Clock.Now().AddDate(0, 0, 1))
	if err := job.RunDaily(ctx, "next"); err != nil {
		t.Fatal(err)
	}
	assertAgedQueue(t, handler, old)
}

// Recovery must skip evidence received after the original claim, even
// when the bank value date already qualifies for an alert.
func checkSuspenseCutoff(t *testing.T, f receiptFixture, job SuspenseAgeing) {
	t.Helper()
	ctx := t.Context()
	worker := jobWorker(t, f.st, f.Clock.Now().Add(-time.Hour))
	run, err := worker.Start(ctx, job.Name(), "2026-02-16", f.Pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	seedSuspense(t, f)
	if err := job.RunDaily(ctx, "restart"); err != nil {
		t.Fatal(err)
	}
	got, err := loadJob(ctx, f.st, run.ID)
	if err != nil || got.State != finished || got.Processed != 0 {
		t.Fatalf("recovered run = %+v, %v", got, err)
	}
}

func seedSuspense(t *testing.T, f receiptFixture) {
	t.Helper()
	old := f.ClearedPayment("old", 100)
	delete(old, "target")
	old["value_date"] = "2026-02-10"
	old["channel"], old["bank_account"] = "cash", "cash"
	boundary := f.ClearedPayment("boundary", 100)
	boundary["target"] = acctest.Payload{"liability_reference": "unknown"}
	boundary["value_date"] = "2026-02-11"
	recent := f.ClearedPayment("recent", 100)
	recent["target"] = acctest.Payload{"registration_reference": "unknown", "tax_type": "vat"}
	for _, p := range []acctest.Payload{recent, boundary, old} {
		if err := f.deliver(t, p["payment_reference"].(string), p); err != nil {
			t.Fatal(err)
		}
	}
}

func assertAlertCount(t *testing.T, st *Store, kind string) {
	t.Helper()
	var alerts, processed, debited int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM core.history_record WHERE action='suspense_alert_raised'),
		(SELECT sum(processed) FROM job_run WHERE kind=$1 AND state='finished'),
		(SELECT count(*) FROM ledger_line WHERE ledger_account='1030' AND side='debit')`, kind).Scan(&alerts, &processed, &debited)
	if err != nil || alerts != 1 || processed != 1 || debited != 1 {
		t.Fatalf("alerts=%d processed=%d cash debits=%d, %v", alerts, processed, debited, err)
	}
}

func assertAgedQueue(t *testing.T, handler http.Handler, old suspenseItem) {
	t.Helper()
	var got suspenseItem
	suspenseRead(t, handler, "/"+old.SuspenseReference, http.StatusOK, &got)
	if got.AlertedAt == nil || !got.AlertedAt.Equal(*old.AlertedAt) || got.Revision != old.Revision {
		t.Fatalf("repeated alert: %+v", got)
	}
	var page []suspenseItem
	suspenseRead(t, handler, "?after="+old.SuspenseReference, http.StatusOK, &page)
	if len(page) != 2 || page[0].PaymentReference != "boundary" || page[0].AlertedAt == nil || page[1].AlertedAt != nil {
		t.Fatalf("next day page = %+v", page)
	}
	suspenseRead(t, handler, "/absent", http.StatusNotFound, nil)
}

func suspenseRead(t *testing.T, h http.Handler, suffix string, status int, out any) {
	t.Helper()
	actor := auth.Principal{ID: "officer", Roles: []auth.Role{officer}, Office: "A", Offices: []auth.Office{"A"}}
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "queue"), actor)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, SuspenseItemsPath+suffix, nil))
	if rec.Code != status {
		t.Fatalf("%s: %d %s", suffix, rec.Code, rec.Body)
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSuspenseCannotFallBackToTaxpayerCredit(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	f.Pack.Accounting.PostingRules = slices.DeleteFunc(f.Pack.Accounting.PostingRules, func(r countrypack.PostingRule) bool { return r.Component == suspenseComponent })
	poster := journalPoster{pack: f.Pack}
	_, err := poster.resolveRule(paymentKind, postingPart{Component: suspenseComponent, BankAccount: "collections"}, f.Pack.ValidFrom)
	if !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("unidentified payment without suspense rule: %v", err)
	}
}

func TestSuspenseAgeingRequiresPackCalendar(t *testing.T) {
	t.Parallel()
	job := SuspenseAgeing{Pack: &countrypack.Pack{}, Clock: clock.FixedClock{}}
	if err := job.RunDaily(t.Context(), "missing-zone"); err == nil {
		t.Fatal("ageing proceeded without a pack day")
	}
}
