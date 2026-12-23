package registration

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// E5g's first acceptance behaviour (B accepts and the verified South address
// becomes the profile's physical address at the next revision with one
// replacement certificate) is TestE5TransferJourneyThroughHTTP. The refusal of
// a move that still routes to office A and the reason required on every
// opener are rows of TestE5aRouteRefusalsOpenNoCaseAndLeaveTaxpayerUnlocked.

// TestE5gReturnMoveGetsItsOwnReplacement moves a taxpayer to B and back to A
// through the routes. Each accepted relocation queues its own replacement.
func TestE5gReturnMoveGetsItsOwnReplacement(t *testing.T) {
	t.Parallel()
	fx, first := e5cFixture(t)
	assertStatus(t, e5Accept(t, fx.s, tokenSupervisorB, first.Reference, ""), http.StatusOK)
	north := districtAddress(fx.s, 25)
	north.GeoPoint = districtPoint(25, 25)
	second := e5OpenRelocation(t, fx.s, fx.tin, north)
	requireEqual(t, "return route", second.FromOffice+">"+second.ToOffice, "B>A")
	e5HandOver(t, fx.s, tokenSupervisorB, second.Reference, second.Revision)
	assertStatus(t, e5Accept(t, fx.s, tokenSupervisor, second.Reference, ""), http.StatusOK)
	requests, err := outbound.ListByKind(t.Context(), fx.s.store, outbound.KindCertificateReplacement)
	if err != nil {
		t.Fatalf("list certificate replacements: %v", err)
	}
	requireEqual(t, "replacements", len(requests), 2)
	requireEqual(t, "one per transfer", requests[0].Transfer+","+requests[1].Transfer, first.Reference+","+second.Reference)
	requireEqual(t, "home office after the return", e5HomeOffice(t, fx.s, fx.app), "A")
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

// TestE5gProfileWriteFailureRollsBackAcceptance blocks each write the address
// change needs. The acceptance route answers 500 and nothing moves.
func TestE5gProfileWriteFailureRollsBackAcceptance(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"party_profile_version", "profile_effective_interval", "outbound_request"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			fx, c := e5cFixture(t)
			e5cRaiseTrigger(t, fx.s, table, "INSERT", "reject_relocation")
			assertStatus(t, e5Accept(t, fx.s, tokenSupervisorB, c.Reference, ""), http.StatusInternalServerError)
			if fx.transferState(t) != TransferStateTransferred || transferReservationCount(t, fx.s, fx.taxpayer) != 1 || fx.acceptanceTaskCount(t) != 1 {
				t.Fatal("partial transfer acceptance")
			}
			if scalarInt(t, fx.s.store, `SELECT count(*) FROM party_profile_version WHERE party=$1`, c.Party) != 1 || scalarString(t, fx.s.store, `SELECT office FROM party WHERE reference=$1`, c.Party) != "A" {
				t.Fatal("profile or office changed after failed acceptance")
			}
		})
	}
}
