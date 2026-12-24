package filing

import "testing"

func TestF3bLifecyclePayloadSchemas(t *testing.T) {
	t.Parallel()
	if got := (ObligationCancelledPayload{}).Schema(); got.SchemaID != "ObligationCancelled" || got.SchemaVersion != 1 {
		t.Fatalf("cancelled schema = %+v", got)
	}
	if got := (ObligationRestoredPayload{}).Schema(); got.SchemaID != "ObligationRestored" || got.SchemaVersion != 1 {
		t.Fatalf("restored schema = %+v", got)
	}
}
