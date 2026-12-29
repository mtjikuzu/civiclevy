package payments

import (
	"strings"
	"testing"
)

const (
	payoutCheckTestMethod = "bank_letter"
	payoutCheckTestDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestPayoutAccountTransitions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		from string
		to   string
		want bool
	}{
		{"unverified to verifying", PayoutAccountStateUnverified, PayoutAccountStateVerifying, true},
		{"verifying to verified", PayoutAccountStateVerifying, PayoutAccountStateVerified, true},
		{"verifying to rejected", PayoutAccountStateVerifying, PayoutAccountStateRejected, true},
		{"rejected to verifying", PayoutAccountStateRejected, PayoutAccountStateVerifying, true},
		{"unverified to verified", PayoutAccountStateUnverified, PayoutAccountStateVerified, false},
		{"verifying to unverified", PayoutAccountStateVerifying, PayoutAccountStateUnverified, false},
		{"verified to verifying", PayoutAccountStateVerified, PayoutAccountStateVerifying, false},
		{"failed to verifying", PayoutAccountStateFailed, PayoutAccountStateVerifying, false},
	}
	for _, tc := range cases {
		if got := payoutAccountMove(tc.from, tc.to); got != tc.want {
			t.Errorf("%s move = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestPayoutLetterTransition(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state, decision, want string
	}{
		{"unverified", "", "verifying"},
		{"rejected", "", "verifying"},
		{"verifying", " verified ", "verified"},
		{"verifying", "rejected", "rejected"},
		{"unverified", "verified", ""},
		{"unverified", "verifying", ""},
		{"verifying", "", ""},
		{"verifying", "unknown", ""},
		{"verifying", "cooling_off", ""},
	} {
		req := PayoutAccountVerificationRequest{
			Method: " bank_letter ", EvidenceSHA256: " " + strings.ToUpper(payoutCheckTestDigest) + " ", Decision: tc.decision,
		}
		req = req.normalized()
		got, err := req.transition(tc.state)
		if tc.want == "" {
			assertPayoutRefusal(t, err, "validation", "/decision", "invalid", "")
		} else if err != nil || got != tc.want || req.Method != payoutCheckTestMethod || req.EvidenceSHA256 != payoutCheckTestDigest {
			t.Errorf("%+v transition = %q, %v, normalized letter = %+v", tc, got, err, req)
		}
	}
}

func TestPayoutLetterValidation(t *testing.T) {
	t.Parallel()
	const evidence = "/evidence_sha256"
	const required = "evidence_required"
	for _, tc := range []struct {
		method, digest, pointer, reason string
	}{
		{"", payoutCheckTestDigest, "/method", "method_not_allowed"},
		{"other", payoutCheckTestDigest, "/method", "method_not_allowed"},
		{payoutCheckTestMethod, "", evidence, required},
		{payoutCheckTestMethod, strings.Repeat("z", 64), evidence, required},
		{payoutCheckTestMethod, payoutCheckTestDigest[:62], evidence, required},
		{payoutCheckTestMethod, payoutCheckTestDigest + "aa", evidence, required},
	} {
		req := PayoutAccountVerificationRequest{Method: tc.method, EvidenceSHA256: tc.digest}
		_, err := req.transition(PayoutAccountStateUnverified)
		assertPayoutRefusal(t, err, "validation", tc.pointer, tc.reason, "")
	}
}

func TestNewPayoutAccountCheckReference(t *testing.T) {
	t.Parallel()
	first := newPayoutAccountCheckReference()
	if !strings.HasPrefix(first, "payoutcheck-") || len(first) == len("payoutcheck-") {
		t.Fatalf("check reference = %q", first)
	}
	if newPayoutAccountCheckReference() == first {
		t.Fatalf("check references repeated = %q", first)
	}
}
