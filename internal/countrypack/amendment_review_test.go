package countrypack

import (
	"strings"
	"testing"
)

func TestF2mReferencePackConfiguresAmendmentReview(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	review := pack.Filing.Amendments.Review
	if review.DecreaseAbove == nil || *review.DecreaseAbove != "10000.00" ||
		review.CreditAbove == nil || *review.CreditAbove != "10000.00" ||
		review.Guard != nil {
		t.Fatalf("filing.amendments.review = %+v, want 10000.00 thresholds", review)
	}
	for _, tc := range []struct {
		name              string
		previous, amended int64
		want              bool
		trigger           string
	}{
		{"decrease above threshold", 4250000, 3050000, true, AmendmentReviewTriggerDecrease},
		{"decrease equal to threshold", 4250000, 3250000, false, ""},
		{"decrease below threshold", 4250000, 3800000, false, ""},
		{"amendment raises tax", 4250000, 4450000, false, ""},
		{"credit above threshold", 100000, -1200000, true, AmendmentReviewTriggerDecrease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, trigger, err := pack.AmendmentReviewNeeded(tc.previous, tc.amended)
			if err != nil || got != tc.want || trigger != tc.trigger {
				t.Fatalf("AmendmentReviewNeeded(%d, %d) = %v, %q, %v; want %v, %q",
					tc.previous, tc.amended, got, trigger, err, tc.want, tc.trigger)
			}
		})
	}
	reviewChain, err := pack.FilingApproval("amendment_review")
	if err != nil {
		t.Fatalf("amendment_review approval: %v", err)
	}
	if len(reviewChain.Schedule.Chain) != 1 ||
		reviewChain.Schedule.Chain[0].Role != "checker" ||
		reviewChain.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("amendment_review chain = %+v, want one checker",
			reviewChain.Schedule.Chain)
	}
}

func TestF2mCreditThresholdTriggersOnlyAboveLimit(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		delete(obj(obj(obj(m, "filing"), "amendments"), "review"), "decreaseAbove")
	})
	if err != nil {
		t.Fatalf("load pack with only creditAbove: %v", err)
	}
	for _, tc := range []struct {
		name              string
		previous, amended int64
		want              bool
	}{
		{"credit above threshold", 100000, -1200000, true},
		{"credit equal to threshold", 100000, -1000000, false},
		{"credit below threshold", 100000, -500000, false},
		{"debit", 100000, 1200000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, trigger, err := pack.AmendmentReviewNeeded(tc.previous, tc.amended)
			if err != nil || got != tc.want {
				t.Fatalf("AmendmentReviewNeeded(%d, %d) = %v, %q, %v; want %v",
					tc.previous, tc.amended, got, trigger, err, tc.want)
			}
			if tc.want && trigger != AmendmentReviewTriggerCredit {
				t.Fatalf("trigger = %q, want %q", trigger, AmendmentReviewTriggerCredit)
			}
		})
	}
}

func TestF2mNamedGuardTriggersOverWholeMinorUnits(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		review := obj(obj(obj(m, "filing"), "amendments"), "review")
		delete(review, "decreaseAbove")
		delete(review, "creditAbove")
		review["guard"] = map[string]any{
			"name":       "large_reduction",
			"expression": "decrease >= 1500000 && credit == 0",
		}
	})
	if err != nil {
		t.Fatalf("load pack with amendment guard: %v", err)
	}
	for _, tc := range []struct {
		name              string
		previous, amended int64
		want              bool
	}{
		{"guard passes", 4250000, 2700000, true},
		{"guard fails", 4250000, 3000000, false},
		{"guard sees credit", -1000000, -2700000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, trigger, err := pack.AmendmentReviewNeeded(tc.previous, tc.amended)
			if err != nil || got != tc.want {
				t.Fatalf("AmendmentReviewNeeded(%d, %d) = %v, %q, %v; want %v",
					tc.previous, tc.amended, got, trigger, err, tc.want)
			}
			if tc.want && trigger != "large_reduction" {
				t.Fatalf("trigger = %q, want large_reduction", trigger)
			}
		})
	}
}

func TestF2mInvalidAmendmentReviewRefusesLoad(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"decreaseAbove", "creditAbove"} {
		for _, tc := range []struct {
			name  string
			value any
		}{
			{"empty threshold", ""},
			{"negative threshold", "-1.00"},
			{"malformed threshold", "abc"},
			{"excess precision", "1.001"},
			{"grouped threshold", "50,000.00"},
		} {
			t.Run(field+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := loadMutated(t, func(m map[string]any) {
					review := obj(obj(obj(m, "filing"), "amendments"), "review")
					review[field] = tc.value
				})
				assertNamedFailure(t, err, "filing.amendments.review."+field, "")
			})
		}
	}
	for _, tc := range []struct {
		name  string
		guard map[string]any
	}{
		{"missing name", map[string]any{"expression": "decrease > 0"}},
		{"missing expression", map[string]any{"name": "g"}},
		{"decimal literal", map[string]any{"name": "g", "expression": "decrease > 1.5"}},
		{"wrong type", map[string]any{"name": "g", "expression": "decrease"}},
		{"unknown input", map[string]any{"name": "g", "expression": "unknown > 0"}},
	} {
		t.Run("guard/"+tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				review := obj(obj(obj(m, "filing"), "amendments"), "review")
				review["guard"] = tc.guard
			})
			assertNamedFailure(t, err, "filing.amendments.review", "")
		})
	}
}

func TestF2mReferencePackDeclaresFilingRejectionNoticeFamily(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	family, ok := pack.Notices["filing_rejection_notice"]
	if !ok || len(family.Active("en", "2026-06-15")) == 0 {
		t.Fatalf("filing_rejection_notice family = %+v, want an active email template",
			family)
	}
	body := family.Render(family.Templates[0], map[string]string{
		"notice_number": "notice-000004", "period_start": "2026-12-01",
		"period_end": "2027-01-01", "version": "2",
		"reason": "Input VAT unsupported", "email": "ada@example.test",
		"phone": "+12345678",
	})
	for _, want := range []string{
		"notice-000004", "2026-12-01", "2027-01-01", "version 2",
		"Input VAT unsupported",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("rejection notice body %q does not contain %q", body, want)
		}
	}
}

func TestF2mAmendmentReviewRefusesMissingPack(t *testing.T) {
	t.Parallel()
	var missing *Pack
	if needed, _, err := missing.AmendmentReviewNeeded(-1, 0); err == nil || needed {
		t.Fatalf("AmendmentReviewNeeded on nil pack = %v, %v; want error", needed, err)
	}
}
