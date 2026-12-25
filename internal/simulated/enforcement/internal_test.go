package enforcement

import (
	"testing"
)

func TestInternalAppendOutboxRefusesInvalidEvent(t *testing.T) {
	t.Parallel()
	if err := appendOutbox(t.Context(), nil, OutboxEvent{}); err == nil {
		t.Fatal("appendOutbox invalid event = nil, want error")
	}
}
