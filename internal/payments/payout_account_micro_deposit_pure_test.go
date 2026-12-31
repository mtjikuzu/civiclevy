package payments

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

func TestNormalizePayoutCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ raw, want string }{
		{" abcdef ", "ABCDEF"},
		{"AbC123", "ABC123"},
		{"   ", ""},
		{"", ""},
	} {
		if got := normalizePayoutCode(tc.raw); got != tc.want {
			t.Errorf("normalizePayoutCode(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestPayoutMicroDepositExpired(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		day       string
		expiresOn string
		want      bool
	}{
		{"before expiry", "2026-12-21", "2026-12-22", false},
		{"on expiry", "2026-12-22", "2026-12-22", false},
		{"after expiry", "2026-12-23", "2026-12-22", true},
		{"blank expiry", "2026-12-15", "", true},
	} {
		if got := payoutMicroDepositExpired(tc.day, tc.expiresOn); got != tc.want {
			t.Errorf("%s: expired = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestPayoutCodeHashIsKeyedAndNormalized(t *testing.T) {
	t.Parallel()
	key := protected.NewKey([]byte("test-key-material"))
	hash := payoutCodeHash(key, "VD-ONE", " abcdef ")
	if len(hash) != sha256.Size*2 {
		t.Fatalf("hash length = %d, want %d", len(hash), sha256.Size*2)
	}
	if hash != payoutCodeHash(key, "VD-ONE", "ABCDEF") {
		t.Fatal("normalized code did not hash equally")
	}
	if hash == payoutCodeHash(key, "VD-TWO", "ABCDEF") ||
		hash == payoutCodeHash(key, "VD-ONE", "GHIJKL") {
		t.Fatal("hash ignored its binding inputs")
	}
	plain := sha256.Sum256([]byte("ABCDEF"))
	if hash == hex.EncodeToString(plain[:]) {
		t.Fatal("code hash is not keyed")
	}
	if strings.Contains(hash, "ABCDEF") {
		t.Fatal("hash exposed the code in clear")
	}
	if !payoutCodeMatches(hash, " "+hash+" ") || payoutCodeMatches(hash, payoutCodeHash(key, "VD-ONE", "GHIJKL")) {
		t.Fatal("code comparison did not check equality")
	}
}

func TestDrawPayoutMicroDeposit(t *testing.T) {
	t.Parallel()
	reader := bytes.NewReader(make([]byte, 128))
	amount, code, err := drawPayoutMicroDeposit(100, reader)
	if err != nil || amount != 1 || code != "AAAAAA" {
		t.Fatalf("draw = %d %q, %v; want 1 AAAAAA", amount, code, err)
	}
	if _, _, err := drawPayoutMicroDeposit(0, reader); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("zero limit error = %v, want unavailable", err)
	}
	if _, _, err := drawPayoutMicroDeposit(100, strings.NewReader("")); err == nil {
		t.Fatal("exhausted reader succeeded")
	}
	if got := payoutMicroDepositRemittance(" abcdef "); got != "Verification deposit ABCDEF" {
		t.Fatalf("remittance = %q", got)
	}
}

func TestNewVerificationDepositReference(t *testing.T) {
	t.Parallel()
	first := newVerificationDepositReference()
	if !strings.HasPrefix(first, payoutVerificationDepositPrefix) ||
		len(first) > 35 || first == payoutVerificationDepositPrefix {
		t.Fatalf("deposit reference = %q", first)
	}
	if newVerificationDepositReference() == first {
		t.Fatalf("deposit references repeated = %q", first)
	}
}
