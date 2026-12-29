package payments

import "testing"

func TestNormalizeSHA256(t *testing.T) {
	t.Parallel()
	if got, ok := normalizeSHA256(" " + payoutCheckTestDigest[:32] + " "); ok {
		t.Fatalf("short digest accepted as %q", got)
	}
	upper := payoutCheckTestDigest[:62] + "AB"
	if got, ok := normalizeSHA256(" " + upper + " "); !ok || got != payoutCheckTestDigest[:62]+"ab" {
		t.Fatalf("normalize uppercase digest = %q, %t", got, ok)
	}
	for _, bad := range []string{"", "xyz", payoutCheckTestDigest + "aa", payoutCheckTestDigest[:63]} {
		if _, ok := normalizeSHA256(bad); ok {
			t.Fatalf("malformed digest %q accepted", bad)
		}
	}
}

func TestValidateThirdPartyCreate(t *testing.T) {
	t.Parallel()
	pack := approvalTestPack(t)
	for _, tc := range []struct {
		name string
		req  CreatePayoutAccountRequest
		pack bool
		ptr  string
	}{
		{"estate", CreatePayoutAccountRequest{Basis: " Estate ", EvidenceSHA256: payoutCheckTestDigest}, true, ""},
		{"trust", CreatePayoutAccountRequest{Basis: "trust", EvidenceSHA256: payoutCheckTestDigest}, true, ""},
		{"liquidator", CreatePayoutAccountRequest{Basis: "court_appointed_liquidator", EvidenceSHA256: payoutCheckTestDigest}, true, ""},
		{"missing basis", CreatePayoutAccountRequest{EvidenceSHA256: payoutCheckTestDigest}, true, payoutBasisPointer},
		{"unknown basis", CreatePayoutAccountRequest{Basis: "other", EvidenceSHA256: payoutCheckTestDigest}, true, payoutBasisPointer},
		{"missing evidence", CreatePayoutAccountRequest{Basis: "estate"}, true, payoutVerificationEvidencePointer},
		{"malformed evidence", CreatePayoutAccountRequest{Basis: "estate", EvidenceSHA256: "bad"}, true, payoutVerificationEvidencePointer},
		{"nil pack", CreatePayoutAccountRequest{Basis: "estate", EvidenceSHA256: payoutCheckTestDigest}, false, payoutBasisPointer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			use := pack
			if !tc.pack {
				use = nil
			}
			basis, evidence, err := validateThirdPartyCreate(tc.req, use)
			if tc.ptr == "" {
				if err != nil || basis != normalizeThirdPartyBasis(tc.req.Basis) || evidence != payoutCheckTestDigest {
					t.Fatalf("valid third party = %q %q %v", basis, evidence, err)
				}
				return
			}
			assertPayoutRefusal(t, err, "validation", tc.ptr, reasonForPointer(tc.ptr), "")
		})
	}
}

func reasonForPointer(pointer string) string {
	if pointer == payoutBasisPointer {
		return reasonBasisRequired
	}
	return "evidence_required"
}

func TestOptionalThirdPartyStateAndView(t *testing.T) {
	t.Parallel()
	if got := optionalThirdPartyState(ThirdPartyApprovalNotRequired); got != "" {
		t.Fatalf("not_required rendered as %q", got)
	}
	if got := optionalThirdPartyState(ThirdPartyApprovalPending); got != ThirdPartyApprovalPending {
		t.Fatalf("pending rendered as %q", got)
	}
	view := payoutAccountView(storedPayoutAccount{
		Reference: "payout-1", State: PayoutAccountStateUnverified,
		ThirdParty: true, ThirdPartyBasis: "estate",
		ThirdPartyApprovalState:   ThirdPartyApprovalApproved,
		AccountIdentifierLastFour: "0001", AccountIdentifierLength: 4,
	})
	if view.ThirdPartyBasis != "estate" || view.ThirdPartyApprovalState != ThirdPartyApprovalApproved {
		t.Fatalf("third-party view = %+v", view)
	}
}
