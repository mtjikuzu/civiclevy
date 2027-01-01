package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// TestFilingJ01ObligationsFromVATRegistrationThroughHTTP proves F1e on the
// production build: the owner sees their VAT registration's obligations sorted
// by effective due date, a window that opened today reads open before any daily
// run, and another applicant or out-of-office checker gets 404 unchanged.
func TestFilingJ01ObligationsFromVATRegistrationThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj01").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	registrationPath := "/api/v1/registrations/" + vat.Reference + "/obligations"
	taxpayerPath := "/api/v1/taxpayers/" + fx.TIN + "/obligations"
	listed := journeyCall(t, a, "owner lists registration obligations", http.MethodGet,
		registrationPath, testTokenApplicant1, "")
	assertObligationPage(t, listed, 12)

	today := testInstant.Format(time.DateOnly)
	var initial filing.ObligationPage
	journeyDecode(t, "owner lists registration obligations", listed, &initial)
	assertInitialObligations(t, initial, today)
	initialBody := string(listed.Body)

	before := filingSnapshot(t, a)
	for _, refusal := range []struct {
		name  string
		token string
		path  string
	}{
		{"another applicant lists registration", testTokenApplicant2, registrationPath},
		{"another applicant lists taxpayer", testTokenApplicant2, taxpayerPath},
		{"checker at office B lists registration", testTokenCheckerB, registrationPath},
		{"checker at office B lists taxpayer", testTokenCheckerB, taxpayerPath},
		{"another applicant reads one obligation", testTokenApplicant2,
			"/api/v1/obligations/" + initial.Obligations[0].Reference},
	} {
		resp := journeyCall(t, a, refusal.name, http.MethodGet, refusal.path, refusal.token, "")
		journeyProblem(t, refusal.name, resp, http.StatusNotFound)
		if got := filingSnapshot(t, a); got != before {
			t.Fatalf("%s changed Filing state: before=%+v after=%+v", refusal.name, before, got)
		}
		unchanged := journeyCall(t, a, "owner list after refusal", http.MethodGet,
			registrationPath, testTokenApplicant1, "")
		if string(unchanged.Body) != initialBody {
			t.Fatalf("%s changed the owner's list", refusal.name)
		}
	}

	staff := journeyCall(t, a, "checker in office A lists registration", http.MethodGet,
		registrationPath, testTokenCheckerA, "")
	assertObligationPage(t, staff, 12)
	taxpayerPage := journeyCall(t, a, "owner lists taxpayer obligations", http.MethodGet,
		taxpayerPath, testTokenApplicant1, "")
	assertObligationPage(t, taxpayerPage, 12)

	a.clock.Set(time.Date(2027, 1, 1, 1, 30, 0, 0, time.UTC))
	openedResp := journeyCall(t, a, "owner lists after the window opens", http.MethodGet,
		registrationPath, testTokenApplicant1, "")
	assertObligationPage(t, openedResp, 12)
	var opened filing.ObligationPage
	journeyDecode(t, "owner lists after the window opens", openedResp, &opened)
	first := opened.Obligations[0]
	if first.State != "open" || first.DaysRemaining == nil || *first.DaysRemaining != 19 {
		t.Fatalf("opened December obligation = %+v, want open with 19 days remaining", first)
	}
	if opened.Obligations[1].State != "scheduled" {
		t.Fatalf("January obligation before its window = %+v, want scheduled", opened.Obligations[1])
	}
	single := journeyCall(t, a, "owner reads one obligation", http.MethodGet,
		"/api/v1/obligations/"+first.Reference, testTokenApplicant1, "")
	journeyStatus(t, "owner reads one obligation", single, http.StatusOK)
	var item filing.ObligationView
	journeyDecode(t, "owner reads one obligation", single, &item)
	if item.State != "open" || item.DaysRemaining == nil || *item.DaysRemaining != 19 ||
		len(item.History) != 1 || item.History[0].ToState != "scheduled" ||
		item.History[0].Cause != "derived" || item.ViewStale {
		t.Fatalf("single obligation = %+v, want open with one derivation history row", item)
	}
	openFilter := journeyCall(t, a, "filter open obligations", http.MethodGet,
		registrationPath+"?state=open", testTokenApplicant1, "")
	assertObligationPage(t, openFilter, 1)
	vatFilter := journeyCall(t, a, "filter VAT obligations", http.MethodGet,
		registrationPath+"?tax_type=vat", testTokenApplicant1, "")
	assertObligationPage(t, vatFilter, 12)
	a.finishDelivery(t)
}

