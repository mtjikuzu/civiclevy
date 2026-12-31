package payments

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestParsePayoutBatchRequestNormalizesClaims(t *testing.T) {
	t.Parallel()
	claims, err := parsePayoutBatchRequest(PayoutBatchRequest{
		Claims: []string{" RFC-1 ", "RFC-2"},
	})
	if err != nil || len(claims) != 2 || claims[0] != "RFC-1" || claims[1] != "RFC-2" {
		t.Fatalf("claims = %v, err %v", claims, err)
	}
}

func TestParsePayoutBatchRequestReportsFieldIssues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		claims        []string
		pointer, code string
	}{
		{"empty", nil, "/claims", "claims_required"},
		{"blank", []string{" "}, "/claims/0", "claim_required"},
		{"duplicate", []string{"RFC-1", "RFC-1"}, "/claims/1", "claim_duplicated"},
	} {
		_, err := parsePayoutBatchRequest(PayoutBatchRequest{Claims: tc.claims})
		var validation *fieldValidationError
		if !errors.As(err, &validation) || len(validation.Issues) == 0 ||
			validation.Issues[0].Pointer != tc.pointer ||
			validation.Issues[0].Reason != tc.code {
			t.Errorf("%s: err = %v, want %s %s", tc.name, err, tc.pointer, tc.code)
		}
	}
}

func TestPayoutBatchClaimReadiness(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	value := int64(100)
	zero := int64(0)
	base := RefundClaim{
		Reference: "RFC-1", State: RefundClaimStateQueued,
		Currency: pack.Currency, fractionalDigits: pack.FractionalDigits,
		residualMinor: &value,
	}
	for _, tc := range []struct {
		name   string
		change func(*RefundClaim)
		ready  bool
	}{
		{"ready", func(*RefundClaim) {}, true},
		{"blank reference", func(c *RefundClaim) { c.Reference = "" }, false},
		{"wrong state", func(c *RefundClaim) { c.State = RefundClaimStateAwaitingFunding }, false},
		{"wrong currency", func(c *RefundClaim) { c.Currency = "other" }, false},
		{"wrong digits", func(c *RefundClaim) { c.fractionalDigits++ }, false},
		{"missing residual", func(c *RefundClaim) { c.residualMinor = nil }, false},
		{"zero residual", func(c *RefundClaim) { c.residualMinor = &zero }, false},
	} {
		claim := base
		tc.change(&claim)
		if got := payoutBatchClaimReady(pack, claim); got != tc.ready {
			t.Errorf("%s: ready = %t, want %t", tc.name, got, tc.ready)
		}
	}
	if payoutBatchClaimReady(nil, base) {
		t.Fatal("nil pack accepted a payout claim")
	}
}

func TestPayoutBatchTotalRejectsInvalidClaims(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	first := batchClaim{kind: batchClaimRefund, reference: "RFC-1",
		payoutAccountRef: "payout-1", amountMinor: 1250000}
	second := first
	second.reference = "RFC-2"
	second.amountMinor = 250000
	if total, err := payoutBatchTotal(pack, []batchClaim{first, second}); err != nil || total != 1500000 {
		t.Fatalf("total = %d, err %v; want 1500000", total, err)
	}
	for _, tc := range []struct {
		name   string
		pack   bool
		claims []batchClaim
	}{
		{"missing pack", false, []batchClaim{first}},
		{"empty claims", true, nil},
		{"not ready", true, []batchClaim{{kind: batchClaimRefund, reference: "RFC-1"}}},
		{"unknown kind", true, []batchClaim{{kind: "other", reference: "RFC-1",
			payoutAccountRef: "payout-1", amountMinor: 1}}},
		{"overflow", true, []batchClaim{
			{kind: batchClaimRefund, reference: "RFC-1", payoutAccountRef: "payout-1", amountMinor: math.MaxInt64},
			{kind: batchClaimRefund, reference: "RFC-2", payoutAccountRef: "payout-2", amountMinor: 1},
		}},
	} {
		gotPack := pack
		if !tc.pack {
			gotPack = nil
		}
		if _, err := payoutBatchTotal(gotPack, tc.claims); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: total err = %v, want unavailable", tc.name, err)
		}
	}
}

