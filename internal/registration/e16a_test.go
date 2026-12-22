package registration

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestE16aJuneReplayKeepsOneEntryPerVATRegistration(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	consumer := NewFilingResumptionConsumer(s.store, s.clock)
	first := e3iAppendResumption(t, s.store, "101", "vat", "2026-06-01")
	second := e3iAppendResumption(t, s.store, "102", "vat", "2026-06-01")
	for range 2 {
		for _, event := range []outbox.Event{second, first} {
			if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
				t.Fatalf("receive %s: %v", event.ID, err)
			}
		}
	}
	entries, err := consumer.Entries(t.Context(), "vat")
	if err != nil || len(entries) != 2 {
		t.Fatalf("June VAT entries = %+v, %v, want two", entries, err)
	}
	for i, event := range []outbox.Event{first, second} {
		entry := entries[i]
		if entry.Period != "2026-06" || entry.Registration != event.Data.RegistrationReference || entry.EventID != event.ID {
			t.Fatalf("June entry = %+v, want event %s for %s", entry, event.ID, event.Data.RegistrationReference)
		}
	}
}

func TestE16aJuneIsStaleOnlyForRegistrationResumedInJuly(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	consumer := NewFilingResumptionConsumer(s.store, s.clock)
	july := e3iAppendResumption(t, s.store, "101", "vat", "2026-07-01")
	june := e3iAppendResumption(t, s.store, "102", "vat", "2026-06-01")
	for _, event := range []outbox.Event{july, june} {
		if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
			t.Fatalf("receive %s: %v", event.ID, err)
		}
	}
	stale := e3iAppendResumptionRevision(t, s.store, "101", "vat", "2026-06-01", 2)
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, stale); !errors.Is(err, ErrStaleFilingResumption) {
		t.Fatalf("June for 101 after July = %v, want stale", err)
	}
	entries, err := consumer.Entries(t.Context(), "vat")
	if err != nil || len(entries) != 2 || entries[0].EventID != june.ID || entries[1].EventID != july.ID {
		t.Fatalf("VAT entries = %+v, %v, want June for 102 and July for 101", entries, err)
	}
}
