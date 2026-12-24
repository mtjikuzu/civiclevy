package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestF3kAssignmentEventsCarryEffectiveDayAndAssignment(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)

	assertF3kOutboxEvent(t, s, outbox.EventType(ActionSegmentationRecorded), app.Party,
		map[string]string{
			"taxpayer_reference": app.TaxpayerRef,
			"effective_date":     fixedInstant.Format("2006-01-02"),
		})
	if got := scalarString(t, s.store,
		`SELECT COALESCE(data->>'segment', '') FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'target' = $2`, outbox.EventType(ActionSegmentationRecorded), app.Party); got == "" {
		t.Fatal("segmentation_recorded event carries no segment")
	}

	rec := s.request(t, tokenMakerA, http.MethodPost, e5SegmentPath(app.Taxpayer.TIN),
		mustJSON(t, SegmentChangeRequest{Segment: countrypack.SizeLarge, Reason: "officer review"}), "")
	assertStatus(t, rec, http.StatusOK)
	c := decodeTransferCase(t, rec)
	assertF3kOutboxEvent(t, s, outbox.EventType(ActionTransferSegmentChanged), c.Reference,
		map[string]string{
			"taxpayer_reference": app.TaxpayerRef,
			"effective_date":     fixedInstant.Format("2006-01-02"),
			"segment":            c.FromSegment,
		})

	e5HandOver(t, s, tokenSupervisor, c.Reference, c.Revision)
	assertStatus(t, e5Accept(t, s, "large-supervisor-b", c.Reference, "f3k-accept"), http.StatusOK)

	assertF3kOutboxEvent(t, s, outbox.EventType(ActionTransferAccepted), c.Reference,
		map[string]string{
			"taxpayer_reference": app.TaxpayerRef,
			"effective_date":     fixedInstant.Format("2006-01-02"),
			"office":             "B",
			"segment":            countrypack.SizeLarge,
		})
	assertF3kOutboxEvent(t, s, outbox.EventType(ActionOfficeAssigned), app.Party,
		map[string]string{
			"taxpayer_reference": app.TaxpayerRef,
			"effective_date":     fixedInstant.Format("2006-01-02"),
			"office":             "B",
			"segment":            countrypack.SizeLarge,
		})
}

func assertF3kOutboxEvent(t *testing.T, s *testServer, eventType, subject string, want map[string]string) {
	t.Helper()
	data := scalarString(t, s.store,
		`SELECT data::text FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'target' = $2
		 ORDER BY id DESC LIMIT 1`, eventType, subject)
	if data == "" {
		t.Fatalf("outbox event %s for %s not found", eventType, subject)
	}
	for field, value := range want {
		if got := scalarString(t, s.store,
			`SELECT COALESCE(data->>$3, '') FROM domain_events_outbox
			 WHERE event_type = $1 AND data->>'target' = $2
			 ORDER BY id DESC LIMIT 1`, eventType, subject, field); got != value {
			t.Fatalf("outbox event %s %s = %q, want %q (data=%s)", eventType, field, got, value, data)
		}
	}
}
