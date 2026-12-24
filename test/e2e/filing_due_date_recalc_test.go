package e2e

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// TestFilingF2eHolidayCalendarChangeThroughRestart proves the F2e job on the
// production build after a restart with a pack that adds holidays: a future
// due date moves to the next business day with one event, a past due date
// stays unchanged, and repeating the daily work changes nothing.
func TestFilingF2eHolidayCalendarChangeThroughRestart(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingf2e").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clockAt := time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC)
	a.clock.Set(clockAt)
	restarted := restartApp(t, a, withRestartPack(func(pack *countrypack.Pack) {
		pack.Calendar.Holidays = append(pack.Calendar.Holidays, "2027-01-20", "2027-02-22")
	}))
	if restarted.pack.Checksum() == a.pack.Checksum() {
		t.Fatal("restarted pack checksum did not change")
	}

	c := newFilingClock(t, restarted)
	result := c.runDailyWork()
	if result.Date != "2027-01-21" {
		t.Fatalf("daily work date = %q, want 2027-01-21", result.Date)
	}
	december := readF2eObligation(t, restarted, vat.Reference, "2026-12-15")
	if december.effective != "2027-01-20" || december.revision != 2 {
		t.Fatalf("December past due obligation = %+v, want effective 2027-01-20", december)
	}
	january := readF2eObligation(t, restarted, vat.Reference, "2027-01-01")
	if january.statutory != "2027-02-20" || january.effective != "2027-02-23" ||
		january.revision != 2 {
		t.Fatalf("January obligation = %+v, want effective 2027-02-23", january)
	}
	assertF2eDueDateChangedEvents(t, restarted, vat.Reference,
		filing.ObligationReference(vat.Reference, "vat_monthly", "2027-01-01"),
		"2027-02-22", "2027-02-23")
	before := filingSnapshot(t, restarted)
	c.assertRunIsQuiet()
	if after := filingSnapshot(t, restarted); after != before {
		t.Fatalf("repeat daily work changed snapshot: before=%+v after=%+v", before, after)
	}
	assertF2eDueDateChangedEvents(t, restarted, vat.Reference,
		filing.ObligationReference(vat.Reference, "vat_monthly", "2027-01-01"),
		"2027-02-22", "2027-02-23")
}

type f2eObligation struct {
	statutory, effective string
	revision             int
}

func readF2eObligation(t *testing.T, a *app, registration, periodStart string) f2eObligation {
	t.Helper()
	var out f2eObligation
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT statutory_due_date, effective_due_date, revision
		 FROM obligation WHERE registration_reference = $1 AND period_start = $2`,
		registration, periodStart).Scan(&out.statutory, &out.effective, &out.revision); err != nil {
		t.Fatalf("read obligation %s %s: %v", registration, periodStart, err)
	}
	return out
}

func assertF2eDueDateChangedEvents(t *testing.T, a *app, registration, obligation, previous, next string) {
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
			payload.PreviousDueDate != previous || payload.NewDueDate != next ||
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
