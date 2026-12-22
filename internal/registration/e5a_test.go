package registration

import (
	"context"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func testPrincipal(t *testing.T, token string) auth.Principal {
	t.Helper()
	r := testResolver()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	p, err := r.Resolve(t.Context(), req)
	if err != nil {
		t.Fatalf("resolve synthetic principal %q: %v", token, err)
	}
	return p
}

func transferPtr(value string) *string { return &value }

func relocationAddress(country string) party.Address {
	return party.Address{
		Use: transferPtr("physical"), FirstLine: transferPtr("9 South Road"),
		Locality: transferPtr("Town"), Region: transferPtr("SOUTH"),
		PostalCode: transferPtr("54321"), Country: transferPtr(country),
	}
}

func transferReservationCount(t *testing.T, s *testServer, taxpayerRef string) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM registration_reservation WHERE taxpayer = $1`, taxpayerRef)
}

func transferCaseCount(t *testing.T, s *testServer, taxpayerRef string) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM transfer_case WHERE taxpayer = $1`, taxpayerRef)
}

func TestE5aVerifiedMoveFromAOpensPendingCaseForBAndKeepsHomeOfficeA(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	if approved.Taxpayer == nil {
		t.Fatalf("approved application has no taxpayer: %+v", approved)
	}
	c, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5a-move",
		approved.Taxpayer.TIN, RelocationRequest{
			Address: relocationAddress("HOME"), Reason: "relocated south",
		})
	if err != nil {
		t.Fatalf("RequestRelocation error = %v", err)
	}
	if c.State != TransferStatePending || c.FromOffice != "A" || c.ToOffice != "B" ||
		c.TriggerSource != TransferTriggerRelocation || c.DestinationRegion != "SOUTH" ||
		!c.DistrictVerified || c.CompanyVerified {
		t.Fatalf("opened transfer case = %+v", c)
	}
	if got := scalarString(t, s.store, `SELECT office FROM party WHERE reference = $1`, approved.Party); got != "A" {
		t.Fatalf("home office after opening transfer = %q, want A", got)
	}
	if got := transferReservationCount(t, s, approved.TaxpayerRef); got != 1 {
		t.Fatalf("reservation rows after verified move = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT holder_id FROM registration_reservation WHERE taxpayer = $1`, approved.TaxpayerRef); got != c.Reference {
		t.Fatalf("reservation holder = %q, want case %q", got, c.Reference)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		c.Reference, ActionTransferCaseOpened); got != 1 {
		t.Fatalf("transfer opened history rows = %d, want 1", got)
	}
}

func TestE5aUnverifiedAddressOpensNoCaseAndLeavesTaxpayerUnlocked(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	_, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5a-unverified",
		approved.Taxpayer.TIN, RelocationRequest{
			Address: relocationAddress("ZZ"), Reason: "move",
		})
	if err == nil {
		t.Fatal("RequestRelocation with unverified country = nil, want error")
	}
	if got := transferCaseCount(t, s, approved.TaxpayerRef); got != 0 {
		t.Fatalf("transfer cases after failed verification = %d, want 0", got)
	}
	if got := transferReservationCount(t, s, approved.TaxpayerRef); got != 0 {
		t.Fatalf("reservations after failed verification = %d, want 0", got)
	}
	if got := scalarString(t, s.store, `SELECT office FROM party WHERE reference = $1`, approved.Party); got != "A" {
		t.Fatalf("home office after failed verification = %q, want A", got)
	}
}

func TestE5aSimulatedCompanyRecordVerificationPassesAndFails(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	// Passing record opens a verified case with both checks recorded.
	c, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5a-company-ok",
		approved.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("RequestRelocation with valid company record error = %v", err)
	}
	if !c.DistrictVerified || !c.CompanyVerified || c.ToOffice != "B" || c.FromOffice != "A" {
		t.Fatalf("company relocation case = %+v", c)
	}
	// A taxpayer with a failing simulated company record opens nothing.
	s2 := newTestServer(t)
	other := e2gApproveCompany(t, s2, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	sim := s2.svc.simulations[company]
	sim.match = func(map[string]string) bool { return false }
	s2.svc.simulations[company] = sim
	_, err = s2.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5a-company-bad",
		other.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err == nil {
		t.Fatal("RequestRelocation with unverified company record = nil, want error")
	}
	if got := transferCaseCount(t, s2, other.TaxpayerRef); got != 0 {
		t.Fatalf("transfer cases after company mismatch = %d, want 0", got)
	}
	if got := transferReservationCount(t, s2, other.TaxpayerRef); got != 0 {
		t.Fatalf("reservations after company mismatch = %d, want 0", got)
	}
}

