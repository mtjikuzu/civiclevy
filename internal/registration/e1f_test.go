package registration

import (
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func TestE1fCompletionReplayRendersOneEmailAndOneLetter(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	event := e9aEvent(t, s, ActionCompleted, app.Reference)
	for range 2 {
		receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
		if err := receiver.Receive(t.Context(), NoticeDestination, event); err != nil {
			t.Fatal(err)
		}
	}
	var channels, recipients, bodies []string
	err := s.store.QueryRow(t.Context(), `SELECT array_agg(channel ORDER BY channel),array_agg(recipient ORDER BY channel),array_agg(body)
 FROM owner_notice WHERE event_id=$1 AND family=$2 AND state='pending'`, event.ID, ActionCompleted).Scan(&channels, &recipients, &bodies)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(channels, ",") != "email,letter" || recipients[0] != "ada@example.test" || !strings.HasPrefix(recipients[1], "1 Main St") {
		t.Fatalf("routes %v %v", channels, recipients)
	}
	for _, body := range bodies {
		if !strings.Contains(body, app.Taxpayer.TIN) || !strings.Contains(body, "****78") || strings.Contains(body, "123456") {
			t.Errorf("unexpected body %q", body)
		}
	}
}

func TestE1fRejectionWithoutAddressIsUnsendable(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", map[string]any{"contact": map[string]any{"phone": "+12345678"}})
	event, err := outbox.AppendTransition(t.Context(), s.store, outbox.Transition{Subject: draft.Reference, Revision: 1, Action: ActionRejected, PreviousState: StateSubmitted, NextState: StateRejected, Time: fixedInstant})
	if err != nil {
		t.Fatal(err)
	}
	if err := NewNoticeReceiver(s.store, s.clock, s.pack).Receive(t.Context(), NoticeDestination, event); err != nil {
		t.Fatal(err)
	}
	var count int
	err = s.store.QueryRow(t.Context(), `SELECT count(*) FROM owner_notice WHERE event_id=$1 AND state='unsendable' AND reason='no_recipient' AND channel IS NULL AND recipient IS NULL`, event.ID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("unsendable rows %d: %v", count, err)
	}
}

func TestE1fJuneEventUsesEarlierTemplateEvenWhenDeliveredInDecember(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	event := e9aEvent(t, s, ActionCompleted, app.Reference)
	event.Time = time.Date(2026, time.June, 30, 23, 59, 59, 0, time.UTC)
	if err := NewNoticeReceiver(s.store, s.clock, s.pack).Receive(t.Context(), NoticeDestination, event); err != nil {
		t.Fatal(err)
	}
	var version int
	err := s.store.QueryRow(t.Context(), `SELECT template_version FROM owner_notice WHERE event_id=$1 AND channel='email'`, event.ID).Scan(&version)
	if err != nil || version != 1 {
		t.Fatalf("version %d: %v", version, err)
	}
}

func TestNoticePreferencesAndLanguage(t *testing.T) {
	t.Parallel()
	event := outbox.Event{Time: fixedInstant}
	family := countrypack.NoticeFamily{Templates: []countrypack.NoticeTemplate{
		{Channel: "letter", Language: "fr", Version: 1, Body: "Bonjour"},
		{Channel: "email", Language: "fr", Version: 1, Body: "Bonjour"},
		{Channel: "email", Language: "en", Version: 1, Body: "Hello"},
	}}
	profile := party.Profile{Contact: &party.Contact{Language: stringPtr("fr"), Email: stringPtr("a@example.test")}, Addresses: []party.Address{
		{Use: stringPtr("physical"), FirstLine: stringPtr("House")},
		{Use: stringPtr("postal"), FirstLine: stringPtr(" ")},
		{Use: stringPtr("postal"), FirstLine: stringPtr("Box 2"), Locality: stringPtr("Town")},
	}}
	profile.CorrespondencePreference = stringPtr("postal")
	owner := noticeOwner{profile: profile}
	lang, rows := owner.render(event, family, "en")
	if lang != "fr" || len(rows) != 1 || rows[0].recipient != "Box 2, Town" || rows[0].body != "Bonjour" {
		t.Fatalf("postal preference: %+v", rows)
	}
	profile.Contact.CorrespondencePreference = stringPtr("email")
	_, rows = owner.render(event, family, "en")
	if len(rows) != 1 || rows[0].recipient != "a@example.test" || rows[0].body != "Bonjour" {
		t.Fatalf("email preference: %+v", rows)
	}
	_, rows = noticeOwner{}.render(event, family, "de")
	if len(rows) != 1 || rows[0].reason != "no_template" {
		t.Fatalf("unknown language: %+v", rows)
	}
}

func TestOwnerNoticeRetryAfterFailedWrite(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000981", "Nora", "North")
	s := fx.s
	event, err := outbox.AppendOwnerNotice(t.Context(), s.store, outbox.OwnerNotice{Request: "req-reminder", Kind: outbox.ActionSuspensionReminder, Registration: fx.vat.Reference, Owner: fx.app.Owner, Time: fixedInstant})
	if err != nil {
		t.Fatal(err)
	}
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	e5aExec(t, s, `ALTER TABLE owner_notice ADD CONSTRAINT reject_letter CHECK (channel <> 'letter')`)
	if err := receiver.Receive(t.Context(), NoticeDestination, event); err == nil {
		t.Fatal("expected letter failure")
	}
	e5aExec(t, s, `ALTER TABLE owner_notice DROP CONSTRAINT reject_letter`)
	if err := receiver.Receive(t.Context(), NoticeDestination, event); err != nil {
		t.Fatal(err)
	}
	var count int
	err = s.store.QueryRow(t.Context(), `SELECT count(*) FROM owner_notice WHERE event_id=$1`, event.ID).Scan(&count)
	if err != nil || count != 2 {
		t.Fatalf("retried notice rows %d: %v", count, err)
	}
}
