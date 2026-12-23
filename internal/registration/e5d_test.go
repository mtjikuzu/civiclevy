package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

// The E5d acceptance rows (a headquarters move inside district B shown to A's
// supervisor, a point outside B with no confirming register entry opening
// nothing, register confirmation matching polygon confirmation, and verified
// authority promotions and demotions) run through the routes in
// TestE5aRoutesOpenOnePendingCaseInTheCurrentOffice and
// TestE5aRouteRefusalsOpenNoCaseAndLeaveTaxpayerUnlocked. This file covers the
// losing supervisor's queue route itself.

func districtPoint(lat, lon float64) *party.GeoPoint {
	return &party.GeoPoint{Latitude: lat, Longitude: lon}
}

func districtAddress(_ *testServer, lat float64) party.Address {
	address := relocationAddress("HOME")
	address.GeoPoint = districtPoint(lat, 5)
	region := "SOUTH"
	if lat >= 20 {
		region = "NORTH"
	}
	address.Region = &region
	return address
}

func postAddress() party.Address {
	address := relocationAddress("HOME")
	use := "postal"
	address.Use = &use
	return address
}

func e5dQueueReads(t *testing.T, s *testServer, actor, outcome string) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE actor = $1 AND target_kind = $2 AND outcome = $3`,
		actor, refusalTargetSupervisor, outcome)
}

// TestE5dSupervisorQueueRouteAccessAndAudit checks who may read the losing
// supervisor's queue. A's supervisor reads one verified request to B and the
// read is audited; B's supervisor reads an empty queue; every other role is
// refused with 403 and the refusal is audited.
func TestE5dSupervisorQueueRouteAccessAndAudit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	rec := s.request(t, tokenOwner, http.MethodPost, e5RelocationPath(app.Taxpayer.TIN),
		mustJSON(t, RelocationRequest{Address: districtAddress(s, 5), Reason: "move"}), "")
	assertStatus(t, rec, http.StatusOK)
	c := decodeTransferCase(t, rec)

	readers := []struct {
		token, actor string
		cases        int
	}{
		{tokenSupervisor, string(testPrincipal(t, tokenSupervisor).ID), 1},
		{tokenSupervisorB, string(testPrincipal(t, tokenSupervisorB).ID), 0},
	}
	for _, reader := range readers {
		queue := e5SupervisorQueue(t, s, reader.token)
		requireEqual(t, reader.token+" queue length", len(queue), reader.cases)
		if reader.cases == 1 {
			requireEqual(t, "queued case", queue[0].Reference, c.Reference)
			requireTrue(t, "queued case is verified to B", queue[0].DistrictVerified && queue[0].ToOffice == "B")
		}
		requireEqual(t, reader.token+" audited reads", e5dQueueReads(t, s, reader.actor, "success"), int64(1))
	}

	for _, token := range []string{tokenOwner, tokenMakerA, tokenCheckerA, tokenAuditorA} {
		actor := string(testPrincipal(t, token).ID)
		assertStatus(t, s.request(t, token, http.MethodGet, e5SupervisorQueuePath, "", ""), http.StatusForbidden)
		requireEqual(t, token+" audited refusals", e5dQueueReads(t, s, actor, "denied"), int64(1))
		requireEqual(t, token+" audited reads", e5dQueueReads(t, s, actor, "success"), int64(0))
	}
	assertStatus(t, s.request(t, "", http.MethodGet, e5SupervisorQueuePath, "", ""), http.StatusUnauthorized)
}

// TestE5dSupervisorQueueRouteFailsClosed checks that the queue returns no data
// when its read audit or its case table is unavailable.
func TestE5dSupervisorQueueRouteFailsClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fault func(*testing.T, *testServer)
	}{
		{"read audit cannot be written", func(t *testing.T, s *testServer) {
			t.Helper()
			e5aBlockInsert(t, s, "history_record", "block_queue_audit")
		}},
		{"case table unavailable", func(t *testing.T, s *testServer) {
			t.Helper()
			e5aExec(t, s, `ALTER TABLE transfer_case RENAME TO transfer_case_gone`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			tc.fault(t, s)
			rec := s.request(t, tokenSupervisor, http.MethodGet, e5SupervisorQueuePath, "", "")
			assertStatus(t, rec, http.StatusInternalServerError)
		})
	}
}
