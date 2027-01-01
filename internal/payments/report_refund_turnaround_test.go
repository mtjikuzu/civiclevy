package payments_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	refundTurnaroundPayout     = "PAYOUT-TURNAROUND"
	refundTurnaroundPayoutIdx  = "payout-turnaround-index"
	refundTurnaroundStepUp     = "step-up-turnaround"
	refundTurnaroundVAT        = "vat"
	refundTurnaroundIncome     = "income_tax"
	refundTurnaroundVoucherPfx = "VOUCHER-"
)

type reportRefundTurnaroundRow struct {
	Period            string `json:"period"`
	TaxType           string `json:"tax_type"`
	Count             int    `json:"count"`
	Value             string `json:"value"`
	WithinCount       int    `json:"within_count"`
	WithinValue       string `json:"within_value"`
	OutsideCount      int    `json:"outside_count"`
	OutsideValue      string `json:"outside_value"`
	WithinShareCount  string `json:"within_share_count"`
	WithinShareValue  string `json:"within_share_value"`
	OutsideShareCount string `json:"outside_share_count"`
	OutsideShareValue string `json:"outside_share_value"`
	LimitDays         int    `json:"limit_days"`
	PausedDays        int    `json:"paused_days"`
}

type refundTurnaroundSeed struct {
	reference   string
	taxType     string
	state       string
	amountMinor int64
	residual    *int64
	createdAt   time.Time
}

type refundTurnaroundOutcome struct {
	reference string
	state     string
	at        time.Time
}

func seedRefundTurnaroundPayout(t *testing.T, f reportFixture) {
	t.Helper()
	at := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	_, err := f.store.Exec(t.Context(), `INSERT INTO payments.payout_account
		(reference, taxpayer, holder_name, account_identifier_cipher, account_identifier_index,
		 account_identifier_last_four, account_identifier_length, state, step_up_reference,
		 pack_version, created_at, updated_at)
		VALUES ($1, 'taxpayer-turnaround', 'Turnaround Holder', $2, $3, '0001', 12,
		 'verified', $4, $5, $6, $6)`,
		refundTurnaroundPayout, []byte{1, 2, 3}, refundTurnaroundPayoutIdx,
		refundTurnaroundStepUp, f.pack.Edition, at)
	if err != nil {
		t.Fatalf("seed turnaround payout: %v", err)
	}
}

