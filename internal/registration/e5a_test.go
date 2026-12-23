package registration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// E5a and E5d evidence runs through the routes production mounts: owner and
// officer requests on /api/v1/taxpayers/{tin}/transfers/..., the losing
// supervisor's queue on /api/v1/transfers/supervisor-queue and the daily run
// on /api/v1/due-work, with real synthetic principals and PostgreSQL.

const e5SupervisorQueuePath = "/api/v1/transfers/supervisor-queue"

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

func e5RelocationPath(tin string) string { return "/api/v1/taxpayers/" + tin + "/transfers/relocation" }
func e5AuthorityPath(tin string) string  { return "/api/v1/taxpayers/" + tin + "/transfers/authority" }
func e5SegmentPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/transfers/segment-change"
}
func e5TransfersPath(tin string) string { return "/api/v1/taxpayers/" + tin + "/transfers" }

func decodeTransferCase(t *testing.T, rec *httptest.ResponseRecorder) TransferCase {
	t.Helper()
	var c TransferCase
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		t.Fatalf("decode transfer case %q: %v", rec.Body.String(), err)
	}
	return c
}

func e5TransferView(t *testing.T, s *testServer, token, tin string) TransferCaseView {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, e5TransfersPath(tin), "", "")
	assertStatus(t, rec, http.StatusOK)
	var view TransferCaseView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode transfer view %q: %v", rec.Body.String(), err)
	}
	return view
}

func e5SupervisorQueue(t *testing.T, s *testServer, token string) []TransferCase {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, e5SupervisorQueuePath, "", "")
	assertStatus(t, rec, http.StatusOK)
	var cases []TransferCase
	if err := json.Unmarshal(rec.Body.Bytes(), &cases); err != nil {
		t.Fatalf("decode supervisor queue %q: %v", rec.Body.String(), err)
	}
	return cases
}

