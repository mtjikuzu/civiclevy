package payments

import (
	"fmt"
	"strings"
	"testing"
)

func duplicateReceipts(groups, payouts int) []DuplicateCardReceipt {
	receipts := make([]DuplicateCardReceipt, groups)
	for g := range receipts {
		receipts[g].EvidenceSHA256 = fmt.Sprintf("receipt-%d", g)
		for p := range payouts {
			receipts[g].Payouts = append(receipts[g].Payouts, DuplicateCardPayout{Claim: fmt.Sprintf("claim-%d-%d", g, p)})
		}
	}
	return receipts
}

func TestDuplicateCardReceiptsErrorListsEveryShortGroup(t *testing.T) {
	t.Parallel()
	text := (&DuplicateCardReceiptsError{Receipts: duplicateReceipts(2, 2)}).Error()
	for _, want := range []string{
		"2 card receipt digest(s)", "receipt-0 on claims claim-0-0, claim-0-1",
		"receipt-1 on claims claim-1-0, claim-1-1", CardReceiptGuide, "civiclevy upgrade-preflight",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q lacks %q", text, want)
		}
	}
	if strings.Contains(text, "; and ") || strings.Contains(text, ", and ") {
		t.Errorf("%q truncates a short list", text)
	}
}

func TestDuplicateCardReceiptsErrorTruncatesLongLists(t *testing.T) {
	t.Parallel()
	text := (&DuplicateCardReceiptsError{Receipts: duplicateReceipts(8, 7)}).Error()
	for _, want := range []string{"8 card receipt digest(s)", "receipt-4", "claim-0-4, and 2 more", "; and 3 more."} {
		if !strings.Contains(text, want) {
			t.Errorf("%q lacks %q", text, want)
		}
	}
	for _, unwanted := range []string{"receipt-5", "claim-0-5"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("%q names %q past the limit", text, unwanted)
		}
	}
}
