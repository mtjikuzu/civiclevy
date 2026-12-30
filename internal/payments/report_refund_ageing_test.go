package payments_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	refundAgeingPayout     = "PAYOUT-AGEING"
	refundAgeingStageVerif = "verification"
	refundAgeingStageApprv = "approval"
	refundAgeingStageFund  = "awaiting_funding"
	refundAgeingStageQueue = "queued"
	refundAgeingBandFirst  = "0-5"
	refundAgeingBandSecond = "6-15"
	refundAgeingBandThird  = "16-30"
	refundAgeingBandOldest = "over-30"
)

type reportRefundAgeingRow struct {
	Stage   string `json:"stage"`
	AgeBand string `json:"age_band"`
	Count   int    `json:"count"`
	Value   string `json:"value"`
}

type refundAgeingSeed struct {
	reference     string
	taxpayer      string
	state         string
	refusalReason string
	amountMinor   int64
	residual      *int64
	cancelling    bool
	createdAt     time.Time
}

func seedRefundAgeingPayout(t *testing.T, f reportFixture) {
	t.Helper()
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	_, err := f.store.Exec(t.Context(), `INSERT INTO payments.payout_account
		(reference, taxpayer, holder_name, account_identifier_cipher, account_identifier_index,
		 account_identifier_last_four, account_identifier_length, state, step_up_reference,
		 pack_version, created_at, updated_at)
		VALUES ($1, 'taxpayer-payout', 'Ageing Holder', $2, 'payout-ageing-index', '0001', 12,
		 'verified', 'step-up-ageing', $3, $4, $4)`,
		refundAgeingPayout, []byte{1, 2, 3}, f.pack.Edition, at)
	if err != nil {
		t.Fatalf("seed payout account: %v", err)
	}
}