func e5TransferRefusals(t *testing.T, s *testServer) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND purpose = $1`, purposeTransfer)
}

func e5HomeOffice(t *testing.T, s *testServer, app Application) string {
	t.Helper()
	return scalarString(t, s.store, `SELECT office FROM party WHERE reference = $1`, app.Party)
}

func e5ApproveSectorPromotion(t *testing.T, s *testServer) (Application, outbound.Request) {
	t.Helper()
	company := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile(firstLargeTaxpayerSector(t, s.pack), "02-28", "2 Printed Road"))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusOK)
	requests := e2gRequests(t, s, amendment, outbound.KindSectorTransfer)
	requireEqual(t, "queued sector transfer requests", len(requests), 1)
	return company, requests[0]
}

func e5PromotionSteps(result DueWorkResult) []DailyWorkStep {
	var steps []DailyWorkStep
	for _, step := range result.Order {
		if step.Stage == stageOpenPromotionTransfers {
			steps = append(steps, step)
		}
	}
	return steps
}

// TestE5aRoutesOpenOnePendingCaseInTheCurrentOffice drives every opener
// production mounts. Each verified request opens exactly one pending case in
// office A with destination B, reserves the taxpayer for that case, writes one
// opening history row in A and leaves the home office at A. The owner reads
// the case and reservation, A's supervisor sees it and B's does not. A replay
// with the same idempotency key returns the same case; a fresh second request
// conflicts with the reservation.
func TestE5aRoutesOpenOnePendingCaseInTheCurrentOffice(t *testing.T) {
	t.Parallel()
	individual := approveIndividual
	company := func(t *testing.T, s *testServer) Application {
		t.Helper()
		return e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	}
	outsideB := relocationAddress("HOME")
	outsideB.GeoPoint = districtPoint(50, 50)
	rows := []struct {
		name, token  string
		subject      func(*testing.T, *testServer) Application
		path         func(string) string
		body         func(*testServer) any
		trigger      string
		toSegment    string
		district     bool
		companyCheck bool
		action       string
		to           string
	}{
		{"owner relocation to HOME South", tokenOwner, individual, e5RelocationPath,
			func(*testServer) any {
				return RelocationRequest{Address: relocationAddress("HOME"), Reason: "relocated south"}
			},
			TransferTriggerRelocation, "", true, false, ActionTransferCaseOpened, ""},
		{"owner headquarters move to a point inside district B", tokenOwner, individual, e5RelocationPath,
			func(s *testServer) any { return RelocationRequest{Address: districtAddress(s, 5), Reason: "move"} },
			TransferTriggerRelocation, "", true, false, ActionTransferCaseOpened, ""},
		{"owner move to a point on district B's edge", tokenOwner, individual, e5RelocationPath,
			func(s *testServer) any { return RelocationRequest{Address: districtAddress(s, 0), Reason: "move"} },
			TransferTriggerRelocation, "", true, false, ActionTransferCaseOpened, ""},
		{"organisation move confirmed by the company record", tokenOwner, company, e5RelocationPath,
			func(*testServer) any { return RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"} },
			TransferTriggerRelocation, "", true, true, ActionTransferCaseOpened, ""},
		{"organisation outside the polygon confirmed by the register", tokenOwner, company, e5RelocationPath,
			func(*testServer) any { return RelocationRequest{Address: outsideB, Reason: "move"} },
			TransferTriggerRelocation, "", true, true, ActionTransferCaseOpened, ""},
		{"maker segment change", tokenMakerA, individual, e5SegmentPath,
			func(*testServer) any { return SegmentChangeRequest{Segment: "large", Reason: "officer review"} },
			TransferTriggerOfficerSegmentChange, "large", false, false, ActionTransferSegmentChanged, ""},
		{"maker authority promotion", tokenMakerA, individual, e5AuthorityPath,
			func(s *testServer) any {
				return AuthorityTransferRequest{ToOffice: "B", ToSegment: "large", Promote: true,
					Address: districtAddress(s, 5), Reason: "authority decision"}
			},
			TransferTriggerStrategicSectorPromotion, "large", true, false, ActionTransferCaseOpened, ""},
		{"checker authority demotion", tokenCheckerA, individual, e5AuthorityPath,
			func(s *testServer) any {
				return AuthorityTransferRequest{ToOffice: "B", ToSegment: "large",
					Address: districtAddress(s, 5), Reason: "authority decision"}
			},
			TransferTriggerStrategicSectorDemotion, "large", true, false, ActionTransferCaseOpened, ""},
		{"maker segment change to a non-large segment stays in the current office", tokenMakerA, individual, e5SegmentPath,
			func(*testServer) any { return SegmentChangeRequest{Segment: "medium", Reason: "officer review"} },
			TransferTriggerOfficerSegmentChange, "medium", false, false, ActionTransferSegmentChanged, "A"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			app := row.subject(t, s)
			tin := app.Taxpayer.TIN
			body := mustJSON(t, row.body(s))

			rec := s.request(t, row.token, http.MethodPost, row.path(tin), body, "open-transfer")
			assertStatus(t, rec, http.StatusOK)
			c := decodeTransferCase(t, rec)
			requireEqual(t, "response state", c.State, TransferStatePending)
			requireEqual(t, "response trigger", c.TriggerSource, row.trigger)
			requireEqual(t, "response to segment", c.ToSegment, row.toSegment)
			requireEqual(t, "response district verified", c.DistrictVerified, row.district)
			requireEqual(t, "response company verified", c.CompanyVerified, row.companyCheck)
			requireEqual(t, "requested by", c.RequestedBy, string(testPrincipal(t, row.token).ID))

			to := row.to
			if to == "" {
				to = "B"
			}
			requireEqual(t, "stored case", scalarString(t, s.store,
				`SELECT state || ':' || from_office || ':' || to_office || ':' || trigger_source FROM transfer_case WHERE reference = $1`,
				c.Reference), TransferStatePending+":A:"+to+":"+row.trigger)
			requireEqual(t, "cases for taxpayer", transferCaseCount(t, s, app.TaxpayerRef), int64(1))
			requireEqual(t, "reservation holder", scalarString(t, s.store,
				`SELECT holder_kind || ':' || holder_id FROM registration_reservation WHERE taxpayer = $1`, app.TaxpayerRef),
				ReservationHolderTransfer+":"+c.Reference)
			requireEqual(t, "opening history in office A", scalarInt(t, s.store,
				`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND office = 'A'`,
				c.Reference, row.action), int64(1))
			requireEqual(t, "home office", e5HomeOffice(t, s, app), "A")

			replay := s.request(t, row.token, http.MethodPost, row.path(tin), body, "open-transfer")
			assertStatus(t, replay, http.StatusOK)
			requireEqual(t, "replayed reference", decodeTransferCase(t, replay).Reference, c.Reference)
			assertStatus(t, s.request(t, row.token, http.MethodPost, row.path(tin), body, "open-again"), http.StatusConflict)
			requireEqual(t, "cases after conflict", transferCaseCount(t, s, app.TaxpayerRef), int64(1))
			requireEqual(t, "reservations after conflict", transferReservationCount(t, s, app.TaxpayerRef), int64(1))

			view := e5TransferView(t, s, tokenOwner, tin)
			requireEqual(t, "view home office", view.HomeOffice, "A")
			requireEqual(t, "view reservation holder", view.ReservationHolder, c.Reference)
			requireEqual(t, "view cases", len(view.Cases), 1)
			requireEqual(t, "view case", view.Cases[0].Reference, c.Reference)

			queue := e5SupervisorQueue(t, s, tokenSupervisor)
			requireEqual(t, "losing supervisor queue", len(queue), 1)
			requireEqual(t, "queued case", queue[0].Reference, c.Reference)
			requireEqual(t, "queued destination", queue[0].ToOffice, to)
			requireEqual(t, "queued district verified", queue[0].DistrictVerified, row.district)
			requireEqual(t, "receiving supervisor queue", len(e5SupervisorQueue(t, s, tokenSupervisorB)), 0)
		})
	}
}

// TestE5aRouteRefusalsOpenNoCaseAndLeaveTaxpayerUnlocked covers the main
// refusals of the three openers. None opens a case, takes a reservation or
// moves the home office. Refusals decided by the service are audited.
func TestE5aRouteRefusalsOpenNoCaseAndLeaveTaxpayerUnlocked(t *testing.T) {
	t.Parallel()
	standard := func(t *testing.T) (*testServer, Application) {
		t.Helper()
		s := newTestServer(t)
		return s, approveIndividual(t, s)
	}
	unconfirmedCompany := func(t *testing.T) (*testServer, Application) {
		t.Helper()
		s := newTestServer(t)
		app := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
		s.svc.simulations[company] = simulation{match: func(map[string]string) bool { return false }}
		return s, app
	}
	pendingRegister := func(t *testing.T) (*testServer, Application) {
		t.Helper()
		s := newTestServer(t)
		app := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
		s.svc.simulations[company] = simulation{fault: "pending"}
		return s, app
	}
	suspended := func(t *testing.T) (*testServer, Application) {
		t.Helper()
		s, app := standard(t)
		e5aExec(t, s, `UPDATE taxpayer SET status = 'suspended' WHERE reference = $1`, app.TaxpayerRef)
		return s, app
	}
	unknownDistrict := func(t *testing.T) (*testServer, Application) {
		t.Helper()
		pack := *newTestServer(t).pack
		pack.Routing.HomeSouth = "Z"
		s := newTestServerWithPack(t, &pack)
		return s, approveIndividual(t, s)
	}
	outsideB := relocationAddress("HOME")
	outsideB.GeoPoint = districtPoint(50, 50)
	currentOffice := relocationAddress("HOME")
	currentOffice.Region = transferPtr("NORTH")
	reloc := func(address party.Address, reason string) string {
		return mustJSON(t, RelocationRequest{Address: address, Reason: reason})
	}
	authority := func(office string, address party.Address) string {
		return mustJSON(t, AuthorityTransferRequest{ToOffice: office, ToSegment: "large", Promote: true, Address: address, Reason: "review"})
	}
	insideB := relocationAddress("HOME")
	insideB.GeoPoint = districtPoint(5, 5)
	insideA := districtAddress(nil, 25)
	insideA.GeoPoint = districtPoint(25, 25)
	rows := []struct {
		name, token   string
		setup         func(*testing.T) (*testServer, Application)
		path          func(string) string
		tin           string
		body          string
		status        int
		pointer       string
		reason        string
		auditsRefusal bool
		detail        string
	}{
		{"unverified destination country", tokenOwner, standard, e5RelocationPath, "", reloc(relocationAddress("ZZ"), "move"),
			http.StatusUnprocessableEntity, "", "", true, ""},
		{"point outside district B without register confirmation", tokenOwner, standard, e5RelocationPath, "", reloc(outsideB, "move"),
			http.StatusUnprocessableEntity, "/address/geo_point", districtUnverifiedReason, true, ""},
		{"organisation outside district B with a failed register check", tokenOwner, unconfirmedCompany, e5RelocationPath, "", reloc(outsideB, "move"),
			http.StatusUnprocessableEntity, "/address/geo_point", districtUnverifiedReason, true, ""},
		{"destination office missing from the pack", tokenOwner, unknownDistrict, e5RelocationPath, "", reloc(relocationAddress("HOME"), "move"),
			http.StatusUnprocessableEntity, "/address", districtUnverifiedReason, true, ""},
		{"destination in the current office", tokenOwner, standard, e5RelocationPath, "", reloc(currentOffice, "move"),
			http.StatusUnprocessableEntity, "/address", reasonNotAllowed, true, ""},
		{"missing reason", tokenOwner, standard, e5RelocationPath, "", reloc(relocationAddress("HOME"), " "),
			http.StatusUnprocessableEntity, "/reason", reasonMissing, true, ""},
		{"postal address", tokenOwner, standard, e5RelocationPath, "", reloc(postAddress(), "move"),
			http.StatusUnprocessableEntity, "/address/use", reasonNotAllowed, true, ""},
		{"another applicant", tokenOther, standard, e5RelocationPath, "", reloc(relocationAddress("HOME"), "move"),
			http.StatusNotFound, "", "", true, ""},
		{"maker in another office", tokenMakerB, standard, e5RelocationPath, "", reloc(relocationAddress("HOME"), "move"),
			http.StatusNotFound, "", "", true, ""},
		{"auditor relocation", tokenAuditorA, standard, e5RelocationPath, "", reloc(relocationAddress("HOME"), "move"),
			http.StatusForbidden, "", "", true, ""},
		{"invalid TIN", tokenOwner, standard, e5RelocationPath, "12", reloc(relocationAddress("HOME"), "move"),
			http.StatusUnprocessableEntity, tinPointer, reasonInvalidFormat, true, ""},
		{"unknown body field", tokenOwner, standard, e5RelocationPath, "", `{"reason":"move","tin":"x"}`,
			http.StatusBadRequest, "", "", false, ""},
		{"no principal", "", standard, e5RelocationPath, "", reloc(relocationAddress("HOME"), "move"),
			http.StatusUnauthorized, "", "", false, ""},
		{"owner authority transfer", tokenOwner, standard, e5AuthorityPath, "", authority("B", insideB),
			http.StatusForbidden, "", "", true, ""},
		{"authority transfer to an unknown office", tokenMakerA, standard, e5AuthorityPath, "", authority("Z", insideB),
			http.StatusUnprocessableEntity, "/to_office", reasonUnknownCode, true, ""},
		{"authority transfer without a segment code", tokenMakerA, standard, e5AuthorityPath, "",
			mustJSON(t, AuthorityTransferRequest{ToOffice: "B", Promote: true, Address: insideB, Reason: "review"}),
			http.StatusUnprocessableEntity, "/to_segment", reasonInvalidFormat, true, ""},
		{"authority transfer to an unverified destination", tokenMakerA, standard, e5AuthorityPath, "", authority("B", outsideB),
			http.StatusUnprocessableEntity, "/address/geo_point", districtUnverifiedReason, true, ""},
		{"segment change by a maker in another office", tokenMakerB, standard, e5SegmentPath, "", `{"segment":"large","reason":"review"}`,
			http.StatusNotFound, "", "", true, ""},
		{"segment change without a segment code", tokenMakerA, standard, e5SegmentPath, "", `{"segment":" ","reason":"review"}`,
			http.StatusUnprocessableEntity, "/segment", reasonInvalidFormat, true, ""},
		{"segment change to an unknown office", tokenMakerA, standard, e5SegmentPath, "", `{"segment":"large","office":"Z","reason":"review"}`,
			http.StatusUnprocessableEntity, "/office", reasonUnknownCode, true, ""},
		{"a point that still routes to the current office", tokenOwner, standard, e5RelocationPath, "", reloc(insideA, "local move"),
			http.StatusUnprocessableEntity, "/address", reasonNotAllowed, true, "address amendment"},
		{"organisation whose register check is still pending", tokenOwner, pendingRegister, e5RelocationPath, "", reloc(relocationAddress("HOME"), "move"),
			http.StatusUnprocessableEntity, "", "", true, ""},
		{"suspended taxpayer", tokenOwner, suspended, e5RelocationPath, "", reloc(relocationAddress("HOME"), "move"),
			http.StatusConflict, "", "", true, ""},
		{"segment change with a blank reason", tokenMakerA, standard, e5SegmentPath, "", `{"segment":"large","reason":" \t"}`,
			http.StatusUnprocessableEntity, "/reason", reasonMissing, true, ""},
		{"segment change to the current segment", tokenMakerA, standard, e5SegmentPath, "", `{"segment":"sme","reason":"review"}`,
			http.StatusConflict, "", "", true, ""},
		{"authority transfer with a blank reason", tokenMakerA, standard, e5AuthorityPath, "",
			mustJSON(t, AuthorityTransferRequest{ToOffice: "B", ToSegment: "large", Promote: true, Address: insideB, Reason: " "}),
			http.StatusUnprocessableEntity, "/reason", reasonMissing, true, ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, app := row.setup(t)
			tin := row.tin
			if tin == "" {
				tin = app.Taxpayer.TIN
			}
			before := e5TransferRefusals(t, s)
			rec := s.request(t, row.token, http.MethodPost, row.path(tin), row.body, "")
			assertStatus(t, rec, row.status)
			if row.pointer != "" {
				issue, ok := findIssue(decodeProblem(t, rec).Errors, row.pointer)
				requireTrue(t, "problem names "+row.pointer+": "+rec.Body.String(), ok)
				if row.reason != "" {
					requireEqual(t, "problem reason", issue.Reason, row.reason)
				}
				requireTrue(t, "problem detail mentions "+row.detail+": "+issue.Detail, strings.Contains(issue.Detail, row.detail))
			}
			requireEqual(t, "transfer cases", scalarInt(t, s.store, `SELECT count(*) FROM transfer_case`), int64(0))
			requireEqual(t, "reservations", transferReservationCount(t, s, app.TaxpayerRef), int64(0))
			requireEqual(t, "home office", e5HomeOffice(t, s, app), "A")
			want := before
			if row.auditsRefusal {
				want++
			}
			requireEqual(t, "refusal audit rows", e5TransferRefusals(t, s), want)
		})
	}
}

// TestE5aDuplicatePromotionThroughDailyRunOpensOneCase follows one approved
// strategic-sector amendment through the daily run. The approval is replayed
// with its idempotency key and the run repeats; exactly one pending case opens
// with the configured large-taxpayer office and segment, and the home office
// stays A.
func TestE5aDuplicatePromotionThroughDailyRunOpensOneCase(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app, request := e5ApproveSectorPromotion(t, s)
	today := fixedInstant.Format(isoDateLayout)

	steps := []struct {
		name   string
		opened int
	}{
		{"first daily run", 1},
		{"repeated daily run", 0},
		{"third daily run", 0},
	}
	var opened TransferCase
	for _, step := range steps {
		t.Logf("%s", step.name)
		promotions := e5PromotionSteps(r7cRunDueWork(t, s, today))
		requireEqual(t, "promotion steps", len(promotions), step.opened)
		cases, err := listTransferCases(t.Context(), s.store, app.TaxpayerRef)
		if err != nil {
			t.Fatalf("list transfer cases: %v", err)
		}
		requireEqual(t, "transfer cases", len(cases), 1)
		if opened.Reference == "" {
			opened = cases[0]
			requireEqual(t, "step names the case", promotions[0].Reference, opened.Reference)
			requireEqual(t, "step names the taxpayer", promotions[0].Target, app.TaxpayerRef)
		}
		requireEqual(t, "same case", cases[0].Reference, opened.Reference)
		requireEqual(t, "case source key", cases[0].SourceKey, request.Key)
		requireEqual(t, "case route", cases[0].FromOffice+">"+cases[0].ToOffice+":"+cases[0].ToSegment,
			"A>"+s.pack.LargeTaxpayerOfficeCode()+":"+s.pack.LargeTaxpayerSegmentCode())
		requireEqual(t, "case trigger and state", cases[0].TriggerSource+":"+cases[0].State,
			TransferTriggerStrategicSectorPromotion+":"+TransferStatePending)
		requireEqual(t, "reservation holder", scalarString(t, s.store,
			`SELECT holder_id FROM registration_reservation WHERE taxpayer = $1`, app.TaxpayerRef), opened.Reference)
		requireEqual(t, "opening history", scalarInt(t, s.store,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND office = 'A'`,
			opened.Reference, ActionTransferCaseOpened), int64(1))
		requireEqual(t, "home office", e5HomeOffice(t, s, app), "A")
	}
	requireEqual(t, "losing supervisor sees the promotion", len(e5SupervisorQueue(t, s, tokenSupervisor)), 1)
}

