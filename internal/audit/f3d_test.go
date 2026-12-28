package audit

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestF3dWriteHistoryEmitsFilingStatusFacts(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	actions := []string{
		"taxpayer_status_proposed", "type_status_proposed",
		"taxpayer_status_rejected", "taxpayer_status_withdrawn",
		"type_status_rejected", "type_status_cancelled",
	}
	for _, action := range actions {
		target := "status-f3d-" + action
		record := HistoryRecord{
			Target: target, TargetKind: "taxpayer", TargetRevision: 1,
			Action: action, Actor: domain.PrincipalID("principal-f3d"), Office: "A",
			Outcome: OutcomeSuccess, PreviousState: "active", NextState: "active",
			ChangedFields: []string{}, EffectiveDate: "2026-09-20",
			Channel: ChannelStaff, CorrelationReference: "req-f3d",
			TaxpayerReference: target,
		}
		if err := w.WriteHistory(t.Context(), s, record); err != nil {
			t.Fatalf("WriteHistory(%s): %v", action, err)
		}
		if got := scalarCount(t, s,
			`SELECT count(*) FROM domain_events_outbox WHERE subject = $1`, target); got != 1 {
			t.Fatalf("%s status fact events = %d, want 1", action, got)
		}
	}
	other := HistoryRecord{
		Target: "status-f3d-other", TargetKind: "taxpayer", TargetRevision: 1,
		Action: "note_recorded", Actor: domain.PrincipalID("principal-f3d"), Office: "A",
		Outcome: OutcomeSuccess, PreviousState: "active", NextState: "active",
		ChangedFields: []string{}, EffectiveDate: "2026-09-20",
		Channel: ChannelStaff, CorrelationReference: "req-f3d",
		TaxpayerReference: "status-f3d-other",
	}
	if err := w.WriteHistory(t.Context(), s, other); err != nil {
		t.Fatalf("WriteHistory(other): %v", err)
	}
	if got := scalarCount(t, s,
		`SELECT count(*) FROM domain_events_outbox WHERE subject = $1`, other.Target); got != 0 {
		t.Fatalf("non-status fact events = %d, want 0", got)
	}
}