func seedRefundAgeingClaim(t *testing.T, f reportFixture, seed refundAgeingSeed) {
	t.Helper()
	var residual any
	if seed.residual != nil {
		residual = *seed.residual
	}
	taxpayer := seed.taxpayer
	if taxpayer == "" {
		taxpayer = "taxpayer-" + seed.reference
	}
	_, err := f.store.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference, taxpayer, account_reference, tax_type, payout_account_reference, amount_minor,
		 currency, fractional_digits, intake, state, refund_reference, requested_by, created_at,
		 pack_version, net_residual_minor, voucher_number, cancellation_pending, refusal_reason)
		VALUES ($1, $2, 'ACC-AGEING', 'vat', $3, $4, $5, $6, 'claim', $7, $1, 'principal-owner',
			$8, $9, $10::bigint, NULLIF($11::text, ''), $12, NULLIF($13::text, ''))`,
		seed.reference, taxpayer, refundAgeingPayout, seed.amountMinor, f.pack.Currency,
		f.pack.FractionalDigits, seed.state, seed.createdAt, f.pack.Edition, residual,
		refundVoucher(seed), seed.cancelling, seed.refusalReason)
	if err != nil {
		t.Fatalf("seed refund claim %s: %v", seed.reference, err)
	}
}

func refundVoucher(seed refundAgeingSeed) string {
	if seed.residual == nil {
		return ""
	}
	return "VOUCHER-" + seed.reference
}

func refundMinor(value int64) *int64 {
	return &value
}

func decodeRefundAgeingRows(t *testing.T, raw string) []reportRefundAgeingRow {
	t.Helper()
	var rows []reportRefundAgeingRow
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		t.Fatalf("decode refund ageing rows %s: %v", raw, err)
	}
	return rows
}

func TestReportBuildRefundAgeingAwaitingFundingBuckets(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	seedRefundAgeingPayout(t, f)
	for _, seed := range []refundAgeingSeed{
		{reference: "age-2", state: payments.RefundClaimStateAwaitingFunding, amountMinor: 10000,
			residual: refundMinor(6000), createdAt: time.Date(2026, 1, 29, 12, 0, 0, 0, time.UTC)},
		{reference: "age-10", state: payments.RefundClaimStateAwaitingFunding, amountMinor: 20000,
			residual: refundMinor(12000), createdAt: time.Date(2026, 1, 21, 12, 0, 0, 0, time.UTC)},
		{reference: "age-40", state: payments.RefundClaimStateAwaitingFunding, amountMinor: 30000,
			residual: refundMinor(18000), createdAt: time.Date(2025, 12, 22, 12, 0, 0, 0, time.UTC)},
	} {
		seedRefundAgeingClaim(t, f, seed)
	}
	f.build(t, reportDayOne)
	rows := decodeRefundAgeingRows(t,
		readReportRow(t, f, payments.ReportKindRefundAgeing, reportDayOne).rows)
	stage := refundAgeingStageRows(rows, refundAgeingStageFund)
	if len(stage) != 4 {
		t.Fatalf("awaiting funding rows = %+v", stage)
	}
	want := map[string]struct {
		count int
		value string
	}{
		refundAgeingBandFirst:  {count: 1, value: "60.00"},
		refundAgeingBandSecond: {count: 1, value: "120.00"},
		refundAgeingBandThird:  {count: 0, value: "0.00"},
		refundAgeingBandOldest: {count: 1, value: "180.00"},
	}
	for _, row := range stage {
		expected := want[row.AgeBand]
		if row.Count != expected.count || row.Value != expected.value {
			t.Fatalf("awaiting funding %s = %d %s, want %d %s",
				row.AgeBand, row.Count, row.Value, expected.count, expected.value)
		}
	}
}

func refundAgeingStageRows(rows []reportRefundAgeingRow, stage string) []reportRefundAgeingRow {
	var out []reportRefundAgeingRow
	for _, row := range rows {
		if row.Stage == stage {
			out = append(out, row)
		}
	}
	return out
}

func TestReportBuildRefundAgeingCountsMatchOpenClaimsAtCutoff(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	seedRefundAgeingPayout(t, f)
	day := func(month time.Month, date int) time.Time {
		return time.Date(2026, month, date, 12, 0, 0, 0, time.UTC)
	}
	seeds := []refundAgeingSeed{
		{reference: "open-submitted", state: "submitted", amountMinor: 1000, createdAt: day(1, 31)},
		{reference: "open-verifying", state: "verifying", amountMinor: 1000, createdAt: day(1, 26)},
		{reference: "open-reserved", state: "reserved", amountMinor: 1000, createdAt: day(1, 25)},
		{reference: "open-pending", state: "pending_approval", amountMinor: 1000, createdAt: day(1, 16)},
		{reference: "open-reducing", state: "reducing", amountMinor: 1000, createdAt: day(1, 15)},
		{reference: "open-approved", state: "approved", amountMinor: 1000, createdAt: day(1, 1)},
		{reference: "open-awaiting", state: payments.RefundClaimStateAwaitingFunding,
			amountMinor: 2000, residual: refundMinor(1500), createdAt: day(1, 1)},
		{reference: "open-offsetting", state: payments.RefundClaimStateOffsetting,
			amountMinor: 2000, residual: refundMinor(1500), createdAt: time.Date(2025, 12, 22, 12, 0, 0, 0, time.UTC)},
		{reference: "open-queued", state: payments.RefundClaimStateQueued,
			amountMinor: 2000, residual: refundMinor(1500), createdAt: day(1, 24)},
		{reference: "open-queued-two", state: payments.RefundClaimStateQueued,
			amountMinor: 3000, residual: refundMinor(2500), createdAt: day(1, 23)},
		{reference: "open-withdrawn", state: payments.RefundClaimStateWithdrawn,
			amountMinor: 1000, cancelling: true, createdAt: day(1, 11)},
		{reference: "closed-refused", state: "refused", refusalReason: "not_eligible",
			amountMinor: 1000, createdAt: day(1, 29)},
		{reference: "closed-rejected", state: payments.RefundClaimStateRejected,
			amountMinor: 1000, createdAt: day(1, 29)},
		{reference: "closed-withdrawn", state: payments.RefundClaimStateWithdrawn,
			amountMinor: 1000, createdAt: day(1, 29)},
		{reference: "closed-settled", state: payments.RefundClaimStateSettledBySetOff,
			amountMinor: 1000, residual: refundMinor(0), createdAt: day(1, 29)},
		{reference: "after-cutoff", state: "submitted", amountMinor: 1000, createdAt: day(2, 1)},
	}
	for _, seed := range seeds {
		seedRefundAgeingClaim(t, f, seed)
	}
	f.build(t, reportDayOne)
	rows := decodeRefundAgeingRows(t,
		readReportRow(t, f, payments.ReportKindRefundAgeing, reportDayOne).rows)
	total := 0
	for _, row := range rows {
		total += row.Count
	}
	_, cutoffEnd, err := f.pack.LocalDayBounds(reportDayOne)
	if err != nil {
		t.Fatal(err)
	}
	openAtCutoff := reportCount(t, f, `SELECT count(*) FROM payments.refund_claim
		WHERE (state IN ('submitted','verifying','reserved','pending_approval','reducing','approved',
		 'awaiting_funding','offsetting','queued') OR cancellation_pending)
		 AND created_at <= $1`, cutoffEnd)
	if total != openAtCutoff || total != 11 {
		t.Fatalf("report count = %d, open claims at cutoff = %d, want 11", total, openAtCutoff)
	}
	assertRefundAgeingStageTotal(t, rows, refundAgeingStageVerif, 3)
	assertRefundAgeingStageTotal(t, rows, refundAgeingStageApprv, 4)
	assertRefundAgeingStageTotal(t, rows, refundAgeingStageFund, 2)
	assertRefundAgeingStageTotal(t, rows, refundAgeingStageQueue, 2)
}

func assertRefundAgeingStageTotal(t *testing.T, rows []reportRefundAgeingRow, stage string, want int) {
	t.Helper()
	total := 0
	for _, row := range rows {
		if row.Stage == stage {
			total += row.Count
		}
	}
	if total != want {
		t.Fatalf("%s count = %d, want %d", stage, total, want)
	}
}
