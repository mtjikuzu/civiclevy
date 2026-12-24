package registration

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func TestE14pDay15CancellationEvidenceSurvivesRestart(t *testing.T) {
	t.Parallel()
	sim := newFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	app, vat := e3aActiveVAT(t, s, "000000502", "Omar", "Oak")
	today := fixedInstant.Format("2006-01-02")
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-11", "2026-11-01", "2026-11-30", today))
	req := e3aProposeSuspension(t, s, app.Taxpayer.TIN, vat.Reference, today)
	at := fixedInstant.AddDate(0, 0, 15)
	clk.Set(at)
	result, err := s.svc.RunScheduledDaily(t.Context(), "day15")
	if err != nil || result.SuspensionCancellations != 1 {
		t.Fatalf("daily result = %+v, %v", result, err)
	}
	restarted := NewService(s.store, s.pack, s.dupSvc, testAllocator{svc: s.tinSvc}, audit.NewWriter(clk), clk,
		WithFilingSimulation(sim), WithSuspensionFilingPort(newSuspensionFilingAdapter()))
	if _, err := restarted.RunScheduledDaily(t.Context(), "replay"); err != nil {
		t.Fatal(err)
	}
	entries, err := audit.ReadMutationAudit(t.Context(), restarted.store, req.Reference)
	if err != nil || len(entries) != 2 {
		t.Fatalf("request evidence = %+v, %v", entries, err)
	}
	e := entries[1]
	if e.Origin != "daily_scheduler" || e.PreviousState != TypeStatusRequestPending || e.NextState != TypeStatusRequestCancelled || e.Action != ActionTypeStatusCancelled {
		t.Fatalf("decision = %+v", e)
	}
	if e.Actor != string(ScheduledServicePrincipal().ID) || e.Role != string(auth.RoleService) || e.Channel != audit.ChannelService || e.CorrelationReference != "day15" || !e.RecordedAt.Equal(at) || e.Reason != suspensionCancellationReason {
		t.Fatalf("cancellation = %+v", e)
	}
}

func TestE14pMandateRelationshipEvidence(t *testing.T) {
	t.Parallel()
	f := delegatedClient(t, "read_profile")
	entries, err := audit.ReadMutationAudit(t.Context(), f.store, f.mandate.Reference)
	if err != nil || len(entries) != 2 {
		t.Fatalf("mandate evidence = %+v, %v", entries, err)
	}
	offered, accepted := entries[0], entries[1]
	if accepted.PreviousVersionReference != offered.VersionReference || accepted.TargetRevision != f.mandate.Revision {
		t.Fatal(accepted)
	}
	if offered.NextState != MandateStateOffered || accepted.PreviousState != offered.NextState || accepted.NextState != MandateStateAccepted || accepted.Reason == "" || accepted.Actor == offered.Actor || accepted.Role == "" || accepted.IPAddress == "" {
		t.Fatal(entries)
	}
}
