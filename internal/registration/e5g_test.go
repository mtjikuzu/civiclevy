package registration

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func TestE5gAcceptanceAppliesVerifiedSouthAddressOnce(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	day := s.svc.clock.Now().UTC().Format(time.DateOnly)
	before, found, err := effectiveProfileFromStore(t.Context(), s.store, app.Party, day, time.Time{})
	if err != nil || !found {
		t.Fatal(err)
	}
	destination := districtAddress(s, 5)
	c, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "open-south", app.Taxpayer.TIN, RelocationRequest{Address: destination, Reason: "move south"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "handover-south", c.Reference); err != nil {
		t.Fatal(err)
	}
	pending, _, err := effectiveProfileFromStore(t.Context(), s.store, app.Party, day, time.Time{})
	if err != nil || !reflect.DeepEqual(before, pending) {
		t.Fatalf("profile changed before acceptance: %v", err)
	}
	for range 2 {
		rec := s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(c.Reference), "", "accept-south")
		assertStatus(t, rec, http.StatusOK)
	}
	after, _, err := effectiveProfileFromStore(t.Context(), s.store, app.Party, day, time.Time{})
	if err != nil || after.Revision != before.Revision+1 {
		t.Fatalf("effective revision = %d, want %d: %v", after.Revision, before.Revision+1, err)
	}
	for i, a := range before.Profile.Addresses {
		if stringValue(a.Use) == addressPhysicalUse {
			before.Profile.Addresses[i] = destination
		}
	}
	if !reflect.DeepEqual(before.Profile, after.Profile) {
		t.Fatal("expected only the physical address to change to the verified destination")
	}
	requests, err := outbound.ListByKind(t.Context(), s.store, outbound.KindCertificateReplacement)
	if err != nil || len(requests) != 1 || requests[0].Taxpayer != app.TaxpayerRef {
		t.Fatalf("replacement count = %d: %v", len(requests), err)
	}
}

func TestE5gSameDistrictRequiresAddressAmendment(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	address := districtAddress(s, 25)
	address.GeoPoint = districtPoint(25, 25)
	_, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "same-district", app.Taxpayer.TIN, RelocationRequest{Address: address, Reason: "local move"})
	var validation *party.ValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 1 || validation.Issues[0].Pointer != addressPointer || !strings.Contains(validation.Issues[0].Detail, "address amendment") {
		t.Fatalf("expected address amendment guidance, got %v", err)
	}
	if transferCaseCount(t, s, app.TaxpayerRef) != 0 || transferReservationCount(t, s, app.TaxpayerRef) != 0 {
		t.Fatal("same-office move opened a case or reserved the taxpayer")
	}
}

func TestE5gAllTransferRequestsRequireReason(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	tin := app.Taxpayer.TIN
	address := districtAddress(s, 5)
	maker := testPrincipal(t, tokenMakerA)
	_, move := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "missing", tin, RelocationRequest{Address: address})
	_, segment := s.svc.ChangeSegment(t.Context(), maker, "blank", tin, SegmentChangeRequest{Segment: "large", Reason: " \t"})
	_, authority := s.svc.RequestAuthorityTransfer(t.Context(), maker, "empty", AuthorityTransferRequest{Tin: tin, ToOffice: "B", ToSegment: "large", Address: address, Reason: " "})
	for name, err := range map[string]error{"move": move, "segment": segment, "authority": authority} {
		var validation *party.ValidationError
		if !errors.As(err, &validation) || len(validation.Issues) != 1 || validation.Issues[0].Pointer != reasonPointer {
			t.Errorf("%s expected reason validation, got %v", name, err)
		}
	}
	if transferCaseCount(t, s, app.TaxpayerRef) != 0 {
		t.Fatal("opened transfer without reason")
	}
}

func TestE5gReturnMoveGetsItsOwnReplacement(t *testing.T) {
	t.Parallel()
	fx, first := e5cFixture(t)
	svc := fx.s.svc
	supervisorB := testPrincipal(t, tokenSupervisorB)
	if _, err := svc.AcceptTransfer(t.Context(), supervisorB, "accept-first", first.Reference); err != nil {
		t.Fatal(err)
	}
	north := districtAddress(fx.s, 25)
	north.GeoPoint = districtPoint(25, 25)
	second, err := svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "return", fx.tin, RelocationRequest{Address: north, Reason: "return north"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.ApproveTransfer(t.Context(), supervisorB, "return-handover", second.Reference); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "accept-return", second.Reference); err != nil {
		t.Fatal(err)
	}
	requests, err := outbound.ListByKind(t.Context(), fx.s.store, outbound.KindCertificateReplacement)
	if err != nil || len(requests) != 2 || requests[0].Transfer != first.Reference || requests[1].Transfer != second.Reference {
		t.Fatalf("expected a replacement for each transfer, got %d: %v", len(requests), err)
	}
}

func TestE5gMissingLegacyDestinationBlocksAcceptance(t *testing.T) {
	t.Parallel()
	fx, c := e5cFixture(t)
	e5aExec(t, fx.s, "UPDATE transfer_case SET destination_address = NULL")
	rec := fx.s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(c.Reference), "", "legacy")
	assertStatus(t, rec, http.StatusConflict)
	if fx.transferState(t) != TransferStateTransferred || transferReservationCount(t, fx.s, fx.taxpayer) != 1 {
		t.Fatal("incomplete relocation was accepted or released")
	}
}

func TestE5gPhysicalAddressPreservesPostal(t *testing.T) {
	t.Parallel()
	postal := postAddress()
	profile := party.Profile{Addresses: []party.Address{postal}}
	setPhysicalAddress(&profile, relocationAddress("HOME"))
	next := relocationAddress("HOME")
	next.FirstLine = transferPtr("10 South Road")
	setPhysicalAddress(&profile, next)
	if !reflect.DeepEqual(profile.Addresses, []party.Address{postal, next}) {
		t.Fatal("postal address changed or duplicate physical address added")
	}
}

func TestE5gProfileWriteFailureRollsBackAcceptance(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"party_profile_version", "profile_effective_interval", "outbound_request"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			fx, c := e5cFixture(t)
			e5cRaiseTrigger(t, fx.s, table, "INSERT", "reject_relocation")
			if _, err := fx.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB), "fail-accept", c.Reference); err == nil {
				t.Fatal("expected acceptance failure")
			}
			if fx.transferState(t) != TransferStateTransferred || transferReservationCount(t, fx.s, fx.taxpayer) != 1 || fx.acceptanceTaskCount(t) != 1 {
				t.Fatal("partial transfer acceptance")
			}
			if scalarInt(t, fx.s.store, `SELECT count(*) FROM party_profile_version WHERE party=$1`, c.Party) != 1 || scalarString(t, fx.s.store, `SELECT office FROM party WHERE reference=$1`, c.Party) != "A" {
				t.Fatal("profile or office changed after failed acceptance")
			}
		})
	}
}