// TestE5aPromotionWaitsForReservationThenOpensOnALaterRun shows a queued
// promotion deferred while another transfer holds the taxpayer, then opened by
// the next daily run once the owner withdraws that transfer.
func TestE5aPromotionWaitsForReservationThenOpensOnALaterRun(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app, request := e5ApproveSectorPromotion(t, s)
	today := fixedInstant.Format(isoDateLayout)
	rec := s.request(t, tokenOwner, http.MethodPost, e5RelocationPath(app.Taxpayer.TIN),
		mustJSON(t, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}), "")
	assertStatus(t, rec, http.StatusOK)
	relocation := decodeTransferCase(t, rec)

	requireEqual(t, "promotions while reserved", len(e5PromotionSteps(r7cRunDueWork(t, s, today))), 0)
	requireEqual(t, "cases while reserved", transferCaseCount(t, s, app.TaxpayerRef), int64(1))
	requireEqual(t, "promotion cases while reserved", scalarInt(t, s.store,
		`SELECT count(*) FROM transfer_case WHERE source_key = $1`, request.Key), int64(0))

	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, "/api/v1/transfers/"+relocation.Reference+"/withdraw",
		actionBody(t, 1, "staying put"), ""), http.StatusOK)
	requireEqual(t, "reservations after withdrawal", transferReservationCount(t, s, app.TaxpayerRef), int64(0))

	promotions := e5PromotionSteps(r7cRunDueWork(t, s, today))
	requireEqual(t, "promotions after release", len(promotions), 1)
	requireEqual(t, "promotion case for the request", scalarString(t, s.store,
		`SELECT reference FROM transfer_case WHERE source_key = $1 AND state = $2`, request.Key, TransferStatePending),
		promotions[0].Reference)
	requireEqual(t, "reservation holder", scalarString(t, s.store,
		`SELECT holder_id FROM registration_reservation WHERE taxpayer = $1`, app.TaxpayerRef), promotions[0].Reference)
	requireEqual(t, "home office", e5HomeOffice(t, s, app), "A")
}

