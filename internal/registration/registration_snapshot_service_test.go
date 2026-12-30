package registration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestRegistrationSnapshotForServiceReadsAnyRegistrationAndAudits(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	verifiedTurnoverProof(t, s, app.Reference)
	vat := f0oActivateTypes(t, s, app.Taxpayer.TIN, "vat")["vat"]
	if _, err := s.store.Exec(t.Context(), `INSERT INTO customs_party_change
		(taxpayer, version, payload, actor, request_id, instrument, pack_version, received_at, trusted_weight)
		VALUES ($1, 1, '{"aeo_tier":"tier_2"}', 'actor-1', 'request-1', 'instrument-1', $2, $3, -20)`,
		app.Taxpayer.Reference, s.pack.Edition, fixedInstant); err != nil {
		t.Fatalf("seed trusted trader decision: %v", err)
	}

	snap, err := s.svc.RegistrationSnapshotForService(t.Context(), "filing-view-service", vat.Reference)
	if err != nil {
		t.Fatalf("RegistrationSnapshotForService: %v", err)
	}
	if snap.RegistrationReference != vat.Reference || snap.Eligibility != "eligible" ||
		snap.TaxpayerReference != app.TaxpayerRef || snap.TIN != app.Taxpayer.TIN ||
		snap.Office != "A" || snap.OwnerPrincipal != "principal-owner" ||
		snap.PartyReference != app.Party || snap.DatedFacts == nil ||
		snap.TrustedTraderTier != "tier_2" ||
		snap.Type != "vat" || snap.Frequency != "monthly" ||
		snap.State != TypeRegistrationStateActive ||
		snap.EffectiveStart == "" || snap.DetailsVersion < 1 {
		t.Fatalf("service snapshot = %+v facts=%+v", snap, snap.DatedFacts)
	}
	wantRows(t, "service snapshot audit", scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record
		 WHERE action = 'protected_read' AND reason = 'registration_snapshot_v1'
		   AND actor = 'principal-service' AND request_id = 'filing-view-service'
		   AND target = $1`, vat.Reference), 1)

	if _, err := s.svc.RegistrationSnapshotForService(t.Context(), "filing-view-missing", "typereg-unknown"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing registration snapshot error = %v, want not found", err)
	}
}

func TestRegistrationSnapshotPagesRespectCutoffAndCursor(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	verifiedTurnoverProof(t, s, app.Reference)
	vat := f0oActivateTypes(t, s, app.Taxpayer.TIN, "vat")["vat"]
	ctx := t.Context()
	cutoff := s.svc.clock.Now()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.svc.RegistrationSnapshotsForService(cancelled, "page", cutoff, "", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled snapshot read = %v", err)
	}
	if _, err := s.svc.RegistrationSnapshotsForService(ctx, "page", cutoff, "", -1); err == nil {
		t.Fatal("invalid page limit treated as the end of the snapshot")
	}
	page := func(at time.Time, cursor string) []Snapshot {
		t.Helper()
		snaps, err := s.svc.RegistrationSnapshotsForService(ctx, "page", at, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		return snaps
	}
	if early := page(cutoff.Add(-time.Hour), ""); len(early) != 0 {
		t.Fatalf("registration appeared before activation: %+v", early)
	}
	snaps := page(cutoff, "")
	if len(snaps) != 1 || snaps[0].RegistrationReference != vat.Reference || snaps[0].DatedFacts == nil ||
		snaps[0].Revision != vat.Revision || snaps[0].Office != "A" {
		t.Fatalf("snapshot page = %+v, want %s revision %d", snaps, vat.Reference, vat.Revision)
	}
	if more := page(cutoff, vat.Reference); len(more) != 0 {
		t.Fatalf("past final reference: %+v", more)
	}
}
