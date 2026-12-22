package registration

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func annualLargeTaxpayer(t *testing.T) (*testServer, Application) {
	t.Helper()
	s := newTestServer(t)
	e2mForceReview(s)
	a := completeIndividualProfile(t, s, microInformalProfile())
	e5aExec(t, s, `UPDATE party SET service_group='large' WHERE reference=$1`, a.Party)
	return s, a
}

func checkAnnualRun(t *testing.T, s *testServer, a Application, offset, below, recommendations int) {
	t.Helper()
	at := fixedInstant.AddDate(offset, 0, 0)
	s.svc.clock = clock.NewFixedClock(at)
	if _, err := s.svc.RunScheduledDaily(t.Context(), "annual-job"); err != nil {
		t.Fatal(err)
	}
	var rows, count, total int
	err := s.store.QueryRow(t.Context(), `SELECT count(*),max(years_below) FILTER (WHERE review_year=$2),count(*) FILTER (WHERE recommend_demotion)
 FROM annual_segmentation WHERE taxpayer=$1`, a.Taxpayer.Reference, at.Year()).Scan(&rows, &count, &total)
	if err != nil || rows != offset+1 || count != below || total != recommendations {
		t.Fatalf("year %d: rows=%d below=%d recommendations=%d error=%v", at.Year(), rows, count, total, err)
	}
}

func TestE13yRepeatKeepsOneYearBelowWithoutDemotion(t *testing.T) {
	t.Parallel()
	s, a := annualLargeTaxpayer(t)
	checkAnnualRun(t, s, a, 0, 1, 0)
	checkAnnualRun(t, s, a, 0, 1, 0)
}

func TestE13yCatchUpRecommendsOnceAfterTwoConsecutiveYears(t *testing.T) {
	t.Parallel()
	s, a := annualLargeTaxpayer(t)
	checkAnnualRun(t, s, a, 1, 2, 1)
	checkAnnualRun(t, s, a, 1, 2, 1)
	checkAnnualRun(t, s, a, 2, 3, 1)
	if transferCaseCount(t, s, a.Taxpayer.Reference) != 0 {
		t.Fatal("unexpected transfer")
	}
}

func TestE13yInterveningAssessmentRecoveryResetsCount(t *testing.T) {
	t.Parallel()
	s, a := annualLargeTaxpayer(t)
	checkAnnualRun(t, s, a, 0, 1, 0)
	e5aExec(t, s, `INSERT INTO segmentation_assessment(party,assessed_turnover) VALUES($1,10000000)`, a.Party)
	checkAnnualRun(t, s, a, 1, 0, 0)
	e5aExec(t, s, `UPDATE segmentation_assessment SET assessed_turnover=9000000 WHERE party=$1`, a.Party)
	checkAnnualRun(t, s, a, 2, 1, 0)
	checkAnnualRun(t, s, a, 3, 2, 1)
}

func TestE13yCatchUpKeepsCurrentAssessmentOutOfPriorYear(t *testing.T) {
	t.Parallel()
	s, a := annualLargeTaxpayer(t)
	e5aExec(t, s, `INSERT INTO segmentation_assessment(party,assessed_turnover) VALUES($1,10000000)`, a.Party)
	checkAnnualRun(t, s, a, 1, 0, 0)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM annual_segmentation
 WHERE taxpayer=$1 AND years_below=1 AND decision->>'size'='micro'`, a.Taxpayer.Reference); got != 1 {
		t.Fatalf("missed year retained %d micro classifications", got)
	}
	if _, err := s.store.Exec(t.Context(), `DELETE FROM annual_segmentation WHERE taxpayer=$1`, a.Taxpayer.Reference); err == nil {
		t.Fatal("deleted annual decisions")
	}
}

func TestE13yAnnualReviewRollsBackWithHistory(t *testing.T) {
	t.Parallel()
	s, a := annualLargeTaxpayer(t)
	e5aBlockInsert(t, s, "history_record", "block_annual_history")
	if _, err := s.svc.RunScheduledDaily(t.Context(), "annual-rollback"); err == nil {
		t.Fatal("expected history failure")
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM annual_segmentation`); got != 0 {
		t.Fatal("review survived history failure")
	}
	e5aExec(t, s, `DROP TRIGGER block_annual_history ON history_record`)
	checkAnnualRun(t, s, a, 0, 1, 0)
}

func TestE13yFailedAnnualWorkRemainsDue(t *testing.T) {
	t.Parallel()
	s, a := annualLargeTaxpayer(t)
	for _, table := range []string{"annual_segmentation", "segmentation_assessment", "party_profile_version"} {
		renameTable(t, s, table, "unavailable")
		if _, err := s.svc.RunScheduledDaily(t.Context(), "annual-retry"); err == nil {
			t.Fatalf("missing %s did not fail daily work", table)
		}
		renameTable(t, s, "unavailable", table)
	}
	e5aBlockInsert(t, s, "annual_segmentation", "block_review")
	if _, err := s.svc.RunScheduledDaily(t.Context(), "annual-insert"); err == nil {
		t.Fatal("ignored failed review insert")
	}
	e5aExec(t, s, `DROP TRIGGER block_review ON annual_segmentation`)
	checkAnnualRun(t, s, a, 0, 1, 0)
}