func assertObligationPage(t *testing.T, resp httpResult, want int) {
	t.Helper()
	journeyStatus(t, "obligation list", resp, http.StatusOK)
	var page filing.ObligationPage
	journeyDecode(t, "obligation list", resp, &page)
	if len(page.Obligations) != want || page.ViewStale || page.HasMore || page.NextCursor != "" {
		t.Fatalf("obligation page = %d rows stale=%v has_more=%v cursor=%q, want %d clean rows",
			len(page.Obligations), page.ViewStale, page.HasMore, page.NextCursor, want)
	}
}

func assertInitialObligations(t *testing.T, page filing.ObligationPage, today string) {
	t.Helper()
	if len(page.Obligations) != 12 {
		t.Fatalf("obligations = %d, want 12", len(page.Obligations))
	}
	first := page.Obligations[0]
	if first.RegistrationReference == "" || first.ReturnType != "vat_monthly" ||
		first.TaxType != "vat" || first.PeriodStart != today ||
		first.PeriodEnd != "2027-01-01" || first.OpensOn != "2027-01-01" ||
		first.StatutoryDueDate != "2027-01-20" || first.EffectiveDueDate != "2027-01-20" ||
		first.State != "scheduled" || first.Extended || first.ViewStale ||
		first.DaysRemaining == nil || *first.DaysRemaining != 36 {
		t.Fatalf("first obligation = %+v, want December scheduled due 2027-01-20 with 36 days remaining", first)
	}
	previous := ""
	for i, item := range page.Obligations {
		if previous != "" && item.EffectiveDueDate < previous {
			t.Fatalf("obligation %d due %s sorts before previous %s", i, item.EffectiveDueDate, previous)
		}
		previous = item.EffectiveDueDate
		if item.State != "scheduled" || item.Extended || item.ViewStale || item.DaysRemaining == nil {
			t.Fatalf("obligation %d = %+v, want scheduled live day count", i, item)
		}
		wantDays := obligationDaysBetween(t, today, item.EffectiveDueDate)
		if *item.DaysRemaining != wantDays {
			t.Fatalf("obligation %d days_remaining = %d, want %d for due %s",
				i, *item.DaysRemaining, wantDays, item.EffectiveDueDate)
		}
	}
	if got := page.Obligations[11].PeriodStart; got != "2027-11-01" {
		t.Fatalf("last obligation period start = %q, want 2027-11-01", got)
	}
}

func obligationDaysBetween(t *testing.T, from, to string) int {
	t.Helper()
	start, err := time.Parse(time.DateOnly, from)
	if err != nil {
		t.Fatalf("parse day %q: %v", from, err)
	}
	end, err := time.Parse(time.DateOnly, to)
	if err != nil {
		t.Fatalf("parse day %q: %v", to, err)
	}
	return int(end.Sub(start) / (24 * time.Hour))
}

