package disputecontract

import "testing"

func TestDisputeSchemas(t *testing.T) {
	t.Parallel()
	for action, want := range map[string]string{Placed: "DisputeHoldPlaced", Lifted: "DisputeHoldLifted", "assessment": ""} {
		if got := Schema(action); got != want {
			t.Errorf("%s schema = %q, want %q", action, got, want)
		}
	}
}
