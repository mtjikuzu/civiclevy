package payments

import (
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestNormalizePayoutAccountLinkRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		req       CreatePayoutAccountLinkRequest
		taxpayers []string
		account   string
		pointer   string
		reason    string
	}{
		{
			name: "sorts trims and deduplicates taxpayers",
			req: CreatePayoutAccountLinkRequest{
				AccountReference: " payout-1 ",
				Taxpayers:        []string{" taxpayer-b ", "taxpayer-a", "taxpayer-b"},
			},
			account: "payout-1", taxpayers: []string{"taxpayer-a", "taxpayer-b"},
		},
		{
			name: "missing account", req: CreatePayoutAccountLinkRequest{Taxpayers: []string{"a", "b"}},
			pointer: payoutAccountLinkAccountPtr, reason: payoutAccountLinkReasonBlank,
		},
		{
			name: "blank taxpayer", req: CreatePayoutAccountLinkRequest{AccountReference: "payout-1", Taxpayers: []string{"a", " "}},
			pointer: payoutAccountLinkTaxpayersPtr, reason: payoutAccountLinkReasonBlank,
		},
		{
			name: "fewer than two", req: CreatePayoutAccountLinkRequest{AccountReference: "payout-1", Taxpayers: []string{"a"}},
			pointer: payoutAccountLinkTaxpayersPtr, reason: "taxpayers_required",
		},
		{
			name: "duplicates leave one", req: CreatePayoutAccountLinkRequest{AccountReference: "payout-1", Taxpayers: []string{"a", " a "}},
			pointer: payoutAccountLinkTaxpayersPtr, reason: "taxpayers_required",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			account, taxpayers, err := normalizePayoutAccountLinkRequest(tc.req)
			if tc.pointer != "" {
				assertPayoutRefusal(t, err, "validation", tc.pointer, tc.reason, "")
				return
			}
			if err != nil || account != tc.account || !slices.Equal(taxpayers, tc.taxpayers) {
				t.Fatalf("normalize = %q %v %v", account, taxpayers, err)
			}
		})
	}
}

func TestPayoutAccountLinkReferenceAndView(t *testing.T) {
	t.Parallel()
	if reference := newPayoutAccountLinkReference(); len(reference) <= len(payoutAccountLinkRefPrefix) {
		t.Fatalf("link reference = %q", reference)
	}
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	approvedAt := at.Add(time.Hour)
	pending := payoutAccountLinkView([]payoutAccountLinkRecord{
		{Reference: "link-1", AccountReference: "payout-1", Taxpayer: "a", State: PayoutAccountLinkStatePending,
			RecordedBy: "officer-1", RecordedOffice: "A", RecordedAt: at, Revision: 1},
	})
	if pending.State != PayoutAccountLinkStatePending || !slices.Equal(pending.Taxpayers, []string{"a"}) ||
		pending.ApprovedBy != "" || pending.ApprovedAt != nil {
		t.Fatalf("pending view = %+v", pending)
	}
	approved := payoutAccountLinkView([]payoutAccountLinkRecord{
		{Reference: "link-1", AccountReference: "payout-1", Taxpayer: "a", State: PayoutAccountLinkStateApproved,
			RecordedBy: "officer-1", RecordedOffice: "A", RecordedAt: at,
			ApprovedBy: "officer-2", ApprovedAt: &approvedAt, Revision: 2},
		{Reference: "link-1", AccountReference: "payout-1", Taxpayer: "b", State: PayoutAccountLinkStateApproved,
			RecordedBy: "officer-1", RecordedOffice: "A", RecordedAt: at,
			ApprovedBy: "officer-2", ApprovedAt: &approvedAt, Revision: 2},
	})
	if approved.State != PayoutAccountLinkStateApproved || !slices.Equal(approved.Taxpayers, []string{"a", "b"}) ||
		approved.ApprovedBy != "officer-2" || approved.ApprovedAt == nil ||
		!approved.ApprovedAt.Equal(approvedAt) || approved.Revision != 2 {
		t.Fatalf("approved view = %+v", approved)
	}
}

func TestPayoutAccountLinkServiceUnavailableAndRefusals(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var nilService *PayoutAccountService
	if _, err := nilService.RecordPayoutAccountLink(ctx, payoutOwner(), "req",
		CreatePayoutAccountLinkRequest{}); err == nil {
		t.Fatal("nil service recorded link")
	}
	if _, err := nilService.ApprovePayoutAccountLink(ctx, payoutOwner(), "req", "link-1"); err == nil {
		t.Fatal("nil service approved link")
	}
	service := &PayoutAccountService{}
	if _, err := service.RecordPayoutAccountLink(ctx, payoutOwner(), "req",
		CreatePayoutAccountLinkRequest{}); err == nil {
		t.Fatal("empty service recorded link")
	}
	if _, err := service.ApprovePayoutAccountLink(ctx, payoutOwner(), "req", "link-1"); err == nil {
		t.Fatal("empty service approved link")
	}
	if conflictReason(payoutAccountLinkClosed()) != domain.ReasonInvalidState {
		t.Fatalf("closed link = %v", payoutAccountLinkClosed())
	}
}
