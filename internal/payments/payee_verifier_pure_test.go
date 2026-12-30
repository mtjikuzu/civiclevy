package payments

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	payeeTestHolder  = "Ada Lovelace"
	payeeTestNumber  = "TAX-0001"
	payeeTestAccount = "PAYOUT000001"
)

func payeeTestCheck() PayeeCheck {
	return PayeeCheck{
		HolderName:        payeeTestHolder,
		TaxpayerNumber:    payeeTestNumber,
		AccountIdentifier: payeeTestAccount,
	}
}

func TestDecidePayeeCheck(t *testing.T) {
	t.Parallel()
	providerErr := errors.New("provider offline")
	cases := []struct {
		name        string
		match       PayeeMatch
		verifierErr error
		action      PayeeCheckAction
		count       bool
		want        error
		status      int
	}{
		{"exact verifies", PayeeMatchExact, nil, PayeeActionVerify, true, nil, http.StatusOK},
		{"close reviews", PayeeMatchClose, nil, PayeeActionReview, true, nil, http.StatusOK},
		{"none rejects", PayeeMatchNone, nil, PayeeActionReject, true, nil, http.StatusOK},
		{"provider unavailable", PayeeMatchExact, providerErr, "", false, domain.ErrUnavailable, http.StatusServiceUnavailable},
		{"provider error wins over match", PayeeMatchClose, ErrPayeeVerifierUnavailable, "", false, domain.ErrUnavailable, http.StatusServiceUnavailable},
		{"unknown match", PayeeMatch("other"), nil, "", false, ErrPayeeVerifierMalformed, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := DecidePayeeCheck(tc.match, tc.verifierErr)
			if got.Action != tc.action || got.CountAttempt != tc.count {
				t.Fatalf("decision = %+v, want action %q count %t", got, tc.action, tc.count)
			}
			if tc.want == nil {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if status := api.Status(err); status != tc.status {
				t.Fatalf("status = %d, want %d", status, tc.status)
			}
		})
	}
}

func TestLocalPayeeVerifier(t *testing.T) {
	t.Parallel()
	verifier := NewLocalPayeeVerifier()
	check := payeeTestCheck()
	if match, err := verifier.VerifyPayee(t.Context(), check); err != nil || match != PayeeMatchNone {
		t.Fatalf("unseeded check = %q, %v; want none", match, err)
	}
	verifier.Seed(check, PayeeMatchExact)
	verifier.Seed(PayeeCheck{
		HolderName: payeeTestHolder, TaxpayerNumber: payeeTestNumber,
		AccountIdentifier: "PAYOUT000002",
	}, PayeeMatchClose)
	spaced := PayeeCheck{
		HolderName: "  " + payeeTestHolder + " ", TaxpayerNumber: " " + payeeTestNumber,
		AccountIdentifier: payeeTestAccount + " ",
	}
	if match, err := verifier.VerifyPayee(t.Context(), spaced); err != nil || match != PayeeMatchExact {
		t.Fatalf("seeded exact with spaces = %q, %v", match, err)
	}
	closeCheck := check
	closeCheck.AccountIdentifier = "PAYOUT000002"
	if match, err := verifier.VerifyPayee(t.Context(), closeCheck); err != nil || match != PayeeMatchClose {
		t.Fatalf("seeded close = %q, %v", match, err)
	}
	verifier.SetFailure(ErrPayeeVerifierUnavailable)
	if _, err := verifier.VerifyPayee(t.Context(), check); !errors.Is(err, ErrPayeeVerifierUnavailable) {
		t.Fatalf("failure = %v, want unavailable", err)
	}
	verifier.SetFailure(nil)
	if match, err := verifier.VerifyPayee(t.Context(), check); err != nil || match != PayeeMatchExact {
		t.Fatalf("cleared failure = %q, %v", match, err)
	}
}

func TestLocalPayeeVerifierEdgeCases(t *testing.T) {
	t.Parallel()
	var nilVerifier *LocalPayeeVerifier
	if _, err := nilVerifier.VerifyPayee(t.Context(), payeeTestCheck()); !errors.Is(err, ErrPayeeVerifierUnavailable) {
		t.Fatalf("nil verifier = %v, want unavailable", err)
	}
	nilVerifier.Seed(payeeTestCheck(), PayeeMatchExact)
	nilVerifier.SetFailure(ErrPayeeVerifierUnavailable)
	verifier := &LocalPayeeVerifier{}
	verifier.Seed(payeeTestCheck(), PayeeMatchClose)
	if match, err := verifier.VerifyPayee(t.Context(), payeeTestCheck()); err != nil || match != PayeeMatchClose {
		t.Fatalf("empty verifier = %q, %v", match, err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := verifier.VerifyPayee(cancelled, payeeTestCheck()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled check = %v, want canceled", err)
	}
}
