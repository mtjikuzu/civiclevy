package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// TestFilingF2cReminderStageThroughDueWork proves the production daily route
// runs Filing's claimed reminder stage from the pack offsets: a reminder is
// sent once on each offset day, a repeat run on the same day changes nothing,
// and filing the return before a later offset stops that reminder.
func TestFilingF2cReminderStageThroughDueWork(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingf2c").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	c := newFilingClock(t, a)
	c.toDay("2027-01-01")
	f2cE2EAssertCounts(t, a, 0, 0, 0)

	c.toDay("2027-01-13")
	a.dispatchPass(t)
	f2cE2EAssertCounts(t, a, 1, 1, 1)
	f2cE2EAssertReminder(t, a, vat.Reference, "before_7", -7, "notice-000001", "2027-01-13")
	c.assertRunIsQuiet()

	c.toDay("2027-01-14")
	a.dispatchPass(t)
	f2cE2EAssertCounts(t, a, 1, 1, 1)

	c.toDay("2027-01-19")
	a.dispatchPass(t)
	f2cE2EAssertCounts(t, a, 2, 2, 2)
	f2cE2EAssertReminder(t, a, vat.Reference, "before_1", -1, "notice-000002", "2027-01-19")

	c.atLocal("2027-01-20", "09:00:00")
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	opened := filingSaveCleanDraft(t, a, testTokenApplicant1, obligation.Reference)
	submitted := a.filingSubmitCall(t, "owner submits return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", testTokenApplicant1,
		`{"acknowledged_warnings":[]}`, "filing-f2c-submit")
	journeyDecodeResponse[filing.ReturnVersionView](t, "owner submits return",
		submitted, http.StatusCreated)

	c.toDay("2027-01-21")
	a.dispatchPass(t)
	f2cE2EAssertCounts(t, a, 2, 2, 2)
	if got := f2cE2ECount(t, a.filingStore,
		`SELECT count(*) FROM obligation_reminder WHERE offset_days = 1`); got != 0 {
		t.Fatalf("filed obligation got after_1 reminder rows = %d, want 0", got)
	}
	a.finishDelivery(t)
}

type f2cE2ECounts struct {
	rows, events, notices int
}

func f2cE2EAssertCounts(t *testing.T, a *app, rows, events, notices int) {
	t.Helper()
	got := f2cE2ECounts{
		rows: f2cE2ECount(t, a.filingStore, `SELECT count(*) FROM obligation_reminder`),
		events: f2cE2ECount(t, a.filingStore,
			`SELECT count(*) FROM outbox WHERE event_type = $1`,
			filing.EventType(filing.ActionFilingReminder)),
		notices: f2cE2ECount(t, a.store,
			`SELECT count(*) FROM owner_notice WHERE family = 'filing_reminder'`),
	}
	want := f2cE2ECounts{rows: rows, events: events, notices: notices}
	if got != want {
		t.Fatalf("reminder counts = %+v, want %+v", got, want)
	}
}

func f2cE2ECount(t *testing.T, st *store.Store, query string, args ...any) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return count
}

func f2cE2EAssertReminder(t *testing.T, a *app, registration, step string,
	offset int, noticeNumber, sentOn string,
) {
	t.Helper()
	eventID, payload := f2cE2EFindReminderEvent(t, a, registration, step)
	assertF2cReminderPayload(t, payload, offset, noticeNumber)
	f2cE2EAssertReminderSentOn(t, a, offset, sentOn)
	f2cE2EAssertReminderNotice(t, a, eventID, noticeNumber)
}

func f2cE2EFindReminderEvent(t *testing.T, a *app, registration, step string) (string, filing.ReminderPayload) {
	t.Helper()
	rows, err := a.filingStore.Query(t.Context(),
		`SELECT event_id, data FROM outbox WHERE event_type = $1 ORDER BY id`,
		filing.EventType(filing.ActionFilingReminder))
	if err != nil {
		t.Fatalf("read filing_reminder events: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			t.Fatalf("scan filing_reminder event: %v", err)
		}
		var payload filing.ReminderPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode filing_reminder payload: %v", err)
		}
		if payload.RegistrationReference == registration && payload.Step == step {
			return id, payload
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate filing_reminder events: %v", err)
	}
	t.Fatalf("no filing_reminder event for %s step %s", registration, step)
	return "", filing.ReminderPayload{}
}

func assertF2cReminderPayload(t *testing.T, payload filing.ReminderPayload,
	offset int, noticeNumber string,
) {
	t.Helper()
	if payload.OffsetDays != offset || payload.NoticeNumber != noticeNumber ||
		payload.ReturnType != "vat_monthly" || payload.PeriodStart != "2026-12-15" ||
		payload.PeriodEnd != "2027-01-01" || payload.DueDate != "2027-01-20" {
		t.Fatalf("filing_reminder payload = %+v", payload)
	}
}

func f2cE2EAssertReminderSentOn(t *testing.T, a *app, offset int, sentOn string) {
	t.Helper()
	var sent string
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT sent_on FROM obligation_reminder WHERE offset_days = $1`,
		offset).Scan(&sent); err != nil {
		t.Fatalf("read sent_on for offset %d: %v", offset, err)
	}
	if sent != sentOn {
		t.Fatalf("reminder offset %d sent_on = %q, want %s", offset, sent, sentOn)
	}
}

func f2cE2EAssertReminderNotice(t *testing.T, a *app, eventID, noticeNumber string) {
	t.Helper()
	var channel, recipient, body, number string
	if err := a.store.QueryRow(t.Context(),
		`SELECT channel, recipient, body, COALESCE(notice_number, '') FROM owner_notice
		 WHERE event_id = $1 AND family = 'filing_reminder'`, eventID).
		Scan(&channel, &recipient, &body, &number); err != nil {
		t.Fatalf("read filing_reminder notice: %v", err)
	}
	if channel != "email" || recipient != "ada@example.test" || number != noticeNumber {
		t.Fatalf("filing_reminder notice = %s/%s number=%s, want email/ada@example.test/%s",
			channel, recipient, number, noticeNumber)
	}
	assertF2cReminderNoticeBody(t, body, noticeNumber)
}

func assertF2cReminderNoticeBody(t *testing.T, body, noticeNumber string) {
	t.Helper()
	for _, want := range []string{"vat_monthly", "2026-12-15", "2027-01-01", noticeNumber} {
		if !strings.Contains(body, want) {
			t.Errorf("filing_reminder notice body %q does not contain %q", body, want)
		}
	}
	for _, forbidden := range []string{"ada@example.test", "+12345678"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("filing_reminder notice body %q exposes %q", body, forbidden)
		}
	}
}
