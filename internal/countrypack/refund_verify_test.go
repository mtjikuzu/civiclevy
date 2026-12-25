package countrypack

import "testing"

func TestF2nReferencePackSetsRefundVerifyAbove(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if pack.Filing.Refunds.VerifyAbove != "50000.00" {
		t.Fatalf("filing.refunds.verifyAbove = %q, want 50000.00",
			pack.Filing.Refunds.VerifyAbove)
	}
	threshold, err := pack.RefundVerifyAboveMinor()
	if err != nil || threshold != 5000000 {
		t.Fatalf("RefundVerifyAboveMinor = %d, %v; want 5000000", threshold, err)
	}
	for _, tc := range []struct {
		name        string
		assessed    int64
		wantFlagged bool
	}{
		{"credit above threshold", -6000000, true},
		{"credit equal to threshold", -5000000, false},
		{"credit below threshold", -4000000, false},
		{"zero", 0, false},
		{"debit above threshold", 6000000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			flagged, err := pack.FlagsRefundClaim(tc.assessed)
			if err != nil || flagged != tc.wantFlagged {
				t.Fatalf("FlagsRefundClaim(%d) = %v, %v; want %v",
					tc.assessed, flagged, err, tc.wantFlagged)
			}
		})
	}
}

func TestF2nInvalidRefundVerifyAboveRefusesLoad(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing refunds", func(m map[string]any) {
			delete(obj(m, "filing"), "refunds")
		}},
		{"empty threshold", func(m map[string]any) {
			obj(obj(m, "filing"), "refunds")["verifyAbove"] = ""
		}},
		{"negative threshold", func(m map[string]any) {
			obj(obj(m, "filing"), "refunds")["verifyAbove"] = "-1.00"
		}},
		{"malformed threshold", func(m map[string]any) {
			obj(obj(m, "filing"), "refunds")["verifyAbove"] = "abc"
		}},
		{"excess precision", func(m map[string]any) {
			obj(obj(m, "filing"), "refunds")["verifyAbove"] = "1.001"
		}},
		{"grouped threshold", func(m map[string]any) {
			obj(obj(m, "filing"), "refunds")["verifyAbove"] = "50,000.00"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "filing.refunds.verifyAbove", "")
		})
	}
}

func TestF2nRefundVerifyHelpersRefuseMissingPack(t *testing.T) {
	t.Parallel()
	var missing *Pack
	if _, err := missing.RefundVerifyAboveMinor(); err == nil {
		t.Fatal("RefundVerifyAboveMinor on nil pack succeeded")
	}
	if flagged, err := missing.FlagsRefundClaim(-1); err == nil || flagged {
		t.Fatalf("FlagsRefundClaim on nil pack = %v, %v; want error", flagged, err)
	}
}