func TestPayoutInstructionEndToEndIDFromClaim(t *testing.T) {
	t.Parallel()
	if got, err := payoutInstructionEndToEndID(" RFC-9 "); err != nil || got != "RFC-9" {
		t.Fatalf("end to end id = %q, err %v", got, err)
	}
	if _, err := payoutInstructionEndToEndID(" "); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("blank end to end id err = %v", err)
	}
}

func payoutInstructionRowForTest() storedPayoutInstruction {
	return storedPayoutInstruction{
		BatchReference: "PBT-1", LineNumber: 1, ClaimReference: "RFC-1",
		PayoutAccountReference: "payout-1", EndToEndID: "RFC-1",
		AmountMinor: 1250000, State: PayoutInstructionStateQueued,
		CreatedAt: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
	}
}

func TestPayoutBatchInstructionViewValidatesRow(t *testing.T) {
	t.Parallel()
	row := payoutInstructionRowForTest()
	view, err := payoutBatchInstructionView("example", 2, row)
	if err != nil || view.LineNumber != 1 || view.Amount != "12500.00" ||
		view.EndToEndID != "RFC-1" || view.State != PayoutInstructionStateQueued {
		t.Fatalf("view = %+v, err %v", view, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*storedPayoutInstruction)
	}{
		{"zero line", func(r *storedPayoutInstruction) { r.LineNumber = 0 }},
		{"blank claim", func(r *storedPayoutInstruction) { r.ClaimReference = " " }},
		{"blank account", func(r *storedPayoutInstruction) { r.PayoutAccountReference = "" }},
		{"blank end to end", func(r *storedPayoutInstruction) { r.EndToEndID = "" }},
		{"bad state", func(r *storedPayoutInstruction) { r.State = "paid" }},
		{"zero amount", func(r *storedPayoutInstruction) { r.AmountMinor = 0 }},
	} {
		bad := row
		tc.change(&bad)
		if _, err := payoutBatchInstructionView("example", 2, bad); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: err = %v, want unavailable", tc.name, err)
		}
	}
}

func payoutBatchRowForTest() storedPayoutBatch {
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	return storedPayoutBatch{
		Reference: "PBT-1", State: PayoutBatchStatePrepared, Currency: "example",
		FractionalDigits: 2, TotalMinor: 1250000,
		FileBytes: []byte("<Document/>"), FileSHA256: strings.Repeat("a", 64),
		InstructionCount: 1, ControlSumMinor: 1250000,
		PreparedBy: "treasury", PreparedAt: at, Revision: 1,
	}
}