func TestE5aDuplicateStrategicSectorPromotionOpensOneCaseWithConfiguredOfficeAndSegment(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	designated := firstLargeTaxpayerSector(t, s.pack)
	e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile(designated, "02-28", "2 Printed Road"))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusOK)
	if got := len(e2gRequests(t, s, amendment, "sector_transfer")); got != 1 {
		t.Fatalf("queued sector transfer requests = %d, want 1", got)
	}

	first, err := s.svc.ProcessPromotionRequests(t.Context(), ScheduledServicePrincipal(), "req-e5a-promo-1")
	if err != nil {
		t.Fatalf("first ProcessPromotionRequests error = %v", err)
	}
	if len(first.Opened) != 1 {
		t.Fatalf("first promotion delivery opened %d cases, want 1", len(first.Opened))
	}
	second, err := s.svc.ProcessPromotionRequests(t.Context(), ScheduledServicePrincipal(), "req-e5a-promo-2")
	if err != nil {
		t.Fatalf("second ProcessPromotionRequests error = %v", err)
	}
	if len(second.Opened) != 0 || second.Skipped != 1 {
		t.Fatalf("duplicate promotion delivery = %+v, want no new case and 1 skipped", second)
	}
	cases, err := s.svc.ListAllTransferCases(t.Context())
	if err != nil {
		t.Fatalf("ListAllTransferCases error = %v", err)
	}
	if len(cases) != 1 {
		t.Fatalf("transfer cases after duplicate promotion deliveries = %+v, want exactly 1", cases)
	}
	c := cases[0]
	if c.ToOffice != s.pack.LargeTaxpayerOfficeCode() || c.ToOffice != "B" ||
		c.ToSegment != s.pack.LargeTaxpayerSegmentCode() || c.ToSegment != countrypack.ServiceGroupLarge ||
		c.FromOffice != "A" || c.TriggerSource != TransferTriggerStrategicSectorPromotion ||
		c.State != TransferStatePending {
		t.Fatalf("promotion case = %+v, want configured office B and segment large", c)
	}
	// Current home office stays A even though the target large office is B.
	var homeOffice string
	if err := s.store.QueryRow(t.Context(),
		`SELECT office FROM party WHERE reference = $1`, c.Party).Scan(&homeOffice); err != nil {
		t.Fatalf("load home office: %v", err)
	}
	if homeOffice != "A" {
		t.Fatalf("home office after promotion = %q, want A", homeOffice)
	}
	if got := transferReservationCount(t, s, c.Taxpayer); got != 1 {
		t.Fatalf("reservation rows after promotion = %d, want 1", got)
	}
}

func TestE5aOfficerSegmentChangeIsAcceptedAndRecorded(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	c, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerA), "req-e5a-segment",
		approved.Taxpayer.TIN, SegmentChangeRequest{Segment: "large", Reason: "officer review"})
	if err != nil {
		t.Fatalf("ChangeSegment error = %v", err)
	}
	if c.TriggerSource != TransferTriggerOfficerSegmentChange || c.ToSegment != "large" ||
		c.ToOffice != "B" || c.FromOffice != "A" || c.State != TransferStatePending ||
		c.FromSegment == "" {
		t.Fatalf("officer segment change case = %+v", c)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		c.Reference, ActionTransferSegmentChanged); got != 1 {
		t.Fatalf("segment change history rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT office FROM party WHERE reference = $1`, approved.Party); got != "A" {
		t.Fatalf("home office after segment change = %q, want A", got)
	}
	if got := transferReservationCount(t, s, approved.TaxpayerRef); got != 1 {
		t.Fatalf("reservation rows after segment change = %d, want 1", got)
	}
	// Same segment again conflicts and leaves the original case and lock intact.
	_, err = s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerA), "req-e5a-segment-again",
		approved.Taxpayer.TIN, SegmentChangeRequest{Segment: "large", Reason: "review"})
	if err == nil {
		t.Fatal("unchanged segment change = nil, want conflict")
	}
	if cases, listErr := s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOwner),
		approved.Taxpayer.TIN); listErr != nil {
		t.Fatalf("ListTransferCases error = %v", listErr)
	} else if listErr == nil && (len(cases.Cases) != 1 || cases.HomeOffice != "A" ||
		cases.ReservationHolder != c.Reference) {
		t.Fatalf("transfer case view = %+v", cases)
	}
}

func TestE5aRoutedToCurrentOfficeForReviewWithoutChangingHomeOffice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	c, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5a-review",
		approved.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("RequestRelocation error = %v", err)
	}
	var partyOffice string
	if err := s.store.QueryRow(t.Context(),
		`SELECT office FROM party WHERE reference = $1`, approved.Party).Scan(&partyOffice); err != nil {
		t.Fatalf("load party office: %v", err)
	}
	if partyOffice != "A" || c.FromOffice != "A" {
		t.Fatalf("home office/review office = %q/%q, want A/A", partyOffice, c.FromOffice)
	}
	if c.ToOffice != "B" || c.State != TransferStatePending {
		t.Fatalf("proposed destination/state = %q/%q, want B/pending", c.ToOffice, c.State)
	}
	// The case and its reservation are attached to office A's review, not B.
	if got := scalarString(t, s.store,
		`SELECT office FROM history_record WHERE target = $1 AND action = $2`,
		c.Reference, ActionTransferCaseOpened); got != "A" {
		t.Fatalf("case review office in history = %q, want A", got)
	}
}