// TestE5aTransferRoutesRefuseWrongMethodsAndBadBodies checks the route guards:
// each transfer route answers 405 with its Allow header to the wrong method and
// the officer routes refuse unknown body fields with 400. None opens a case.
func TestE5aTransferRoutesRefuseWrongMethodsAndBadBodies(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	tin := app.Taxpayer.TIN
	rows := []struct {
		name, token, method, path, body string
		status                          int
		allow                           string
	}{
		{"GET relocation", tokenOwner, http.MethodGet, e5RelocationPath(tin), "", http.StatusMethodNotAllowed, http.MethodPost},
		{"GET authority", tokenMakerA, http.MethodGet, e5AuthorityPath(tin), "", http.StatusMethodNotAllowed, http.MethodPost},
		{"GET segment change", tokenMakerA, http.MethodGet, e5SegmentPath(tin), "", http.StatusMethodNotAllowed, http.MethodPost},
		{"POST transfer list", tokenOwner, http.MethodPost, e5TransfersPath(tin), "{}", http.StatusMethodNotAllowed, http.MethodGet},
		{"POST supervisor queue", tokenSupervisor, http.MethodPost, e5SupervisorQueuePath, "{}", http.StatusMethodNotAllowed, http.MethodGet},
		{"authority with an unknown field", tokenMakerA, http.MethodPost, e5AuthorityPath(tin), `{"tin":"x","reason":"review"}`, http.StatusBadRequest, ""},
		{"segment change with an unknown field", tokenMakerA, http.MethodPost, e5SegmentPath(tin), `{"segment":"large","reason":"review","to_office":"B"}`, http.StatusBadRequest, ""},
	}
	for _, row := range rows {
		rec := s.request(t, row.token, row.method, row.path, row.body, "")
		assertStatus(t, rec, row.status)
		if row.allow != "" {
			requireEqual(t, row.name+" Allow header", rec.Header().Get("Allow"), row.allow)
		}
	}
	requireEqual(t, "transfer cases", transferCaseCount(t, s, app.TaxpayerRef), int64(0))
	requireEqual(t, "reservations", transferReservationCount(t, s, app.TaxpayerRef), int64(0))
}

