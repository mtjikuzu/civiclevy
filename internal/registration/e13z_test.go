package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func assertSegmentTransfer(t *testing.T, s *testServer, a Application, target, office string) TransferCase {
	t.Helper()
	view, err := s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOwner), a.Taxpayer.TIN)
	if err != nil || len(view.Cases) != 1 || view.HomeOffice != a.Office {
		t.Fatalf("transfer view %+v, error %v", view, err)
	}
	c := view.Cases[0]
	if c.ToOffice != office || c.ToSegment != target || c.FromOffice != a.Office || c.State != TransferStatePending || !c.DistrictVerified || view.ReservationHolder != c.Reference {
		t.Fatalf("unexpected pending transfer %+v", view)
	}
	return c
}

func TestE13zAssessedLargeCrossingEvaluatedTwiceOpensOneTransfer(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	a := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	e5aExec(t, s, `INSERT INTO segmentation_assessment(party,assessed_turnover) VALUES($1,10000000)`, a.Party)
	checkAnnualRun(t, s, a, 0, 0, 0)
	checkAnnualRun(t, s, a, 1, 0, 0)
	assertSegmentTransfer(t, s, a, s.pack.LargeTaxpayerSegmentCode(), s.pack.LargeTaxpayerOfficeCode())
}

func TestE13zApprovedSectorAndDeclaredCrossingsConvergeWithAnnualReview(t *testing.T) {
	t.Parallel()
	for _, sector := range []string{"6201", "4690"} {
		t.Run(sector, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			a := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
			profile := e2gCompanyProfile(sector, "02-28", "1 Main St")
			if sector == "6201" {
				profile["annual_turnover"] = "10000000.00"
			}
			amendment := e2gCompanyAmendment(t, s, profile)
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusOK)
			if sector == "6201" {
				assertSegmentTransfer(t, s, a, s.pack.LargeTaxpayerSegmentCode(), s.pack.LargeTaxpayerOfficeCode())
			}
			checkAnnualRun(t, s, a, 0, 0, 0)
			assertSegmentTransfer(t, s, a, s.pack.LargeTaxpayerSegmentCode(), s.pack.LargeTaxpayerOfficeCode())
			if _, err := s.svc.ProcessPromotionRequests(t.Context(), ScheduledServicePrincipal(), "retry"); err != nil {
				t.Fatal(err)
			}
			c := assertSegmentTransfer(t, s, a, s.pack.LargeTaxpayerSegmentCode(), s.pack.LargeTaxpayerOfficeCode())
			if c.FromSegment != "small" {
				t.Fatal(c)
			}
		})
	}
}

func TestE13zConcurrentSectorAndAnnualPromotionRequiresBothOffices(t *testing.T) {
	t.Parallel()
	s := newTestServerWith(t, WithOpenCasesPort(NewLocalOpenCasesAdapter()), WithSuspensionFilingPort(NewLocalSuspensionFilingAdapter()))
	a := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	profile := e2gCompanyProfile("4690", "02-28", "1 Main St")
	profile["annual_turnover"] = "10000000.00"
	amendment := e2gCompanyAmendment(t, s, profile)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusOK)
	done := make(chan error, 1)
	go func() {
		_, err := s.svc.ProcessPromotionRequests(t.Context(), ScheduledServicePrincipal(), "sector")
		done <- err
	}()
	_, annualErr := s.svc.RunScheduledDaily(t.Context(), "annual")
	if err := <-done; err != nil || annualErr != nil {
		t.Fatalf("sector %v, annual %v", err, annualErr)
	}
	c := assertSegmentTransfer(t, s, a, s.pack.LargeTaxpayerSegmentCode(), s.pack.LargeTaxpayerOfficeCode())
	if c.TriggerSource != TransferTriggerStrategicSectorPromotion || !c.CompanyVerified {
		t.Fatal(c)
	}
	if _, err := s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "handover", c.Reference); err != nil {
		t.Fatal(err)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM party WHERE reference=$1 AND office=$2 AND service_group=''`, a.Party, a.Office) != 1 {
		t.Fatal("assignment changed before acceptance")
	}
	assertStatus(t, s.request(t, "large-supervisor-b", http.MethodPost, e5cAcceptPath(c.Reference), "", "accept-segment"), http.StatusOK)
	if scalarInt(t, s.store, `SELECT count(*) FROM party WHERE reference=$1 AND office=$2 AND service_group=$3`, a.Party, c.ToOffice, c.ToSegment) != 1 {
		t.Fatal("missing accepted assignment")
	}
}

func TestE13zBlockedRecommendationRetriesWithoutAnotherAnnualReview(t *testing.T) {
	t.Parallel()
	s, a := annualLargeTaxpayer(t)
	if err := Reserve(t.Context(), s.store, Reservation{Taxpayer: a.Taxpayer.Reference, HolderKind: ReservationHolderMaintenance, HolderID: "maintenance"}, fixedInstant); err != nil {
		t.Fatal(err)
	}
	checkAnnualRun(t, s, a, 1, 2, 1)
	if transferCaseCount(t, s, a.Taxpayer.Reference) != 0 {
		t.Fatal("reservation bypassed")
	}
	if err := Release(t.Context(), s.store, a.Taxpayer.Reference, "maintenance"); err != nil {
		t.Fatal(err)
	}
	s.svc.clock = clock.NewFixedClock(fixedInstant.AddDate(1, 0, 1))
	if _, err := s.svc.RunScheduledDaily(t.Context(), "retry"); err != nil {
		t.Fatal(err)
	}
	assertSegmentTransfer(t, s, a, "micro", s.pack.Routing.Default)
}

func TestE13zUnverifiedDestinationDoesNotReserveOrMoveTaxpayer(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	profile := microInformalProfile()
	profile["addresses"].([]any)[0].(map[string]any)["geo_point"] = districtPoint(25, 25)
	a := completeIndividualProfile(t, s, profile)
	e5aExec(t, s, `INSERT INTO segmentation_assessment(party,assessed_turnover) VALUES($1,10000000)`, a.Party)
	checkAnnualRun(t, s, a, 0, 0, 0)
	view, err := s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOwner), a.Taxpayer.TIN)
	if err != nil || len(view.Cases) != 0 || view.ReservationHolder != "" || view.HomeOffice != a.Office {
		t.Fatalf("view %+v, err %v", view, err)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM segmentation_transfer WHERE taxpayer=$1`, a.Taxpayer.Reference) != 1 {
		t.Fatal("lost blocked transfer")
	}
}

func TestE13zTransferFailureRollsBackAnnualDecisionAndReservation(t *testing.T) {
	t.Parallel()
	s, a := annualLargeTaxpayer(t)
	s.svc.clock = clock.NewFixedClock(fixedInstant.AddDate(1, 0, 0))
	e5aBlockInsert(t, s, "transfer_case", "block_transfer")
	if _, err := s.svc.RunScheduledDaily(t.Context(), "rollback"); err == nil {
		t.Fatal("transfer insert failure ignored")
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM annual_segmentation`) != 0 || scalarInt(t, s.store, `SELECT count(*) FROM registration_reservation`) != 0 {
		t.Fatal("partial annual decision")
	}
	e5aExec(t, s, `DROP TRIGGER block_transfer ON transfer_case`)
	checkAnnualRun(t, s, a, 1, 2, 1)
	assertSegmentTransfer(t, s, a, "micro", s.pack.Routing.Default)
}