func seedRefundTurnaroundClaim(t *testing.T, f reportFixture, seed refundTurnaroundSeed) {
	t.Helper()
	var residual any
	voucher := ""
	if seed.residual != nil {
		residual = *seed.residual
		voucher = refundTurnaroundVoucherPfx + seed.reference
	}
	_, err := f.store.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference, taxpayer, account_reference, tax_type, payout_account_reference, amount_minor,
		 currency, fractional_digits, intake, state, refund_reference, requested_by, created_at,
		 pack_version, net_residual_minor, voucher_number, cancellation_pending, refusal_reason)
		VALUES ($1, $2, 'ACC-TURNAROUND', $3, $4, $5, $6, $7, 'claim', $8, $1, 'principal-owner',
		 $9, $10, $11::bigint, NULLIF($12::text, ''), false, NULL)`,
		seed.reference, "taxpayer-"+seed.reference, seed.taxType, refundTurnaroundPayout, seed.amountMinor,
		f.pack.Currency, f.pack.FractionalDigits, seed.state, seed.createdAt, f.pack.Edition,
		residual, voucher)
	if err != nil {
		t.Fatalf("seed turnaround claim %s: %v", seed.reference, err)
	}
}

func seedRefundTurnaroundOutcome(t *testing.T, f reportFixture, outcome refundTurnaroundOutcome) {
	t.Helper()
	_, err := f.store.Exec(t.Context(), `INSERT INTO history_record
		(target, target_kind, target_revision, action, actor, office, recorded_at, outcome,
		 previous_state, next_state, channel, correlation_reference)
		VALUES ($1, 'refund_claim', 2, $2, 'turnaround-actor', 'A', $3, 'success',
		 'approved', $4, 'service', $1)`,
		outcome.reference, "refund_claim_"+outcome.state, outcome.at, outcome.state)
	if err != nil {
		t.Fatalf("seed turnaround outcome %s: %v", outcome.reference, err)
	}
}

func seedRefundTurnaroundPause(t *testing.T, f reportFixture, reference string,
	opened, closed time.Time,
) {
	t.Helper()
	_, err := f.store.Exec(t.Context(), `INSERT INTO payments.refund_clock_pause
		(claim_reference, reason, opened_at, closed_at) VALUES ($1, 'information_request', $2, $3)`,
		reference, opened, closed)
	if err != nil {
		t.Fatalf("seed turnaround pause %s: %v", reference, err)
	}
}

func decodeRefundTurnaroundRows(t *testing.T, raw string) []reportRefundTurnaroundRow {
	t.Helper()
	var rows []reportRefundTurnaroundRow
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		t.Fatalf("decode refund turnaround rows %s: %v", raw, err)
	}
	return rows
}

func refundTurnaroundResidual(value int64) *int64 {
	return &value
}

func TestReportBuildRefundTurnaroundShareWithinThirtyDays(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.February, 16, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	f.pack.Payments.Reports.Kinds = []string{payments.ReportKindRefundTurnaround}
	seedRefundTurnaroundPayout(t, f)
	created := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	const amount = int64(10000)
	for index, offset := range []int{2, 6, 10, 14, 18, 22, 26, 30} {
		reference := "turn-within-" + string(rune('a'+index))
		seedRefundTurnaroundClaim(t, f, refundTurnaroundSeed{
			reference: reference, taxType: refundTurnaroundVAT, state: payments.RefundClaimStatePaid,
			amountMinor: amount, residual: refundTurnaroundResidual(amount), createdAt: created,
		})
		seedRefundTurnaroundOutcome(t, f, refundTurnaroundOutcome{
			reference: reference, state: payments.RefundClaimStatePaid,
			at: created.AddDate(0, 0, offset),
		})
	}
	late := created.AddDate(0, 0, 40)
	seedRefundTurnaroundClaim(t, f, refundTurnaroundSeed{
		reference: "turn-late", taxType: refundTurnaroundVAT, state: payments.RefundClaimStatePaid,
		amountMinor: amount, residual: refundTurnaroundResidual(amount), createdAt: created,
	})
	seedRefundTurnaroundOutcome(t, f, refundTurnaroundOutcome{
		reference: "turn-late", state: payments.RefundClaimStatePaid, at: late,
	})
	seedRefundTurnaroundPause(t, f, "turn-late",
		time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC),
		time.Date(2026, time.January, 6, 0, 0, 0, 0, time.UTC))
	seedRefundTurnaroundClaim(t, f, refundTurnaroundSeed{
		reference: "turn-open", taxType: refundTurnaroundVAT, state: "submitted",
		amountMinor: amount, createdAt: time.Date(2026, time.January, 11, 12, 0, 0, 0, time.UTC),
	})
	f.build(t, reportDayOne)
	rows := decodeRefundTurnaroundRows(t,
		readReportRow(t, f, payments.ReportKindRefundTurnaround, reportDayOne).rows)
	if len(rows) != 1 {
		t.Fatalf("refund turnaround rows = %+v", rows)
	}
	want := reportRefundTurnaroundRow{
		Period: "2026-01", TaxType: refundTurnaroundVAT,
		Count: 10, Value: "1000.00",
		WithinCount: 8, WithinValue: "800.00",
		OutsideCount: 2, OutsideValue: "200.00",
		WithinShareCount: "0.8", WithinShareValue: "0.8",
		OutsideShareCount: "0.2", OutsideShareValue: "0.2",
		LimitDays: 30, PausedDays: 4,
	}
	if rows[0] != want {
		t.Fatalf("refund turnaround row = %+v, want %+v", rows[0], want)
	}
}

func TestReportBuildRefundTurnaroundRowsSumToTotals(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.February, 16, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	f.pack.Payments.Reports.Kinds = []string{payments.ReportKindRefundTurnaround}
	f.pack.Payments.Refunds.TaxTypes[refundTurnaroundIncome] = countrypack.RefundTaxPolicy{
		IntakeMode: countrypack.RefundIntakeClaim, PayoutFloor: "10.00",
		LimitDays: 45, DayKind: countrypack.RefundDayKindCalendar,
	}
	seedRefundTurnaroundPayout(t, f)
	seedRefundTurnaroundTotalsClaims(t, f)
	f.build(t, reportDayOne)
	rows := decodeRefundTurnaroundRows(t,
		readReportRow(t, f, payments.ReportKindRefundTurnaround, reportDayOne).rows)
	if len(rows) != 2 {
		t.Fatalf("refund turnaround rows = %+v, want two tax types", rows)
	}
	sums := sumRefundTurnaroundRows(t, f, rows)
	_, cutoffEnd, err := f.pack.LocalDayBounds(reportDayOne)
	if err != nil {
		t.Fatal(err)
	}
	var dbCount int
	var dbValue int64
	err = f.store.QueryRow(t.Context(), `SELECT count(*), coalesce(sum(amount_minor), 0)
		FROM payments.refund_claim WHERE created_at <= $1`, cutoffEnd).Scan(&dbCount, &dbValue)
	if err != nil {
		t.Fatal(err)
	}
	if sums.count != dbCount || sums.value != dbValue {
		t.Fatalf("row totals = %d/%d, database totals = %d/%d",
			sums.count, sums.value, dbCount, dbValue)
	}
	if sums.withinCount+sums.outsideCount != sums.count ||
		sums.withinValue+sums.outsideValue != sums.value {
		t.Fatalf("within and outside do not add to totals: %+v", sums)
	}
}

type refundTurnaroundSums struct {
	count        int
	value        int64
	withinCount  int
	withinValue  int64
	outsideCount int
	outsideValue int64
}

func sumRefundTurnaroundRows(t *testing.T, f reportFixture,
	rows []reportRefundTurnaroundRow,
) refundTurnaroundSums {
	t.Helper()
	var sums refundTurnaroundSums
	for _, row := range rows {
		value := refundTurnaroundMinor(t, f, row.Value)
		within := refundTurnaroundMinor(t, f, row.WithinValue)
		outside := refundTurnaroundMinor(t, f, row.OutsideValue)
		if row.WithinCount+row.OutsideCount != row.Count || within+outside != value {
			t.Fatalf("row %s/%s parts do not add to totals: %+v", row.Period, row.TaxType, row)
		}
		sums.count += row.Count
		sums.value += value
		sums.withinCount += row.WithinCount
		sums.withinValue += within
		sums.outsideCount += row.OutsideCount
		sums.outsideValue += outside
	}
	return sums
}

func refundTurnaroundMinor(t *testing.T, f reportFixture, money string) int64 {
	t.Helper()
	minor, err := f.pack.MoneyMinor(money)
	if err != nil {
		t.Fatal(err)
	}
	return minor
}

func seedRefundTurnaroundTotalsClaims(t *testing.T, f reportFixture) {
	t.Helper()
	created := time.Date(2026, time.January, 5, 12, 0, 0, 0, time.UTC)
	seedRefundTurnaroundClaim(t, f, refundTurnaroundSeed{
		reference: "sum-vat-paid", taxType: refundTurnaroundVAT, state: payments.RefundClaimStatePaid,
		amountMinor: 5000, residual: refundTurnaroundResidual(5000), createdAt: created,
	})
	seedRefundTurnaroundOutcome(t, f, refundTurnaroundOutcome{
		reference: "sum-vat-paid", state: payments.RefundClaimStatePaid,
		at: time.Date(2026, time.January, 20, 12, 0, 0, 0, time.UTC),
	})
	seedRefundTurnaroundClaim(t, f, refundTurnaroundSeed{
		reference: "sum-vat-rejected", taxType: refundTurnaroundVAT,
		state: payments.RefundClaimStateRejected, amountMinor: 7000,
		createdAt: time.Date(2026, time.January, 6, 12, 0, 0, 0, time.UTC),
	})
	seedRefundTurnaroundOutcome(t, f, refundTurnaroundOutcome{
		reference: "sum-vat-rejected", state: payments.RefundClaimStateRejected,
		at: time.Date(2026, time.January, 10, 12, 0, 0, 0, time.UTC),
	})
	seedRefundTurnaroundClaim(t, f, refundTurnaroundSeed{
		reference: "sum-vat-open", taxType: refundTurnaroundVAT, state: "submitted",
		amountMinor: 3000, createdAt: time.Date(2026, time.January, 7, 12, 0, 0, 0, time.UTC),
	})
	seedRefundTurnaroundClaim(t, f, refundTurnaroundSeed{
		reference: "sum-income-settled", taxType: refundTurnaroundIncome,
		state: payments.RefundClaimStateSettledBySetOff, amountMinor: 4000,
		residual:  refundTurnaroundResidual(0),
		createdAt: time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC),
	})
	seedRefundTurnaroundOutcome(t, f, refundTurnaroundOutcome{
		reference: "sum-income-settled", state: payments.RefundClaimStateSettledBySetOff,
		at: time.Date(2026, time.January, 31, 12, 0, 0, 0, time.UTC),
	})
	seedRefundTurnaroundClaim(t, f, refundTurnaroundSeed{
		reference: "sum-income-late", taxType: refundTurnaroundIncome,
		state: payments.RefundClaimStatePaid, amountMinor: 6000,
		residual:  refundTurnaroundResidual(6000),
		createdAt: time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC),
	})
	seedRefundTurnaroundOutcome(t, f, refundTurnaroundOutcome{
		reference: "sum-income-late", state: payments.RefundClaimStatePaid,
		at: time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC),
	})
}