// TestE5aTransferListRouteAccess checks who may read a taxpayer's transfer
// cases through the route once one is open.
func TestE5aTransferListRouteAccess(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	tin := app.Taxpayer.TIN
	rec := s.request(t, tokenOwner, http.MethodPost, e5RelocationPath(tin),
		mustJSON(t, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}), "")
	assertStatus(t, rec, http.StatusOK)
	opened := decodeTransferCase(t, rec)
	unknown, skip, err := s.pack.TINRule().Issue(s.pack.TINRule().MaxSerial() - 1)
	if err != nil || skip {
		t.Fatalf("issue unallocated TIN: skip %v err %v", skip, err)
	}
	rows := []struct {
		name, token, tin string
		status           int
	}{
		{"owner", tokenOwner, tin, http.StatusOK},
		{"scoped maker", tokenMakerA, tin, http.StatusOK},
		{"scoped checker", tokenCheckerA, tin, http.StatusOK},
		{"scoped auditor", tokenAuditorA, tin, http.StatusOK},
		{"another applicant", tokenOther, tin, http.StatusForbidden},
		{"supervisor", tokenSupervisor, tin, http.StatusForbidden},
		{"maker in another office", tokenMakerB, tin, http.StatusNotFound},
		{"invalid TIN", tokenOwner, "12", http.StatusUnprocessableEntity},
		{"unallocated TIN", tokenOwner, unknown, http.StatusNotFound},
	}
	for _, row := range rows {
		rec := s.request(t, row.token, http.MethodGet, e5TransfersPath(row.tin), "", "")
		assertStatus(t, rec, row.status)
		if row.status != http.StatusOK {
			continue
		}
		var view TransferCaseView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("%s: decode transfer view: %v", row.name, err)
		}
		requireEqual(t, row.name+" cases", len(view.Cases), 1)
		requireEqual(t, row.name+" case", view.Cases[0].Reference, opened.Reference)
		requireEqual(t, row.name+" reservation holder", view.ReservationHolder, opened.Reference)
	}
}

