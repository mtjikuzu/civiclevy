package registration

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestF4bMandateSnapshotForServiceReadsScope(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	mc := useMutableClock(t, s)
	client := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	rep := e8bApproveAs(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper"))
	agent := e8bRegisterAgent(t, s, tokenOther, rep.Taxpayer.TIN, "PR-000001")
	tin := client.Taxpayer.TIN
	mc.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	offerRec := s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(tin),
		mustJSON(t, map[string]any{
			"representative": agent.Reference,
			"actions":        []string{"file_vat_return", "read_obligations"},
			"tax_types":      []string{"vat"},
			"valid_from":     "2026-05-01",
			"valid_until":    "2027-05-01",
		}), "")
	assertStatus(t, offerRec, http.StatusOK)
	accepted := decodeMandate(t, offerRec.Body.Bytes())
	mc.Set(time.Date(2026, 5, 3, 10, 0, 0, 0, time.UTC))
	assertStatus(t, s.request(t, tokenOther, http.MethodPost,
		e8bMandatePath(tin)+"/"+accepted.Reference+"/accept", `{}`, ""), http.StatusOK)

	snap, err := s.svc.MandateSnapshotForService(t.Context(), "filing-mandate", accepted.Reference)
	if err != nil {
		t.Fatalf("MandateSnapshotForService: %v", err)
	}
	if snap.MandateReference != accepted.Reference ||
		snap.ClientReference != accepted.Client ||
		snap.RepresentativeReference != accepted.Representative ||
		snap.RepresentativePrincipal != f4aRepresentativePrincipal ||
		snap.ValidFrom != "2026-05-01" || snap.ValidUntil != "2027-05-01" ||
		snap.State != MandateStateAccepted || snap.Revision < 2 ||
		!slices.Equal(snap.Actions, []string{"file_vat_return", "read_obligations"}) ||
		!slices.Equal(snap.TaxTypes, []string{"vat"}) {
		t.Fatalf("mandate snapshot = %+v", snap)
	}

	all, err := s.svc.MandateSnapshotsForService(t.Context(), "filing-mandates")
	if err != nil {
		t.Fatalf("MandateSnapshotsForService: %v", err)
	}
	found := false
	for _, row := range all {
		if row.MandateReference == accepted.Reference {
			found = true
			if row.RepresentativePrincipal != f4aRepresentativePrincipal {
				t.Fatalf("listed mandate snapshot = %+v", row)
			}
		}
	}
	if !found {
		t.Fatalf("mandate %s missing from snapshots %+v", accepted.Reference, all)
	}

	if _, err := s.svc.MandateSnapshotForService(t.Context(), "missing", "mandate-unknown"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing mandate snapshot error = %v, want not found", err)
	}
	if _, err := s.svc.MandateSnapshotForService(t.Context(), "missing", ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("empty mandate snapshot error = %v, want not found", err)
	}
	var nilSvc *Service
	if _, err := nilSvc.MandateSnapshotForService(t.Context(), "missing", "ref"); err == nil {
		t.Fatal("nil service mandate snapshot succeeded")
	}
	if _, err := nilSvc.MandateSnapshotsForService(t.Context(), "missing"); err == nil {
		t.Fatal("nil service mandate snapshots succeeded")
	}
}
