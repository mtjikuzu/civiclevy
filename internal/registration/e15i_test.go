package registration

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func futureVATRequest(t *testing.T, s *testServer) (Application, TypeRegistration) {
	t.Helper()
	app := approveBusiness(t, s, "000001519", "Vera", "Vale", "500000.00", []any{})
	batch := createLaterTypeBatch(t, s, tokenOwner, app.Taxpayer.TIN, map[string]any{"type": "vat", "requested_start": fixedInstant.AddDate(0, 0, 30).Format(time.DateOnly)})
	return app, batch.Registrations[0]
}

func typeNoticeEvent(t *testing.T, s *testServer, app Application, reg TypeRegistration, action string) outbox.Event {
	t.Helper()
	kind := action + "_notice"
	event := e9aEvent(t, s, kind, reg.Reference)
	d := event.Data
	if d.Recipient != app.Owner || d.RegistrationReference != reg.Reference || d.RequestReference != reg.Reference || d.TaxType != reg.Type || d.EffectiveDate != reg.RequestedStart || d.Reason != action {
		t.Fatalf("unexpected notice data %+v", d)
	}
	if count := scalarInt(t, s.store, `SELECT count(*) FROM domain_events_outbox WHERE event_type=$1 AND data->>'target'=$2`, event.Type, reg.Reference); count != 1 {
		t.Fatalf("%s events = %d", kind, count)
	}
	return event
}

func receiveTypeNoticeTwice(t *testing.T, s *testServer, event outbox.Event) {
	t.Helper()
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	for range 2 {
		if err := receiver.Receive(t.Context(), NoticeDestination, event); err != nil {
			t.Fatal(err)
		}
	}
}

func TestE15iFutureSelfServiceVATReplaysOneApprovalAndActivationNotice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app, reg := futureVATRequest(t, s)
	for range 2 {
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(app.Taxpayer.TIN, reg.Reference, "approve"), approveBody(t, 1), "e15i-approval"), http.StatusOK)
	}
	for range 2 {
		r7cRunDueWork(t, s, reg.RequestedStart)
	}
	for _, action := range []string{ActionTypeRegistrationRequested, ActionTypeRegistrationApproved, ActionTypeRegistrationActivated} {
		event := typeNoticeEvent(t, s, app, reg, action)
		receiveTypeNoticeTwice(t, s, event)
		if count := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice WHERE event_id=$1 AND state='pending' AND recipient='000001519@example.test'`, event.ID); count != 1 {
			t.Fatalf("%s notices = %d", action, count)
		}
	}
}

func TestE15iRejectionWithoutContactCommitsOneUnsendableNotice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app, reg := futureVATRequest(t, s)
	e5aExec(t, s, `UPDATE party_profile_version SET profile=profile-'channels'-'contact'-'addresses' WHERE party=$1`, app.Party)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(app.Taxpayer.TIN, reg.Reference, "reject"), actionBody(t, 1, "private checker notes"), ""), http.StatusOK)
	event := typeNoticeEvent(t, s, app, reg, ActionTypeRegistrationRejected)
	receiveTypeNoticeTwice(t, s, event)
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference=$1`, reg.Reference); got != TypeRegistrationStateRejected {
		t.Fatalf("state = %s", got)
	}
	if count := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice WHERE event_id=$1 AND state='unsendable' AND reason='no_recipient' AND recipient IS NULL AND channel IS NULL`, event.ID); count != 1 {
		t.Fatalf("unsendable notices = %d", count)
	}
}

func TestE15iFailedDeliveryLeavesWithdrawalCommitted(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app, reg := futureVATRequest(t, s)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, typeActionPath(app.Taxpayer.TIN, reg.Reference, "withdraw"), actionBody(t, 1, "private owner notes"), ""), http.StatusOK)
	event := typeNoticeEvent(t, s, app, reg, ActionTypeRegistrationWithdrawn)
	e5aExec(t, s, `ALTER TABLE owner_notice ADD CONSTRAINT fail_delivery CHECK (channel <> 'email')`)
	if err := NewNoticeReceiver(s.store, s.clock, s.pack).Receive(t.Context(), NoticeDestination, event); err == nil {
		t.Fatal("expected notice write failure")
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference=$1`, reg.Reference); got != TypeRegistrationStateCancelled {
		t.Fatalf("state = %s", got)
	}
	e5aExec(t, s, `ALTER TABLE owner_notice DROP CONSTRAINT fail_delivery`)
	receiveTypeNoticeTwice(t, s, event)
}

func TestE15iBlockedActivationReplayQueuesOneNotice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000001520", "Bela", "Brook", "500000.00", []any{})
	day := fixedInstant.AddDate(0, 0, 20).Format(time.DateOnly)
	reg := createLaterTypeBatch(t, s, tokenOwner, app.Taxpayer.TIN, map[string]any{"type": "paye", "requested_start": day}).Registrations[0]
	r7cApproveFuturePAYE(t, s, app.Taxpayer.TIN, reg.Reference, day)
	e5aExec(t, s, `UPDATE party_profile_version SET profile=jsonb_set(profile,'{employee_count}','0'::jsonb) WHERE party=$1`, app.Party)
	for range 2 {
		r7cRunDueWork(t, s, day)
	}
	event := typeNoticeEvent(t, s, app, reg, ActionTypeRegistrationActivationBlocked)
	receiveTypeNoticeTwice(t, s, event)
}
