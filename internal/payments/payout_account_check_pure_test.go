package payments

import (
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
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

func TestProviderVerificationTransition(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		state    string
		decision string
		want     string
	}{
		{"start unverified", PayoutAccountStateUnverified, "", ""},
		{"start rejected", PayoutAccountStateRejected, "", ""},
		{"decide verified", PayoutAccountStateVerifying, PayoutAccountStateVerified, PayoutAccountStateVerified},
		{"decide rejected", PayoutAccountStateVerifying, PayoutAccountStateRejected, PayoutAccountStateRejected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := PayoutAccountVerificationRequest{Method: payoutVerificationMethodProvider, Decision: tc.decision}
			got, err := req.providerTransition(tc.state)
			if err != nil || got != tc.want {
				t.Fatalf("transition = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestProviderVerificationTransitionConflicts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		state    string
		decision string
	}{
		{"start verifying", PayoutAccountStateVerifying, ""},
		{"start verified", PayoutAccountStateVerified, ""},
		{"start failed", PayoutAccountStateFailed, ""},
		{"decide verified account", PayoutAccountStateVerified, PayoutAccountStateVerified},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := PayoutAccountVerificationRequest{Method: payoutVerificationMethodProvider, Decision: tc.decision}
			_, err := req.providerTransition(tc.state)
			if reason := conflictReason(err); reason != domain.ReasonInvalidState {
				t.Fatalf("conflict = %v (%q), want %q", err, reason, domain.ReasonInvalidState)
			}
		})
	}
}

func TestProviderVerificationTransitionValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		state    string
		decision string
	}{
		{"decide verifying", PayoutAccountStateVerifying, PayoutAccountStateVerifying},
		{"decide unknown", PayoutAccountStateVerifying, "unknown"},
		{"decide unverified", PayoutAccountStateUnverified, PayoutAccountStateVerified},
		{"decide rejected account", PayoutAccountStateRejected, PayoutAccountStateRejected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := PayoutAccountVerificationRequest{Method: payoutVerificationMethodProvider, Decision: tc.decision}
			_, err := req.providerTransition(tc.state)
			assertPayoutRefusal(t, err, "validation", "/decision", "invalid", "")
		})
	}
}

func TestProviderCheckStates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		from    string
		action  PayeeCheckAction
		account string
		check   string
		wantErr bool
	}{
		{"exact", PayoutAccountStateUnverified, PayeeActionVerify, PayoutAccountStateVerified, PayoutAccountStateVerified, false},
		{"close", PayoutAccountStateUnverified, PayeeActionReview, PayoutAccountStateVerifying, payoutCheckStatePending, false},
		{"none", PayoutAccountStateRejected, PayeeActionReject, PayoutAccountStateRejected, PayoutAccountStateRejected, false},
		{"verifying refuses", PayoutAccountStateVerifying, PayeeActionVerify, "", "", true},
		{"verified refuses", PayoutAccountStateVerified, PayeeActionReview, "", "", true},
		{"failed refuses", PayoutAccountStateFailed, PayeeActionReject, "", "", true},
		{"unknown action", PayoutAccountStateUnverified, PayeeCheckAction("other"), "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			account, check, err := providerCheckStates(tc.from, tc.action)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("states = %q/%q, want error", account, check)
				}
				return
			}
			if err != nil || account != tc.account || check != tc.check {
				t.Fatalf("states = %q/%q, %v; want %q/%q", account, check, err, tc.account, tc.check)
			}
		})
	}
}