// TestFilingJ22HolidayCalendarChangeThroughHTTP proves JR6 on the production
// build: after a restart with a pack that adds holidays, January's future
// effective due date moves to the next business day with one due-date-changed
// event, December's past due date does not move, and repeating the daily work
// changes nothing.
func TestFilingJ22HolidayCalendarChangeThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj22").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clockAt := time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC)
	a.clock.Set(clockAt)
	path := "/api/v1/registrations/" + vat.Reference + "/obligations"
	before := readJ22Obligation(t, a, path, "2027-01-01")
	if before.EffectiveDueDate != "2027-02-22" || before.StatutoryDueDate != "2027-02-20" {
		t.Fatalf("January obligation before restart = %+v, want effective 2027-02-22", before)
	}
	decemberBefore := readJ22Obligation(t, a, path, "2026-12-15")
	if decemberBefore.EffectiveDueDate != "2027-01-20" {
		t.Fatalf("December obligation before restart = %+v, want effective 2027-01-20", decemberBefore)
	}

	restarted := restartApp(t, a, withRestartPack(func(pack *countrypack.Pack) {
		pack.Calendar.Holidays = append(pack.Calendar.Holidays, "2027-01-20", "2027-02-22")
	}))
	if restarted.pack.Checksum() == a.pack.Checksum() {
		t.Fatal("restarted pack checksum did not change")
	}
	restartedPath := "/api/v1/registrations/" + vat.Reference + "/obligations"
	c := newFilingClock(t, restarted)
	if result := c.runDailyWork(); result.Date != "2027-01-21" {
		t.Fatalf("daily work date = %q, want 2027-01-21", result.Date)
	}
	january := readJ22Obligation(t, restarted, restartedPath, "2027-01-01")
	if january.EffectiveDueDate != "2027-02-23" || january.StatutoryDueDate != "2027-02-20" ||
		january.State != "scheduled" {
		t.Fatalf("January obligation after holiday edition = %+v, want effective 2027-02-23", january)
	}
	december := readJ22Obligation(t, restarted, restartedPath, "2026-12-15")
	if december.EffectiveDueDate != decemberBefore.EffectiveDueDate ||
		december.StatutoryDueDate != decemberBefore.StatutoryDueDate {
		t.Fatalf("December past due obligation moved: before=%+v after=%+v", decemberBefore, december)
	}
	assertJ22DueDateChangedEvents(t, restarted, vat.Reference, january.Reference)

	snapshot := filingSnapshot(t, restarted)
	c.assertRunIsQuiet()
	if after := filingSnapshot(t, restarted); after != snapshot {
		t.Fatalf("repeat daily work changed snapshot: before=%+v after=%+v", snapshot, after)
	}
	assertJ22DueDateChangedEvents(t, restarted, vat.Reference, january.Reference)
	restarted.finishDelivery(t)
}

func readJ22Obligation(t *testing.T, a *app, path, periodStart string) filing.ObligationView {
	t.Helper()
	resp := journeyCall(t, a, "read obligations for "+periodStart, http.MethodGet,
		path, testTokenApplicant1, "")
	journeyStatus(t, "read obligations for "+periodStart, resp, http.StatusOK)
	var page filing.ObligationPage
	journeyDecode(t, "read obligations for "+periodStart, resp, &page)
	for _, item := range page.Obligations {
		if item.PeriodStart == periodStart {
			return item
		}
	}
	t.Fatalf("obligations page has no period starting %s", periodStart)
	return filing.ObligationView{}
}

func assertJ22DueDateChangedEvents(t *testing.T, a *app, registration, obligation string) {
	t.Helper()
	rows, err := a.filingStore.Query(t.Context(),
		`SELECT subject, data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationDueDateChanged))
	if err != nil {
		t.Fatalf("query due date changed events: %v", err)
	}
	defer rows.Close()
	var events int
	for rows.Next() {
		var subject string
		var raw []byte
		if err := rows.Scan(&subject, &raw); err != nil {
			t.Fatalf("scan due date changed event: %v", err)
		}
		events++
		var payload struct {
			filing.ObligationDueDateChangedPayload
			SchemaID      string `json:"schema_id"`
			SchemaVersion int    `json:"schema_version"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode due date changed payload: %v", err)
		}
		if subject != registration || payload.SchemaID != "ObligationDueDateChanged" ||
			payload.SchemaVersion != 1 || payload.Obligation != obligation ||
			payload.PreviousDueDate != "2027-02-22" || payload.NewDueDate != "2027-02-23" ||
			payload.Cause != filing.ObligationDueDateCauseCalendar {
			t.Fatalf("due date changed event = subject %s payload %+v", subject, payload)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate due date changed events: %v", err)
	}
	if events != 1 {
		t.Fatalf("due date changed events = %d, want one", events)
	}
}