func TestPayoutBatchViewSortsInstructionsAndValidates(t *testing.T) {
	t.Parallel()
	row := payoutBatchRowForTest()
	first := payoutInstructionRowForTest()
	second := first
	second.LineNumber = 2
	second.ClaimReference = "RFC-2"
	second.EndToEndID = "RFC-2"
	second.AmountMinor = 250000
	row.TotalMinor = 1500000
	row.ControlSumMinor = 1500000
	row.InstructionCount = 2
	view, err := payoutBatchView(row, []storedPayoutInstruction{second, first})
	if err != nil || len(view.Instructions) != 2 || view.Instructions[0].LineNumber != 1 ||
		view.Instructions[1].LineNumber != 2 || view.Total != "15000.00" {
		t.Fatalf("view = %+v, err %v", view, err)
	}
	withdrawnAt := row.PreparedAt.Add(time.Hour)
	row.State = PayoutBatchStateWithdrawn
	row.WithdrawnBy = "treasury"
	row.WithdrawnAt = &withdrawnAt
	row.Revision = 2
	row.TotalMinor = first.AmountMinor
	row.ControlSumMinor = first.AmountMinor
	row.InstructionCount = 1
	closed, err := payoutBatchView(row, []storedPayoutInstruction{first})
	if err != nil || closed.State != PayoutBatchStateWithdrawn ||
		closed.WithdrawnBy != "treasury" || closed.WithdrawnAt == nil {
		t.Fatalf("closed view = %+v, err %v", closed, err)
	}
	badRow := payoutBatchRowForTest()
	badRow.State = PayoutBatchStateWithdrawn
	if _, err := payoutBatchView(badRow, []storedPayoutInstruction{first}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("withdrawn without withdrawal fields err = %v", err)
	}
	badRow = payoutBatchRowForTest()
	badRow.TotalMinor = 1
	if _, err := payoutBatchView(badRow, []storedPayoutInstruction{first}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("total mismatch err = %v", err)
	}
	gap := first
	gap.LineNumber = 2
	if _, err := payoutBatchView(payoutBatchRowForTest(),
		[]storedPayoutInstruction{gap}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("line gap err = %v", err)
	}
	if _, err := payoutBatchView(payoutBatchRowForTest(), nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty instructions err = %v", err)
	}
	badState := payoutBatchRowForTest()
	badState.State = "released"
	if _, err := payoutBatchView(badState, []storedPayoutInstruction{first}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unknown state err = %v", err)
	}
	badFile := payoutBatchRowForTest()
	badFile.FileSHA256 = ""
	if _, err := payoutBatchView(badFile, []storedPayoutInstruction{first}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing file err = %v", err)
	}
	badCount := payoutBatchRowForTest()
	badCount.InstructionCount = 2
	if _, err := payoutBatchView(badCount, []storedPayoutInstruction{first}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("instruction count mismatch err = %v", err)
	}
	badAmount := first
	badAmount.AmountMinor = 0
	if _, err := payoutBatchView(payoutBatchRowForTest(),
		[]storedPayoutInstruction{badAmount}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("zero instruction err = %v", err)
	}
	overflow := payoutBatchRowForTest()
	overflow.TotalMinor = math.MaxInt64
	overflow.ControlSumMinor = math.MaxInt64
	overflow.InstructionCount = 2
	bigOne := first
	bigOne.AmountMinor = math.MaxInt64
	bigTwo := first
	bigTwo.LineNumber = 2
	bigTwo.AmountMinor = 1
	if _, err := payoutBatchView(overflow, []storedPayoutInstruction{bigOne, bigTwo}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("overflow total err = %v", err)
	}
}

func TestPayoutBatchIssueAndConflicts(t *testing.T) {
	t.Parallel()
	issue := payoutBatchIssue("/claims/0", payoutBatchClaimDetail)
	if issue.Pointer != "/claims/0" || issue.Reason != string(domain.ReasonClaimNotQueued) ||
		issue.Detail != payoutBatchClaimDetail {
		t.Fatalf("issue = %+v", issue)
	}
	stateErr := payoutBatchInvalidState()
	if conflictReason(stateErr) != domain.ReasonInvalidState ||
		!strings.Contains(stateErr.Error(), "prepared") {
		t.Fatalf("state error = %v", stateErr)
	}
	preparerErr := payoutBatchNotPreparer()
	if conflictReason(preparerErr) != domain.ReasonOwnerOnly {
		t.Fatalf("preparer error = %v", preparerErr)
	}
	roleErr := payoutBatchRoleRequired()
	var conflict domain.ConflictError
	if !errors.As(roleErr, &conflict) || conflict.Conflict().Reason != domain.ReasonRoleMissing {
		t.Fatalf("role error = %v", roleErr)
	}
}

func TestPayoutBatchSummaryViewShowsCountControlSumAndState(t *testing.T) {
	t.Parallel()
	row := payoutBatchRowForTest()
	view, err := payoutBatchSummaryView(row)
	if err != nil || view.Reference != row.Reference || view.State != row.State ||
		view.Currency != row.Currency || view.Total != "12500.00" ||
		view.InstructionCount != 1 || view.ControlSum != "12500.00" ||
		view.PreparedBy != "treasury" || !view.PreparedAt.Equal(row.PreparedAt) ||
		view.Revision != 1 {
		t.Fatalf("summary = %+v, err %v", view, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*storedPayoutBatch)
	}{
		{"unknown state", func(r *storedPayoutBatch) { r.State = "other" }},
		{"missing file", func(r *storedPayoutBatch) { r.FileSHA256 = "" }},
		{"control sum mismatch", func(r *storedPayoutBatch) { r.ControlSumMinor = 1 }},
		{"zero count", func(r *storedPayoutBatch) { r.InstructionCount = 0 }},
		{"bad currency", func(r *storedPayoutBatch) { r.Currency = "" }},
	} {
		bad := row
		tc.change(&bad)
		if _, err := payoutBatchSummaryView(bad); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: err = %v, want unavailable", tc.name, err)
		}
	}
}
