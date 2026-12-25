package filing

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestF2dLatenessFactsMarksNilDeemedAndFallsBackToFiledOn(t *testing.T) {
	t.Parallel()
	record := assessmentVersionRecord{
		filedOn:          "2027-02-20",
		effectiveDueDate: "2027-01-20",
		nil:              true,
		kind:             returnKindDeemed,
	}
	got, err := latenessFacts(record, 2)
	if err != nil {
		t.Fatalf("latenessFacts: %v", err)
	}
	want := LiabilityHandoffLateness{
		DaysLate: 31, Nil: true, Deemed: true, LateFilingsInLookback: 2,
	}
	if got != want {
		t.Fatalf("lateness facts = %+v, want %+v", got, want)
	}
	record.firstFiledOn = "2027-01-20"
	onTime, err := latenessFacts(record, 0)
	if err != nil || onTime.DaysLate != 0 {
		t.Fatalf("first-filed-on due date = %+v, %v; want 0 days late", onTime, err)
	}
}

func TestF2dLatenessRejectsInvalidDays(t *testing.T) {
	t.Parallel()
	if _, err := latenessDays("bad", "2027-01-20"); err == nil {
		t.Fatal("latenessDays accepted an invalid filing day")
	}
	if _, err := latenessDays("2027-01-20", "bad"); err == nil {
		t.Fatal("latenessDays accepted an invalid due date")
	}
}

func TestF2dComputeLatenessRequiresLookbackAndPropagatesQueryFailure(t *testing.T) {
	t.Parallel()
	record := assessmentVersionRecord{
		registrationReference: "typereg-1",
		obligationRef:         "ob-1",
		filedOn:               "2027-01-05",
		effectiveDueDate:      "2027-01-20",
	}
	unconfigured := &AssessmentService{pack: &countrypack.Pack{}}
	if _, err := unconfigured.computeLateness(t.Context(), nil, record); err == nil {
		t.Fatal("computeLateness accepted an unconfigured lookback")
	}
	service := &AssessmentService{pack: &countrypack.Pack{
		Filing: countrypack.FilingPolicy{
			Lateness: countrypack.FilingLateness{LookbackMonths: 12},
		},
	}}
	readErr := errors.New("count failed")
	tx := &f1sStubTx{queryRow: f1sQueryFailingAt(1, readErr)}
	if _, err := service.computeLateness(t.Context(), tx, record); !errors.Is(err, readErr) {
		t.Fatalf("computeLateness error = %v, want %v", err, readErr)
	}
	got, err := service.computeLateness(t.Context(), &f1sStubTx{}, record)
	if err != nil || got.LateFilingsInLookback != 1 || got.DaysLate != 0 {
		t.Fatalf("computeLateness = %+v, %v; want one earlier late filing and 0 days late",
			got, err)
	}
}

func TestF2dDecodeAssessmentLatenessRefusesMalformedFacts(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "null"} {
		if got, err := decodeAssessmentLateness([]byte(raw)); err != nil || got != (LiabilityHandoffLateness{}) {
			t.Fatalf("decodeAssessmentLateness(%q) = %+v, %v; want zero facts", raw, got, err)
		}
	}
	want := LiabilityHandoffLateness{
		DaysLate: 3, Nil: true, Deemed: false, LateFilingsInLookback: 4,
	}
	got, err := decodeAssessmentLateness([]byte(
		`{"days_late":3,"nil":true,"deemed":false,"late_filings_in_lookback":4}`))
	if err != nil || got != want {
		t.Fatalf("decodeAssessmentLateness valid = %+v, %v; want %+v", got, err, want)
	}
	for _, raw := range []string{
		`{`,
		`{"days_late":-1}`,
		`{"late_filings_in_lookback":-1}`,
		`{"days_late":1}{}`,
		`{"days_late":1,"extra":true}`,
	} {
		if _, err := decodeAssessmentLateness([]byte(raw)); err == nil {
			t.Fatalf("decodeAssessmentLateness accepted %s", raw)
		}
	}
}
