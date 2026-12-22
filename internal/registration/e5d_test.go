package registration

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func districtPoint(lat, lon float64) *party.GeoPoint {
	return &party.GeoPoint{Latitude: lat, Longitude: lon}
}

func districtAddress(c *testServer, lat float64) party.Address {
	address := relocationAddress("HOME")
	address.GeoPoint = districtPoint(lat, 5)
	region := "SOUTH"
	if lat >= 20 {
		region = "NORTH"
	}
	address.Region = &region
	_ = c
	return address
}

func districtCases(t *testing.T, s *testServer, token string) []TransferCase {
	t.Helper()
	cases, err := s.svc.SupervisorTransferQueue(t.Context(), testPrincipal(t, token), "req-supervisor-queue")
	if err != nil {
		t.Fatalf("SupervisorTransferQueue: %v", err)
	}
	return cases
}

// TestE5dGwtCase1HeadquartersMoveInsideDistrictBShowsOneVerifiedRequestToLosingSupervisor
// Given a headquarters moving from district A to a point inside district B,
// when the owner requests a transfer, then A's supervisor sees exactly one
// verified request targeting district B and B's supervisor does not own it.
func TestE5dGwtCase1HeadquartersMoveInsideDistrictBShowsOneVerifiedRequestToLosingSupervisor(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	c, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5d-inside",
		app.Taxpayer.TIN, RelocationRequest{Address: districtAddress(s, 5), Reason: "move"})
	if err != nil {
		t.Fatalf("RequestRelocation inside district B: %v", err)
	}
	if !c.DistrictVerified || c.ToOffice != "B" || c.FromOffice != "A" {
		t.Fatalf("relocation case = %+v, want verified A -> B", c)
	}
	view := districtCases(t, s, tokenSupervisor)
	if len(view) != 1 {
		t.Fatalf("losing supervisor view has %d requests, want 1", len(view))
	}
	if !view[0].DistrictVerified || view[0].ToOffice != "B" {
		t.Fatalf("losing supervisor request = %+v, want verified targeting B", view[0])
	}
	supervisorB := e5bSupervisorB
	bCases, err := s.svc.SupervisorTransferQueue(t.Context(), supervisorB, "req-supervisor-b-queue")
	if err != nil {
		t.Fatalf("SupervisorTransferQueue for B: %v", err)
	}
	if len(bCases) != 0 {
		t.Fatalf("receiving supervisor B sees %+v, want none", bCases)
	}
}

// TestE5dGwtCase2PointOutsideBWithoutRegisterConfirmationRejectsSubmission
// Given a point outside district B with no confirming business register entry,
// when that destination is submitted for district B, then submission is
// rejected with a validation error and no case or state change exists.
func TestE5dGwtCase2PointOutsideBWithoutRegisterConfirmationRejectsSubmission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	inside := districtAddress(s, 5)
	// Keep the address routed to B by region but move its point outside B.
	outside := relocationAddress("HOME")
	outside.GeoPoint = districtPoint(50, 50)

	_, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5d-outside",
		app.Taxpayer.TIN, RelocationRequest{Address: outside, Reason: "move"})
	if err == nil {
		t.Fatal("relocation outside district polygon without register confirmation = nil, want validation error")
	}
	var validation *party.ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("error = %v, want party.ValidationError", err)
	}
	if got := transferCaseCount(t, s, app.TaxpayerRef); got != 0 {
		t.Fatalf("transfer cases after failed verification = %d, want 0", got)
	}
	if got := transferReservationCount(t, s, app.TaxpayerRef); got != 0 {
		t.Fatalf("reservations after failed verification = %d, want 0", got)
	}
	if got := scalarString(t, s.store, `SELECT office FROM party WHERE reference = $1`, app.Party); got != "A" {
		t.Fatalf("authority district after failed submission = %q, want A", got)
	}
	_ = inside

	// An organisation without a confirming register entry is rejected too.
	org := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	s.svc.simulations[company] = simulation{match: func(map[string]string) bool { return false }}
	_, err = s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5d-org-outside",
		org.Taxpayer.TIN, RelocationRequest{Address: outside, Reason: "move"})
	if err == nil || !errors.As(err, &validation) {
		t.Fatalf("organisation outside polygon without register = %v, want validation error", err)
	}
	if got := transferCaseCount(t, s, org.TaxpayerRef); got != 0 {
		t.Fatalf("organisation cases after failed verification = %d, want 0", got)
	}
}

