package outbox

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestAppendDeregistrationNoticeAndCertificateIdempotently(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	notice := DeregistrationNotice{
		CaseReference: "taxpayerstat-1",
		Taxpayer:      "taxpayer-1",
		Owner:         "principal-owner",
		Recipient:     "principal-owner",
		EffectiveDate: "2026-06-18",
		Reason:        "closure",
		Actor:         "principal-checker-a",
		Office:        "A",
		RequestID:     "req-1",
		Time:          time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC),
	}
	event, err := AppendDeregistrationNotice(t.Context(), st, notice)
	if err != nil {
		t.Fatalf("append notice: %v", err)
	}
	if event.Type != EventType(ActionDeregistrationNotice) ||
		event.Data.EffectiveDate != "2026-06-18" ||
		event.Data.Recipient != "principal-owner" ||
		event.ID != DeregistrationNoticeEventID("taxpayerstat-1", ActionDeregistrationNotice, "2026-06-18") {
		t.Fatalf("notice event = %+v", event)
	}
	replay, err := AppendDeregistrationNotice(t.Context(), st, notice)
	if err != nil || replay.ID != event.ID {
		t.Fatalf("notice replay = %+v/%v", replay, err)
	}
	certificate := notice
	certificate.Kind = ActionDeregistrationCertificate
	certEvent, err := AppendDeregistrationCertificate(t.Context(), st, certificate)
	if err != nil {
		t.Fatalf("append certificate: %v", err)
	}
	if certEvent.Type != EventType(ActionDeregistrationCertificate) ||
		certEvent.ID == event.ID ||
		certEvent.ID != DeregistrationNoticeEventID("taxpayerstat-1", ActionDeregistrationCertificate, "2026-06-18") {
		t.Fatalf("certificate event = %+v", certEvent)
	}

	var count int64
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM domain_events_outbox WHERE event_type IN ($1, $2)`,
		EventType(ActionDeregistrationNotice), EventType(ActionDeregistrationCertificate),
	).Scan(&count); err != nil {
		t.Fatalf("count deregistration events: %v", err)
	}
	if count != 2 {
		t.Fatalf("deregistration events = %d, want 2", count)
	}
}

func TestAppendDeregistrationNoticeValidation(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	base := DeregistrationNotice{
		CaseReference: "taxpayerstat-1",
		Recipient:     "principal-owner",
		EffectiveDate: "2026-06-18",
		Time:          time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC),
	}
	for _, mutate := range []func(*DeregistrationNotice){
		func(n *DeregistrationNotice) { n.CaseReference = "" },
		func(n *DeregistrationNotice) { n.Recipient = "" },
		func(n *DeregistrationNotice) { n.EffectiveDate = "" },
		func(n *DeregistrationNotice) { n.EffectiveDate = "not-a-day" },
		func(n *DeregistrationNotice) { n.Time = time.Time{} },
	} {
		n := base
		mutate(&n)
		if _, err := AppendDeregistrationNotice(t.Context(), st, n); err == nil {
			t.Fatalf("invalid notice %+v unexpectedly succeeded", n)
		}
	}
}
