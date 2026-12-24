package registration

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestRegistrationSnapshotForServiceReadsAnyRegistrationAndAudits(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	verifiedTurnoverProof(t, s, app.Reference)
	vat := f0oActivateTypes(t, s, app.Taxpayer.TIN, "vat")["vat"]

	snap, err := s.svc.RegistrationSnapshotForService(t.Context(), "filing-view-service", vat.Reference)
	if err != nil {
		t.Fatalf("RegistrationSnapshotForService: %v", err)
	}
	if snap.RegistrationReference != vat.Reference || snap.Eligibility != "eligible" ||
		snap.TaxpayerReference != app.TaxpayerRef || snap.TIN != app.Taxpayer.TIN ||
		snap.Office != "A" || snap.OwnerPrincipal != "principal-owner" ||
		snap.PartyReference != app.Party || snap.DatedFacts == nil ||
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