// TestE5dCase3PointOutsidePolygonWithRegisterEntryMatchesPolygonVerifiedState
// A point outside the polygon with a confirming register entry is accepted and
// produces the same verified state as the polygon-confirmed path.
func TestE5dCase3PointOutsidePolygonWithRegisterEntryMatchesPolygonVerifiedState(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	org := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	outside := relocationAddress("HOME")
	outside.GeoPoint = districtPoint(50, 50)
	registerConfirmed, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner),
		"req-e5d-register", org.Taxpayer.TIN, RelocationRequest{Address: outside, Reason: "move"})
	if err != nil {
		t.Fatalf("register-confirmed relocation outside polygon: %v", err)
	}
	if !registerConfirmed.DistrictVerified || !registerConfirmed.CompanyVerified || registerConfirmed.ToOffice != "B" {
		t.Fatalf("register-confirmed case = %+v", registerConfirmed)
	}

	s2 := newTestServer(t)
	org2 := e2gApproveCompany(t, s2, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	polygonConfirmed, err := s2.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner),
		"req-e5d-polygon", org2.Taxpayer.TIN, RelocationRequest{Address: districtAddress(s2, 5), Reason: "move"})
	if err != nil {
		t.Fatalf("polygon-confirmed relocation: %v", err)
	}
	if !polygonConfirmed.DistrictVerified || !polygonConfirmed.CompanyVerified || polygonConfirmed.ToOffice != "B" {
		t.Fatalf("polygon-confirmed case = %+v", polygonConfirmed)
	}
	if registerConfirmed.DistrictVerified != polygonConfirmed.DistrictVerified ||
		registerConfirmed.ToOffice != polygonConfirmed.ToOffice ||
		registerConfirmed.State != polygonConfirmed.State {
		t.Fatalf("register state %+v differs from polygon state %+v", registerConfirmed, polygonConfirmed)
	}
}

// TestE5dAuthorityPromotionAndDemotionToVerifiedDestination
func TestE5dAuthorityPromotionAndDemotionToVerifiedDestination(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		promote bool
		trigger string
	}{
		{"promotion", true, TransferTriggerStrategicSectorPromotion},
		{"demotion", false, TransferTriggerStrategicSectorDemotion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			app := approveIndividual(t, s)
			c, err := s.svc.RequestAuthorityTransfer(t.Context(), testPrincipal(t, tokenMakerA),
				"req-e5d-authority-"+tc.name, AuthorityTransferRequest{
					Tin: app.Taxpayer.TIN, ToOffice: "B", ToSegment: "large",
					Promote: tc.promote, Address: districtAddress(s, 5), Reason: "authority decision",
				})
			if err != nil {
				t.Fatalf("RequestAuthorityTransfer %s: %v", tc.name, err)
			}
			if c.TriggerSource != tc.trigger || c.ToOffice != "B" || c.FromOffice != "A" || !c.DistrictVerified {
				t.Fatalf("authority %s case = %+v", tc.name, c)
			}
			view := districtCases(t, s, tokenSupervisor)
			if len(view) != 1 || view[0].Reference != c.Reference {
				t.Fatalf("losing supervisor sees %+v, want case %s", view, c.Reference)
			}
		})
	}
}

// TestE5dAuthorityTransferToUnverifiedDestinationRejected
func TestE5dAuthorityTransferToUnverifiedDestinationRejected(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		promote bool
	}{
		{"promotion", true},
		{"demotion", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			app := approveIndividual(t, s)
			outside := relocationAddress("HOME")
			outside.GeoPoint = districtPoint(50, 50)
			_, err := s.svc.RequestAuthorityTransfer(t.Context(), testPrincipal(t, tokenMakerA),
				"req-e5d-authority-bad-"+tc.name, AuthorityTransferRequest{
					Tin: app.Taxpayer.TIN, ToOffice: "B", ToSegment: "large",
					Promote: tc.promote, Address: outside, Reason: "review",
				})
			var validation *party.ValidationError
			if err == nil || !errors.As(err, &validation) {
				t.Fatalf("unverified authority %s = %v, want validation error", tc.name, err)
			}
			if got := transferCaseCount(t, s, app.TaxpayerRef); got != 0 {
				t.Fatalf("cases after rejected authority %s = %d, want 0", tc.name, got)
			}
			if got := scalarString(t, s.store, `SELECT office FROM party WHERE reference = $1`, app.Party); got != "A" {
				t.Fatalf("authority office after rejected %s = %q, want A", tc.name, got)
			}
		})
	}
}

