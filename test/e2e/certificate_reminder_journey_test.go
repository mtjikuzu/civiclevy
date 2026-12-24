package e2e

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

const j44ReminderValidUntil = "2027-12-14"

type j44ReminderNotice struct {
	channel, recipient, body, state string
}

func j44RunDaily(t *testing.T, a *app, step string) {
	t.Helper()
	resp := journeyStepRequest(t, a, step, http.MethodPost, "/api/v1/due-work", testTokenService, map[string]any{})
	due := journeyDecodeResponse[journeyDueWork](t, step, resp, http.StatusOK)
	requireJourneyEqual(t, step+" date", due.Date, a.clock.Now().UTC().Format(time.DateOnly))
}

func j44ValidRegistrationSerial(t *testing.T, a *app, taxpayer string) string {
	t.Helper()
	return readJSONString(t, a.store,
		`SELECT serial FROM issued_credential
		 WHERE taxpayer = $1 AND kind = 'registration' AND status = 'valid'`, taxpayer)
}

func j44ReminderEventCount(t *testing.T, a *app) int64 {
	t.Helper()
	return readJSONCount(t, a.store,
		`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`,
		outbox.EventType(countrypack.CertificateExpiry))
}

func j44ReminderEventCountForSerial(t *testing.T, a *app, serial string) int64 {
	t.Helper()
	return readJSONCount(t, a.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'target' = $2`,
		outbox.EventType(countrypack.CertificateExpiry), serial)
}

func j44ReminderNoticeCount(t *testing.T, a *app) int64 {
	t.Helper()
	return readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice WHERE family = $1`,
		countrypack.CertificateExpiry)
}

func j44ReminderEventID(t *testing.T, a *app, serial string) string {
	t.Helper()
	return readJSONString(t, a.store,
		`SELECT event_id FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'target' = $2`,
		outbox.EventType(countrypack.CertificateExpiry), serial)
}

func j44WaitReminderDelivered(t *testing.T, a *app, eventID string) {
	t.Helper()
	j44WaitFor(t, "reminder delivery acknowledged", func() (bool, error) {
		var total, acknowledged int64
		err := a.store.QueryRow(t.Context(),
			`SELECT count(*), count(*) FILTER (WHERE state = 'acknowledged')
			 FROM event_delivery WHERE event_id = $1`, eventID).Scan(&total, &acknowledged)
		return total == 2 && acknowledged == 2, err
	})
}

func j44AssertReminderEvent(t *testing.T, a *app, eventID, serial string) {
	t.Helper()
	var target, effective, action, recipient, destinations string
	var eventTime time.Time
	err := a.store.QueryRow(t.Context(),
		`SELECT data->>'target', data->>'effective_date', data->>'action',
		        COALESCE(data->>'recipient', ''), event_time
		 FROM domain_events_outbox WHERE event_id = $1`, eventID,
	).Scan(&target, &effective, &action, &recipient, &eventTime)
	if err != nil {
		t.Fatalf("load reminder event %s: %v", eventID, err)
	}
	requireJourneyEqual(t, "reminder target", target, serial)
	requireJourneyEqual(t, "reminder effective date", effective, j44ReminderValidUntil)
	requireJourneyEqual(t, "reminder action", action, countrypack.CertificateExpiry)
	requireJourneyEqual(t, "reminder owner", recipient, "principal-applicant-1")
	requireJourneyTrue(t, "reminder event time", eventTime.Equal(time.Date(2027, 11, 14, 12, 0, 0, 0, time.UTC)))
	if err := a.store.QueryRow(t.Context(),
		`SELECT string_agg(destination, ',' ORDER BY destination)
		 FROM event_delivery WHERE event_id = $1`, eventID,
	).Scan(&destinations); err != nil {
		t.Fatalf("load reminder deliveries for %s: %v", eventID, err)
	}
	requireJourneyEqual(t, "reminder delivery destinations", destinations, "local,owner_notices")
}

func j44AssertReminderNotices(t *testing.T, a *app, eventID, serial string) {
	t.Helper()
	rows, err := a.store.Query(t.Context(),
		`SELECT channel, COALESCE(recipient, ''), COALESCE(body, ''), state
		 FROM owner_notice WHERE event_id = $1 ORDER BY channel`, eventID)
	if err != nil {
		t.Fatalf("load reminder notices for %s: %v", eventID, err)
	}
	defer rows.Close()
	body := "Your credential " + serial + " is valid through " + j44ReminderValidUntil + "."
	want := map[string]j44ReminderNotice{
		"email":  {"email", "ada@example.test", body, "sent"},
		"sms":    {"sms", "+12345678", body, "sent"},
		"portal": {"portal", "principal-applicant-1", body, "delivered"},
		"letter": {"letter", "2 Moved Road, Town, NORTH, 12345, HOME", body, "pending"},
	}
	got := make(map[string]j44ReminderNotice)
	for rows.Next() {
		var notice j44ReminderNotice
		if err := rows.Scan(&notice.channel, &notice.recipient, &notice.body, &notice.state); err != nil {
			t.Fatalf("scan reminder notice: %v", err)
		}
		got[notice.channel] = notice
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate reminder notices: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("reminder notices = %+v, want %+v", got, want)
	}
	for channel, expected := range want {
		if got[channel] != expected {
			t.Fatalf("reminder %s notice = %+v, want %+v", channel, got[channel], expected)
		}
	}
}