func e5aEnqueuePromotion(t *testing.T, s *testServer, app Application) {
	t.Helper()
	req := outbound.SectorTransferRequest(app.Reference, app.Party, app.TaxpayerRef, "6201", "4690", fixedInstant)
	if err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := outbound.EnqueueTx(ctx, tx, req)
		return err
	}); err != nil {
		t.Fatalf("enqueue promotion request: %v", err)
	}
}

func e5aExec(t *testing.T, s *testServer, sql string, args ...any) {
	t.Helper()
	if _, err := s.store.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func e5aBlockInsert(t *testing.T, s *testServer, table, name string) {
	t.Helper()
	e5aExec(t, s, `CREATE OR REPLACE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'blocked'; END $$`)
	e5aExec(t, s, `CREATE TRIGGER `+name+` BEFORE INSERT ON `+table+`
FOR EACH ROW EXECUTE FUNCTION `+name+`()`)
}

// TestE5aPromotionDailyRunFailsClosed checks that a promotion the daily run
// cannot route or resolve fails the whole run and opens nothing.
func TestE5aPromotionDailyRunFailsClosed(t *testing.T) {
	t.Parallel()
	noOffice := func(t *testing.T) (*testServer, Application) {
		t.Helper()
		base := newTestServer(t)
		pack := *base.pack
		pack.ProfileFollowUp.LargeTaxpayerOffice = ""
		s := newTestServerWithPack(t, &pack)
		app := approveIndividual(t, s)
		e5aEnqueuePromotion(t, s, app)
		return s, app
	}
	missingTaxpayer := func(t *testing.T) (*testServer, Application) {
		t.Helper()
		s := newTestServer(t)
		app := approveIndividual(t, s)
		e5aEnqueuePromotion(t, s, app)
		e5aExec(t, s, `DELETE FROM taxpayer WHERE reference = $1`, app.TaxpayerRef)
		return s, app
	}
	withFault := func(sql ...string) func(*testing.T) (*testServer, Application) {
		return func(t *testing.T) (*testServer, Application) {
			t.Helper()
			s := newTestServer(t)
			app := approveIndividual(t, s)
			e5aEnqueuePromotion(t, s, app)
			for _, statement := range sql {
				e5aExec(t, s, statement)
			}
			return s, app
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T) (*testServer, Application)
	}{
		{"large-taxpayer office not configured", noOffice},
		{"queued taxpayer no longer exists", missingTaxpayer},
		{"promotion queue unavailable", withFault(`ALTER TABLE outbound_request RENAME TO outbound_request_gone`)},
		{"size recommendation cannot be cleared", withFault(
			// Fail only the clear that follows an opened promotion case, not the
			// annual review's earlier clears in the same run.
			`CREATE FUNCTION block_recommendation_clear() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM transfer_case WHERE trigger_source = 'strategic_sector_promotion') THEN
    RAISE EXCEPTION 'blocked';
  END IF;
  RETURN NULL;
END $$`,
			`CREATE TRIGGER block_recommendation_clear BEFORE DELETE ON segmentation_transfer
FOR EACH STATEMENT EXECUTE FUNCTION block_recommendation_clear()`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, app := tc.setup(t)
			rec := s.request(t, tokenService, http.MethodPost, "/api/v1/due-work",
				mustJSON(t, map[string]any{"date": fixedInstant.Format(isoDateLayout)}), "")
			assertStatus(t, rec, http.StatusInternalServerError)
			requireEqual(t, "transfer cases", transferCaseCount(t, s, app.TaxpayerRef), int64(0))
			requireEqual(t, "reservations", transferReservationCount(t, s, app.TaxpayerRef), int64(0))
		})
	}
}

// TestE5aOpenerFailsClosed blocks the case row and then the reservation row.
// The relocation route answers 500 and neither a case nor a reservation is
// left behind.
func TestE5aOpenerFailsClosed(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"transfer_case", "registration_reservation"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			app := approveIndividual(t, s)
			e5aBlockInsert(t, s, table, "block_"+table+"_insert")
			rec := s.request(t, tokenOwner, http.MethodPost, e5RelocationPath(app.Taxpayer.TIN),
				mustJSON(t, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}), "")
			assertStatus(t, rec, http.StatusInternalServerError)
			requireEqual(t, "transfer cases", transferCaseCount(t, s, app.TaxpayerRef), int64(0))
			requireEqual(t, "reservations", transferReservationCount(t, s, app.TaxpayerRef), int64(0))
			requireEqual(t, "home office", e5HomeOffice(t, s, app), "A")
		})
	}
}