// TestE5dBoundaryEdgeAndUnknownDistrictValidation covers the E5a edge semantics
// and the error path for a district polygon check on an unknown district.
func TestE5dBoundaryEdgeAndUnknownDistrictValidation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	// A point on the polygon edge belongs to district B per the E5a API.
	edge := districtAddress(s, 0)
	c, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5d-edge",
		app.Taxpayer.TIN, RelocationRequest{Address: edge, Reason: "move"})
	if err != nil {
		t.Fatalf("edge relocation error = %v", err)
	}
	if c.ToOffice != "B" || !c.DistrictVerified {
		t.Fatalf("edge relocation case = %+v, want verified B", c)
	}

	// An address routed to an unknown district fails as a validation error, not a panic.
	s2 := newTestServer(t)
	app2 := approveIndividual(t, s2)
	badPack := *s2.pack
	badPack.Routing.HomeSouth = "Z"
	sBad := newTestServerWithPack(t, &badPack)
	appBad := approveIndividual(t, sBad)
	_, err = sBad.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5d-unknown-district",
		appBad.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	var validation *party.ValidationError
	if err == nil || !errors.As(err, &validation) {
		t.Fatalf("unknown district relocation = %v, want validation error", err)
	}
	_ = app2

	// Invalid district authority request errors are surfaced cleanly.
	for _, req := range []AuthorityTransferRequest{
		{Tin: app.Taxpayer.TIN, ToOffice: "B", ToSegment: "", Address: districtAddress(s, 5)},
		{Tin: app.Taxpayer.TIN, ToOffice: "Z", ToSegment: "large", Address: districtAddress(s, 5)},
		{Tin: app.Taxpayer.TIN, ToOffice: "B", ToSegment: "large", Reason: strings.Repeat("x", transferReasonMaxLength+1)},
	} {
		if _, err := s.svc.RequestAuthorityTransfer(t.Context(), testPrincipal(t, tokenMakerA),
			"req-e5d-authority-validation", req); err == nil {
			t.Fatalf("invalid authority request %+v = nil, want validation error", req)
		}
	}
	var authority *party.ValidationError
	if _, err := s.svc.RequestAuthorityTransfer(t.Context(), testPrincipal(t, tokenMakerA),
		"req-e5d-authority-postal", AuthorityTransferRequest{
			Tin: app.Taxpayer.TIN, ToOffice: "B", ToSegment: "large",
			Address: postAddress(), Reason: "review",
		}); !errors.As(err, &authority) {
		t.Fatalf("postal authority address = %v, want validation error", err)
	}
	if _, err := s.svc.RequestAuthorityTransfer(t.Context(), testPrincipal(t, tokenOwner),
		"req-e5d-authority-owner", AuthorityTransferRequest{
			Tin: app.Taxpayer.TIN, ToOffice: "B", ToSegment: "large",
			Address: districtAddress(s, 5),
		}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("owner authority transfer = %v, want forbidden", err)
	}
}

func postAddress() party.Address {
	address := relocationAddress("HOME")
	use := "postal"
	address.Use = &use
	return address
}

// TestE5dSupervisorQueueAuthorizationAndErrors covers the queue visibility
// mechanism's authorization and storage error paths.
func TestE5dSupervisorQueueAuthorizationAndErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	if _, err := s.svc.SupervisorTransferQueue(t.Context(), testPrincipal(t, tokenMakerA),
		"req-e5d-queue-maker"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("maker supervisor queue = %v, want forbidden", err)
	}
	if _, err := s.svc.SupervisorTransferQueue(t.Context(), testPrincipal(t, tokenCheckerA),
		"req-e5d-queue-checker"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("checker supervisor queue = %v, want forbidden", err)
	}
	e5aBlockInsert(t, s, "history_record", "block_queue_audit")
	if _, err := s.svc.SupervisorTransferQueue(t.Context(), testPrincipal(t, tokenSupervisor),
		"req-e5d-queue-audit"); err == nil {
		t.Fatal("supervisor queue with blocked audit = nil, want error")
	}

	s2 := newTestServer(t)
	e5aExec(t, s2, `ALTER TABLE transfer_case RENAME TO transfer_case_gone`)
	if _, err := s2.svc.SupervisorTransferQueue(t.Context(), testPrincipal(t, tokenSupervisor),
		"req-e5d-queue-table"); err == nil {
		t.Fatal("supervisor queue with missing table = nil, want error")
	}
}