// TestJ44CertificateLapseReminderJourneyThroughHTTP issues a registration
// certificate, replaces it through the production address amendment route and
// dispatcher, then advances the injected clock to the configured reminder
// window. The daily due-work path queues one reminder for the current
// certificate only, the production event dispatcher renders it to the owner's
// channels, and neither rerunning the daily run nor another dispatcher pass
// duplicates it. A replaced serial and a later certificate that is not due get
// no reminder.
func TestJ44CertificateLapseReminderJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithEventDelivery(t, newTestDatabase(t, "cert-reminder").url)

	due := registerAndApproveTaxpayer(t, a, registrationSetup{})
	j44WaitCredentialDeliveries(t, a, j44EventID(t, a, j44RegistrationCompleted, due.Reference))
	dueTaxpayer := due.Application.Taxpayer.Reference
	originalSerial := j44ValidRegistrationSerial(t, a, dueTaxpayer)
	requireJourneyEqual(t, "original certificate valid until", readJSONString(t, a.store,
		`SELECT to_char(valid_until, 'YYYY-MM-DD') FROM issued_credential
		 WHERE taxpayer = $1 AND serial = $2`, dueTaxpayer, originalSerial), j44ReminderValidUntil)

	amendment := j44MoveAddress(t, a, due)
	key := readJSONString(t, a.store,
		`SELECT request_key FROM outbound_request WHERE amendment = $1 AND kind = 'certificate_replacement'`,
		amendment)
	requireJourneyTrue(t, "certificate replacement queued", key != "")
	replacementEvent := j44EventID(t, a, j44CertificateReplacement, key)
	j44WaitCredentialDeliveries(t, a, replacementEvent)
	replacementSerial := j44ValidRegistrationSerial(t, a, dueTaxpayer)
	requireJourneyTrue(t, "replacement serial differs", replacementSerial != "" && replacementSerial != originalSerial)
	requireJourneyEqual(t, "replacement inherits expiry", readJSONString(t, a.store,
		`SELECT to_char(valid_until, 'YYYY-MM-DD') FROM issued_credential
		 WHERE taxpayer = $1 AND serial = $2`, dueTaxpayer, replacementSerial), j44ReminderValidUntil)
	requireJourneyEqual(t, "invalidated original certificates", readJSONCount(t, a.store,
		`SELECT count(*) FROM issued_credential
		 WHERE taxpayer = $1 AND serial = $2 AND kind = 'registration' AND status = 'invalid'`,
		dueTaxpayer, originalSerial), int64(1))

	a.clock.Set(time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC))
	notDueProfile := validOrganisationProfile()
	notDueProfile["contact"] = map[string]any{
		"email": "notdue@example.test", "phone": "+12345679",
	}
	notDueProfile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "2 Other Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	notDue := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: testTokenApplicant2, Profile: notDueProfile,
	})
	j44WaitCredentialDeliveries(t, a, j44EventID(t, a, j44RegistrationCompleted, notDue.Reference))
	notDueTaxpayer := notDue.Application.Taxpayer.Reference
	notDueSerial := j44ValidRegistrationSerial(t, a, notDueTaxpayer)
	requireJourneyEqual(t, "not due certificate valid until", readJSONString(t, a.store,
		`SELECT to_char(valid_until, 'YYYY-MM-DD') FROM issued_credential
		 WHERE taxpayer = $1 AND serial = $2`, notDueTaxpayer, notDueSerial), "2028-01-14")

	a.clock.Set(time.Date(2027, 11, 13, 12, 0, 0, 0, time.UTC))
	j44RunDaily(t, a, "daily run before the reminder window")
	requireJourneyEqual(t, "reminder events before the window", j44ReminderEventCount(t, a), int64(0))
	requireJourneyEqual(t, "reminder notices before the window", j44ReminderNoticeCount(t, a), int64(0))

	a.clock.Set(time.Date(2027, 11, 14, 12, 0, 0, 0, time.UTC))
	j44RunDaily(t, a, "daily run at the thirty-day reminder")
	requireJourneyEqual(t, "reminder events", j44ReminderEventCount(t, a), int64(1))
	requireJourneyEqual(t, "reminders for replacement serial",
		j44ReminderEventCountForSerial(t, a, replacementSerial), int64(1))
	requireJourneyEqual(t, "reminders for replaced serial",
		j44ReminderEventCountForSerial(t, a, originalSerial), int64(0))
	requireJourneyEqual(t, "reminders for certificate not due",
		j44ReminderEventCountForSerial(t, a, notDueSerial), int64(0))

	eventID := j44ReminderEventID(t, a, replacementSerial)
	j44WaitReminderDelivered(t, a, eventID)
	j44WaitFor(t, "reminder notices sent by the dispatch hook", func() (bool, error) {
		var sent int64
		err := a.store.QueryRow(t.Context(),
			`SELECT count(*) FROM owner_notice WHERE event_id = $1
			 AND channel IN ('email', 'sms') AND state = 'sent' AND attempts = 1`, eventID).Scan(&sent)
		return sent == 2, err
	})
	j44AssertReminderEvent(t, a, eventID, replacementSerial)
	j44AssertReminderNotices(t, a, eventID, replacementSerial)

	j44RunDaily(t, a, "repeated daily run at the reminder")
	time.Sleep(150 * time.Millisecond)
	requireJourneyEqual(t, "reminder events after repeated run", j44ReminderEventCount(t, a), int64(1))
	requireJourneyEqual(t, "reminder notices after repeated run", j44ReminderNoticeCount(t, a), int64(4))
	requireJourneyEqual(t, "reminder deliveries after repeated run", readJSONCount(t, a.store,
		`SELECT count(*) FROM event_delivery WHERE event_id = $1`, eventID), int64(2))
	requireJourneyEqual(t, "reminder delivery attempts after repeated run", readJSONCount(t, a.store,
		`SELECT count(*) FROM event_delivery_attempt a
		 JOIN event_delivery d ON d.id = a.delivery_id WHERE d.event_id = $1`, eventID), int64(2))
}
