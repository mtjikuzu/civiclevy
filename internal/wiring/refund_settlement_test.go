package wiring

import (
	"context"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type recordingRefundSettlementRegistry struct {
	snapshot    registration.Snapshot
	snapshotErr error
	confirmErr  error
	actor       auth.Principal
	requestID   string
	path        string
	request     registration.RefundSettlementRequest
	calls       int
}

func (r *recordingRefundSettlementRegistry) RegistrationSnapshotForService(
	context.Context, string, string,
) (registration.Snapshot, error) {
	if r.snapshotErr != nil {
		return registration.Snapshot{}, r.snapshotErr
	}
	return r.snapshot, nil
}

func (r *recordingRefundSettlementRegistry) ConfirmRefundSettlement(
	_ context.Context, actor auth.Principal, requestID, path string,
	req registration.RefundSettlementRequest,
) (registration.DeregistrationRefundRequest, error) {
	r.calls++
	r.actor, r.requestID, r.path, r.request = actor, requestID, path, req
	if r.confirmErr != nil {
		return registration.DeregistrationRefundRequest{}, r.confirmErr
	}
	return registration.DeregistrationRefundRequest{}, nil
}

func TestRefundSettlementConfirmerUsesRegistrationOfficeAndSegment(t *testing.T) {
	t.Parallel()
	registry := &recordingRefundSettlementRegistry{snapshot: registration.Snapshot{
		Office: "A", Segment: "large",
	}}
	confirmer := newRefundSettlementConfirmer(registry)
	if confirmer == nil {
		t.Fatal("confirmer unavailable")
	}
	settlement := paymentsmodule.ClosureRefundSettlement{
		CaseReference: "CASE-1", RegistrationReference: "REG-1", RefundReference: "REF-1",
	}
	if err := confirmer.ConfirmRefundSettlement(t.Context(), settlement); err != nil {
		t.Fatal(err)
	}
	if registry.calls != 1 {
		t.Fatalf("confirmation calls = %d, want 1", registry.calls)
	}
	if registry.path != "REG-1" || registry.request.CaseReference != "CASE-1" ||
		registry.request.RefundReference != "REF-1" || registry.requestID == "" {
		t.Fatalf("confirmation call = %+v", registry)
	}
	actor := registry.actor
	if actor.ID == "" || !actor.HasRole(auth.RoleService) || actor.Office != "A" {
		t.Fatalf("service principal = %+v", actor)
	}
	if len(actor.Offices) != 1 || actor.Offices[0] != "A" {
		t.Fatalf("service principal offices = %v", actor.Offices)
	}
	if len(actor.Segments) != 1 || actor.Segments[0] != "large" {
		t.Fatalf("service principal segments = %v", actor.Segments)
	}
}

func TestRefundSettlementConfirmerPropagatesFailuresAndRequiresRegistry(t *testing.T) {
	t.Parallel()
	if newRefundSettlementConfirmer(nil) != nil || newRefundSettlementConfirmer(&fakeSnapshotService{}) != nil {
		t.Fatal("confirmer built without registry confirmation support")
	}
	registry := &recordingRefundSettlementRegistry{}
	confirmer := newRefundSettlementConfirmer(registry)
	snapshotErr := errors.New("snapshot unavailable")
	registry.snapshotErr = snapshotErr
	if err := confirmer.ConfirmRefundSettlement(t.Context(),
		paymentsmodule.ClosureRefundSettlement{}); !errors.Is(err, snapshotErr) {
		t.Fatalf("snapshot error = %v", err)
	}
	registry.snapshotErr = nil
	confirmErr := errors.New("confirmation refused")
	registry.confirmErr = confirmErr
	if err := confirmer.ConfirmRefundSettlement(t.Context(),
		paymentsmodule.ClosureRefundSettlement{}); !errors.Is(err, confirmErr) {
		t.Fatalf("confirmation error = %v", err)
	}
}
