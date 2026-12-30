package payments

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	receiptCopyTestReasonOne = "taxpayer_request"
	receiptCopyTestReasonTwo = "office_error"
	receiptCopyTestOtherCode = "not_configured"
	receiptCopyTestActorOne  = "copy-officer-one"
	receiptCopyTestActorTwo  = "copy-officer-two"
)

func TestReceiptCopyReasonValidation(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	cases := []struct {
		name       string
		pack       *countrypack.Pack
		raw        string
		wantReason string
		wantIssue  string
	}{
		{"empty", pack, "", "", paymentReceiptCopyReasonRequired},
		{"blank", pack, "   ", "", paymentReceiptCopyReasonRequired},
		{"unknown", pack, receiptCopyTestOtherCode, "", paymentReceiptCopyReasonUnknown},
		{"configured with space", pack, " " + receiptCopyTestReasonOne + " ", receiptCopyTestReasonOne, ""},
		{"nil pack", nil, receiptCopyTestReasonOne, "", paymentReceiptCopyReasonUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, issue := receiptCopyReason(tc.pack, tc.raw)
			if tc.wantIssue == "" {
				if issue != nil || got != tc.wantReason {
					t.Fatalf("receiptCopyReason = %q/%+v, want %q", got, issue, tc.wantReason)
				}
				return
			}
			if issue == nil || issue.Pointer != paymentReceiptCopyReasonPointer ||
				issue.Reason != tc.wantIssue || got != "" {
				t.Fatalf("receiptCopyReason issue = %q/%+v, want %s at %s",
					got, issue, tc.wantIssue, paymentReceiptCopyReasonPointer)
			}
		})
	}
}
