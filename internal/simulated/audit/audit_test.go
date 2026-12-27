package audit

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/disputecontract"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestAuditMessageContract(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(t.Context(), storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	if NewHandler(st, clock.NewFixedClock(time.Unix(1, 0)), "example", 2, ModeSimulated) == nil {
		t.Fatal("missing Audit route")
	}
	for _, tc := range []struct {
		raw    string
		issues int
		bad    bool
	}{
		{`{"schema_id":"DisputeHoldPlaced"}`, 0, true},
		{`{"message":"unknown"}`, 1, false},
		{`{"message":"dispute_hold_placed","amount":"1.001"}`, 4, false},
	} {
		_, issues, err := buildMessage([]byte(tc.raw), "example", 2)
		if (err != nil) != tc.bad || len(issues) != tc.issues {
			t.Fatalf("input %s: %v, %v", tc.raw, issues, err)
		}
	}
	raw := []byte(`{"message":"dispute_hold_lifted","hold_reference":"H2","liability_reference":"L2","amount":"2.5","effective_at":"2026-01-02T00:00:00Z"}`)
	msg, issues, err := buildMessage(raw, "example", 3)
	if err != nil || len(issues) > 0 || msg.EventType != disputecontract.TypePrefix+disputecontract.Lifted {
		t.Fatalf("lift: %+v, %v, %v", msg, issues, err)
	}
	p := msg.Payload.(disputecontract.Payload)
	if p.SchemaID != "DisputeHoldLifted" || p.SchemaVersion != 1 || p.Amount != "2.500" || msg.Subject != p.LiabilityReference {
		t.Fatalf("lift payload: %+v", p)
	}
}
