package registration

import (
	"net/http"
	"testing"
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
			checkAnnualRun(t, s, a, 0, 0, 0)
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
