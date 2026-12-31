package payments

import (
	"errors"
	"net/url"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestDecodeRefundInterestCredited(t *testing.T) {
	t.Parallel()
	const valid = `{"schema_id":"RefundInterestCredited","schema_version":1,` +
		`"refund_reference":"RFC-1","days_of_delay":30,"interest_credited":"24.66","payable":"3024.66"}`
	event := answerTestEvent(accountingcontract.ActionRefundInterestCredited,
		"refund-interest-credited-instruction:refund_interest_due:RFC-1:2026-04-15", valid)
	event.Subject = "RFC-1"
	answer, keep, err := decodeRefundInterestCredited(event)
	if err != nil || !keep || answer.Outcome != InstructionStateAnswered ||
		answer.Message != "refund_interest_due" || answer.Reference != "RFC-1" ||
		answer.InstructionReference != "RFC-1:2026-04-15" || answer.DaysOfDelay != 30 ||
		answer.InterestCredited != "24.66" || answer.Payable != "3024.66" {
		t.Fatalf("answer = %+v, keep %t, err %v", answer, keep, err)
	}
	for _, tc := range []struct {
		name string
		body string
		subj string
	}{
		{"bad json", "{", "RFC-1"},
		{"bad schema", `{"schema_id":"Other","schema_version":1}`, "RFC-1"},
		{"missing subject", valid, "RFC-2"},
		{"zero days", `{"schema_id":"RefundInterestCredited","schema_version":1,` +
			`"refund_reference":"RFC-1","days_of_delay":0,"interest_credited":"24.66","payable":"3024.66"}`, "RFC-1"},
		{"blank payable", `{"schema_id":"RefundInterestCredited","schema_version":1,` +
			`"refund_reference":"RFC-1","days_of_delay":30,"interest_credited":"24.66","payable":""}`, "RFC-1"},
	} {
		bad := delivery.Event{
			ID: event.ID, Source: Source, Subject: tc.subj, Data: []byte(tc.body),
		}
		if _, _, err := decodeRefundInterestCredited(bad); !errors.Is(err, domain.ErrMalformedPayload) &&
			!errors.Is(err, domain.ErrUnknownVersion) {
			t.Errorf("%s: err = %v, want malformed", tc.name, err)
		}
	}
}

func TestRefundInterestInstructionReferenceMatchesOnlyItsClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		eventID, claim, want string
	}{
		{"refund-interest-credited-instruction:refund_interest_due:RFC-1:2026-04-15", "RFC-1", "RFC-1:2026-04-15"},
		{"instruction-refused-instruction:refund_interest_due:RFC-1:2026-04-15", "RFC-1", "RFC-1:2026-04-15"},
		{"other:RFC-1", "RFC-1", ""},
		{"instruction:refund_interest_due:RFC-2:2026-04-15", "RFC-1", ""},
	} {
		if got := refundInterestInstructionReference(tc.eventID, tc.claim); got != tc.want {
			t.Errorf("%q for %q = %q, want %q", tc.eventID, tc.claim, got, tc.want)
		}
	}
}

func TestParseRefundInterestStatementQuery(t *testing.T) {
	t.Parallel()
	taxpayer, year, err := parseRefundInterestStatementQuery(url.Values{
		"taxpayer_reference": {" TP-1 "}, "year": {"2026"},
	})
	if err != nil || taxpayer != "TP-1" || year != 2026 {
		t.Fatalf("parsed = %q %d, %v", taxpayer, year, err)
	}
	for _, tc := range []struct {
		name   string
		values url.Values
		reason string
	}{
		{"missing taxpayer", url.Values{"year": {"2026"}}, "taxpayer_reference_required"},
		{"missing year", url.Values{"taxpayer_reference": {"TP-1"}}, "year_invalid"},
		{"bad year", url.Values{"taxpayer_reference": {"TP-1"}, "year": {"0"}}, "year_invalid"},
		{"text year", url.Values{"taxpayer_reference": {"TP-1"}, "year": {"x"}}, "year_invalid"},
	} {
		_, _, err := parseRefundInterestStatementQuery(tc.values)
		var validation *payoutValidationError
		if !errors.As(err, &validation) || len(validation.Issues) == 0 ||
			validation.Issues[0].Reason != tc.reason {
			t.Errorf("%s: err = %v, want %s", tc.name, err, tc.reason)
		}
	}
}

func TestPayoutRefundBankAccountUsesPackPolicy(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	if bank, err := payoutRefundBankAccount(pack); err != nil || bank == "" {
		t.Fatalf("refund bank = %q, err %v", bank, err)
	}
	if _, err := payoutRefundBankAccount(nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack err = %v", err)
	}
	empty := *pack
	empty.Accounting.BankAccounts = nil
	if _, err := payoutRefundBankAccount(&empty); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing bank err = %v", err)
	}
}
