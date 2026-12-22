package duplicate

import "testing"

func TestE13cFinalReviewRefreshesEvidenceAndHoldsNewBlockingMatch(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	existing := individualSubject("000000001", "Katherine Johnson")
	existing.Gender = "female"
	target := individualSubject("000000002", "Kathoxine Johnson")
	target.Gender = "male"
	record, err := svc.Reserve(t.Context(), reservationCommand("first", 1, existing))
	if err != nil {
		t.Fatal(err)
	}
	result, err := svc.Screen(t.Context(), screeningCommand("second", 1, target))
	if err != nil || len(result.Candidates) != 1 || result.Candidates[0].Score != 93 {
		t.Fatalf("screen = %+v, %v", result, err)
	}
	existing.Gender = target.Gender
	if _, err = svc.Reserve(t.Context(), reservationCommand("first", 2, existing)); err != nil {
		t.Fatal(err)
	}
	check, err := svc.CheckApproval(t.Context(), approvalCommand("second", 1, target))
	if err != nil || !check.Held || check.Allowed {
		t.Fatalf("final = %+v, %v", check, err)
	}
	got := freshCandidate(t, st, "second", 1, record.Reference)
	if got.Score != 95 || len(got.FieldScores) != 3 || got.FieldScores[2].CandidateValue != "male" || got.FieldScores[2].Score != 2 {
		t.Fatalf("stale evidence: %+v", got)
	}
}

func TestE13cPackWeightsAndPhoneticComparison(t *testing.T) {
	t.Parallel()
	p := e12cPackWithThresholds(t, 80, 95)
	p.Similarity.SimilarityWeight = 50
	p.Similarity.PhoneticWeight = 87
	a, b := Names{OfficialName: "Robert Smith"}, Names{OfficialName: "Rupert Smith"}
	if got := ScoreNames(p, a, b); got.Score != 87 || got.Band != MatchBandAdvisory {
		t.Fatalf("phonetic = %+v", got)
	}
	p.Similarity.PhoneticWeight = 0
	if got := ScoreNames(p, a, b); got.Score != (jaroWinklerScore("robert smith", "rupert smith")+1)/2 || got.Matched {
		t.Fatalf("similarity = %+v", got)
	}
	if sameSound("smith", "smith jones") || sameSound("øren", "øver") || soundex("ashcraft") != "a261" {
		t.Fatal("unexpected soundex comparison")
	}
}

func TestE13cRegistrationAndTradeEvidenceDoNotStack(t *testing.T) {
	t.Parallel()
	p := e12cPackWithThresholds(t, 80, 95)
	s := organisationSubject("AB-12", "Example", "")
	s.TradeNumber = "TR-123"
	c := Reservation{Key: Key{Number: "AB12"}, TradeNumber: "TR123"}
	fields := corroboratingFields(p.Similarity, s, c)
	if len(fields) != 1 || fields[0].Field != CompanyDocumentKind || fields[0].Score != 10 {
		t.Fatalf("registration = %+v", fields)
	}
	c.Key.Number = "CD34"
	c.TradeNumber = ""
	if got := corroboratingFields(p.Similarity, s, c); len(got) != 0 {
		t.Fatalf("missing evidence = %+v", got)
	}
}
