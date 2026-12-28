package registration

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func december(day int) time.Time { return time.Date(2026, 12, day, 12, 0, 0, 0, time.UTC) }

func expiringRegistration(t *testing.T) (*testServer, *mutableClock, Application, string) {
	t.Helper()
	c := &mutableClock{at: december(0)}
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.Credential.Validity[credential.KindRegistration] = countrypack.CredentialValidity{Days: 32, ReminderDays: []int{30, 14, 7}}
	s := newTestServerAt(t, pack, c)
	app := approveBusiness(t, s, "000000983", "Nora", "North", "500000.00", []any{})
	deliverCredential(t, s, ActionCompleted, app.Reference)
	return s, c, app, currentSerial(t, s)
}

func currentSerial(t *testing.T, s *testServer) string {
	t.Helper()
	var serial string
	if err := s.store.QueryRow(t.Context(), `SELECT serial FROM issued_credential WHERE status='valid'`).Scan(&serial); err != nil {
		t.Fatal(err)
	}
	return serial
}

func checkReminders(t *testing.T, s *testServer, serial string, day int, want int64) {
	t.Helper()
	got := scalarInt(t, s.store, `SELECT count(*) FROM domain_events_outbox WHERE event_type=$1 AND data->>'target'=$2 AND event_time::date=$3`, outbox.EventType(countrypack.CertificateExpiry), serial, december(day))
	if got != want {
		t.Fatalf("day %d serial %s: got %d reminders, want %d", day, serial, got, want)
	}
}

func TestE9gDailyReplayQueuesOneReminderPerSerialAndOffset(t *testing.T) {
	t.Parallel()
	s, c, _, serial := expiringRegistration(t)
	for _, day := range []int{1, 17, 24} {
		c.Set(december(day))
		e3aRunDaily(t, s.svc, "first")
		e3aRunDaily(t, s.svc, "again")
		checkReminders(t, s, serial, day, 1)
	}
	event := e9aEvent(t, s, countrypack.CertificateExpiry, serial)
	if event.Data.EffectiveDate != "2026-12-31" {
		t.Fatal(event.Data)
	}
	if err := NewNoticeReceiver(s.store, c, s.pack).Receive(t.Context(), NoticeDestination, event); err != nil {
		t.Fatal(err)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM owner_notice WHERE event_id=$1 AND body LIKE '%2026-12-31%' AND channel='email' AND state='pending'`, event.ID) != 1 {
		t.Fatal("missing owner reminder")
	}
}

func TestE9gReplacementKeepsExpiryAndRemindsOnlyNewSerial(t *testing.T) {
	t.Parallel()
	s, c, app, old := expiringRegistration(t)
	c.Set(december(10))
	if err := outbox.AppendProfileReplacement(t.Context(), s.store, "replace-dec", app.TaxpayerRef, c.Now()); err != nil {
		t.Fatal(err)
	}
	deliverCredential(t, s, outbox.ActionCertificateReplacement, "replace-dec")
	serial := currentSerial(t, s)
	if old == serial {
		t.Fatal("serial unchanged")
	}
	c.Set(december(24))
	e3aRunDaily(t, s.svc, "after-replacement")
	checkReminders(t, s, old, 24, 0)
	checkReminders(t, s, serial, 24, 1)
	records, err := credential.ListSignedByTaxpayer(t.Context(), s.store, app.TaxpayerRef)
	if err != nil || len(records) != 2 {
		t.Fatal(err)
	}
}

func TestE9gLapseAfterFinalDayDoesNotRevoke(t *testing.T) {
	t.Parallel()
	s, c, app, serial := expiringRegistration(t)
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatal(err)
	}
	records, err := credential.ListSignedByTaxpayer(t.Context(), s.store, app.TaxpayerRef)
	if err != nil || len(records) != 1 {
		t.Fatal(err)
	}
	doc, err := credential.VerifyCredential(records[0].Credential, signer.PublicKey())
	if err != nil || doc.ValidUntil != "2026-12-31T23:59:59Z" {
		t.Fatalf("validUntil %q: %v", doc.ValidUntil, err)
	}
	handler := signer.VerificationHandler(s.store, c)
	midnight := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		at   time.Time
		body string
	}{
		{midnight.Add(-time.Nanosecond), `{"signature_valid":true,"current":true}`},
		{midnight, `{"signature_valid":true,"lapsed":true,"current":false}`},
	} {
		c.Set(tc.at)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v/"+serial, nil)
		req.SetPathValue("serial", serial)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Body.String() != tc.body+"\n" {
			t.Fatal(rec.Body.String())
		}
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, certificatePath, "", ""), http.StatusNotFound)
	if currentSerial(t, s) != serial {
		t.Fatal("lapse changed persisted state")
	}
}

func TestE9gOnlyRecordedIdentityExpiryQueuesSafeReminder(t *testing.T) {
	t.Parallel()
	s, c, app, _ := expiringRegistration(t)
	c.Set(december(1))
	e3aRunDaily(t, s.svc, "no-expiry")
	if scalarInt(t, s.store, `SELECT count(*) FROM domain_events_outbox WHERE event_type=$1`, outbox.EventType(countrypack.IdentityExpiry)) != 0 {
		t.Fatal("reminded without expiry")
	}
	profile, found, err := loadPartyProfile(t.Context(), s.store, app.Party, 1)
	if err != nil || !found {
		t.Fatal(err)
	}
	profile.Identity.DocumentKind = stringPtr("passport")
	profile.Identity.DocumentNumber = stringPtr("AB123456")
	profile.Identity.DocumentExpiry = stringPtr("2026-12-31")
	if err := insertPartyProfile(t.Context(), s.store, app.Party, 2, profile, c.Now()); err != nil {
		t.Fatal(err)
	}
	ok, err := updatePartyProfileRevision(t.Context(), s.store, partyProfileRevisionInput{reference: app.Party, expectedRevision: 1, nextRevision: 2, display: "Nora North", now: c.Now()})
	if err != nil || !ok {
		t.Fatal(err)
	}
	for range 2 {
		e3aRunDaily(t, s.svc, "with-expiry")
	}
	event := e9aEvent(t, s, countrypack.IdentityExpiry, app.Party)
	if scalarInt(t, s.store, `SELECT count(*) FROM domain_events_outbox WHERE event_type=$1 AND envelope::text NOT LIKE '%AB123456%' AND data::text NOT LIKE '%AB123456%'`, event.Type) != 1 {
		t.Fatal("expected one safe reminder")
	}
	if err := NewNoticeReceiver(s.store, c, s.pack).Receive(t.Context(), NoticeDestination, event); err != nil {
		t.Fatal(err)
	}
}
