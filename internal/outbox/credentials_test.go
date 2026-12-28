package outbox

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestProfileReplacementUsesRequestKeyOnce(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	for range 2 {
		if err := AppendProfileReplacement(t.Context(), st, "out-test", "taxpayer-test", outboxTime); err != nil {
			t.Fatal(err)
		}
	}
	events := readStoredEvents(t, st, "certificate:out-test")
	if len(events) != 1 || events[0].eventID != "out-test" || events[0].eventType != EventType(ActionCertificateReplacement) {
		t.Fatalf("events %+v", events)
	}
}
