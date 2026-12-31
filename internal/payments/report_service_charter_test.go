package payments_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	serviceCharterDBVAT       = "vat"
	serviceCharterDBIncome    = "income_tax"
	serviceCharterDBSecret    = "charter-secret"
	serviceCharterFixtureBank = "charter-bank-"
	serviceCharterFixtureCash = "charter-cash-"
	serviceCharterDBVATCount  = 5
	serviceCharterDBIncomeCnt = 2
	serviceCharterDBAmount    = int64(1000)
)

type reportServiceCharterRow struct {
	Quarter        string `json:"quarter"`
	Measure        string `json:"measure"`
	TaxType        string `json:"tax_type"`
	ChannelKind    string `json:"channel_kind"`
	Electronic     *bool  `json:"electronic"`
	Count          int    `json:"count"`
	Value          string `json:"value"`
	WithinCount    int    `json:"within_count"`
	LimitDays      int    `json:"limit_days"`
	ShareCount     string `json:"share_count"`
	ShareValue     string `json:"share_value"`
	Withheld       bool   `json:"withheld"`
	WithheldReason string `json:"withheld_reason"`
}

func serviceCharterDBPack(f reportFixture) {
	f.pack.Payments.Reports.Kinds = []string{payments.ReportKindServiceCharter}
	f.pack.Payments.Refunds.TaxTypes[serviceCharterDBIncome] = countrypack.RefundTaxPolicy{
		IntakeMode: countrypack.RefundIntakeClaim, PayoutFloor: "10.00",
		LimitDays: 45, DayKind: countrypack.RefundDayKindCalendar,
	}
}

func seedServiceCharterClaims(t *testing.T, f reportFixture) {
	t.Helper()
	seedRefundTurnaroundPayout(t, f)
	created := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	paidAt := time.Date(2026, time.January, 11, 12, 0, 0, 0, time.UTC)
	for index := 0; index < serviceCharterDBVATCount; index++ {
		reference := serviceCharterDBSecret + "-vat-" + string(rune('a'+index))
		seedRefundTurnaroundClaim(t, f, refundTurnaroundSeed{
			reference: reference, taxType: serviceCharterDBVAT,
			state: payments.RefundClaimStatePaid, amountMinor: serviceCharterDBAmount,
			residual: refundTurnaroundResidual(serviceCharterDBAmount), createdAt: created,
		})
		seedRefundTurnaroundOutcome(t, f, refundTurnaroundOutcome{
			reference: reference, state: payments.RefundClaimStatePaid, at: paidAt,
		})
	}
	for index := 0; index < serviceCharterDBIncomeCnt; index++ {
		reference := serviceCharterDBSecret + "-income-" + string(rune('a'+index))
		seedRefundTurnaroundClaim(t, f, refundTurnaroundSeed{
			reference: reference, taxType: serviceCharterDBIncome,
			state: payments.RefundClaimStatePaid, amountMinor: serviceCharterDBAmount,
			residual: refundTurnaroundResidual(serviceCharterDBAmount), createdAt: created,
		})
		seedRefundTurnaroundOutcome(t, f, refundTurnaroundOutcome{
			reference: reference, state: payments.RefundClaimStatePaid, at: paidAt,
		})
	}
	seedServiceCharterInterest(t, f, serviceCharterDBSecret+"-vat-a",
		time.Date(2025, time.December, 31, 12, 0, 0, 0, time.UTC), 500)
	for index := 0; index < serviceCharterDBVATCount; index++ {
		reference := serviceCharterDBSecret + "-vat-" + string(rune('a'+index))
		minor := int64(100)
		if index == 0 {
			minor = 1200
		}
		seedServiceCharterInterest(t, f, reference,
			time.Date(2026, time.January, 15+index, 12, 0, 0, 0, time.UTC), minor)
	}
	for index := 0; index < serviceCharterDBIncomeCnt; index++ {
		seedServiceCharterInterest(t, f, serviceCharterDBSecret+"-income-"+string(rune('a'+index)),
			time.Date(2026, time.January, 20, 12, 0, 0, 0, time.UTC), 100)
	}
}

func seedServiceCharterInterest(t *testing.T, f reportFixture, reference string,
	at time.Time, minor int64,
) {
	t.Helper()
	_, err := f.store.Exec(t.Context(), `INSERT INTO history_record
		(target, target_kind, target_revision, action, actor, office, recorded_at, outcome,
		 previous_state, next_state, channel, correlation_reference, metadata)
		VALUES ($1, 'refund_claim', 2, 'refund_interest_credited', 'charter-actor', 'A', $2,
		 'success', 'paid', 'paid', 'service', $1, jsonb_build_object('interest_minor', $3::bigint))`,
		reference, at, minor)
	if err != nil {
		t.Fatalf("seed charter interest %s: %v", reference, err)
	}
}

func TestReportBuildServiceCharterQuarterAndWithheldCells(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.February, 16, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	serviceCharterDBPack(f)
	seedServiceCharterClaims(t, f)
	seedElectronicSharePayments(t, f, electronicShareSeed{
		prefix: serviceCharterFixtureBank, channel: countrypack.PaymentChannelBankTransfer,
		account: electronicShareBankAccount, day: reportDayOne,
		state: payments.PaymentStateCleared, amountMinor: serviceCharterDBAmount,
		count: serviceCharterDBVATCount,
	})
	seedElectronicSharePayments(t, f, electronicShareSeed{
		prefix: serviceCharterFixtureCash, channel: countrypack.PaymentChannelCash,
		account: electronicShareCashAccount, day: reportDayOne,
		state: payments.PaymentStateCleared, amountMinor: serviceCharterDBAmount,
		count: serviceCharterDBIncomeCnt,
	})
	f.build(t, reportDayOne)
	raw := readReportRow(t, f, payments.ReportKindServiceCharter, reportDayOne).rows
	rows := decodeServiceCharterRows(t, raw)
	assertServiceCharterDBRows(t, rows)
	assertServiceCharterExportPrivate(t, f, raw)
}

func decodeServiceCharterRows(t *testing.T, raw string) []reportServiceCharterRow {
	t.Helper()
	var rows []reportServiceCharterRow
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		t.Fatalf("decode service charter rows %s: %v", raw, err)
	}
	return rows
}

func assertServiceCharterDBRows(t *testing.T, rows []reportServiceCharterRow) {
	t.Helper()
	if len(rows) != 6 {
		t.Fatalf("service charter rows = %+v, want six", rows)
	}
	find := func(measure, taxType, channel string) reportServiceCharterRow {
		for _, row := range rows {
			if row.Measure == measure && row.TaxType == taxType &&
				row.ChannelKind == channel {
				return row
			}
		}
		t.Fatalf("missing service charter row %s/%s/%s", measure, taxType, channel)
		return reportServiceCharterRow{}
	}
	vatTurnaround := find("turnaround", serviceCharterDBVAT, "")
	if vatTurnaround.Quarter != "2026-Q1" || vatTurnaround.Count != 5 ||
		vatTurnaround.Value != "50.00" || vatTurnaround.WithinCount != 5 ||
		vatTurnaround.LimitDays != 30 || vatTurnaround.Withheld {
		t.Fatalf("vat turnaround = %+v", vatTurnaround)
	}
	assertServiceCharterWithheld(t, find("turnaround", serviceCharterDBIncome, ""))
	bank := find("channel_mix", "", countrypack.PaymentChannelBankTransfer)
	if bank.Count != 5 || bank.Value != "50.00" || bank.ShareCount != "0.714286" ||
		bank.Electronic == nil || !*bank.Electronic || bank.Withheld {
		t.Fatalf("bank channel = %+v", bank)
	}
	cash := find("channel_mix", "", countrypack.PaymentChannelCash)
	assertServiceCharterWithheld(t, cash)
	if cash.Electronic == nil || *cash.Electronic {
		t.Fatalf("cash channel electronic = %v", cash.Electronic)
	}
	interest := find("delay_interest", serviceCharterDBVAT, "")
	if interest.Count != 5 || interest.Value != "11.00" || interest.Withheld {
		t.Fatalf("vat interest = %+v", interest)
	}
	assertServiceCharterWithheld(t, find("delay_interest", serviceCharterDBIncome, ""))
}

func assertServiceCharterWithheld(t *testing.T, row reportServiceCharterRow) {
	t.Helper()
	if !row.Withheld || row.WithheldReason != "small_cell" ||
		row.Count != 0 || row.Value != "" {
		t.Fatalf("cell = %+v, want withheld small_cell", row)
	}
}

func assertServiceCharterExportPrivate(t *testing.T, f reportFixture, raw string) {
	t.Helper()
	handler := payments.NewReportHandler(f.store, f.pack, f.clock)
	base := strings.TrimSuffix(payments.ReportsPath, "{kind}") + payments.ReportKindServiceCharter
	rec := reportGet(t, handler, http.MethodGet,
		base+"?day="+reportDayOne+"&format=csv", payments.RolePaymentsOfficer, http.StatusOK)
	for name, text := range map[string]string{
		"snapshot rows": raw,
		"csv export":    rec.Body.String(),
	} {
		for _, secret := range []string{
			serviceCharterDBSecret, "Turnaround Holder", "taxpayer-",
		} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s leaked %q: %s", name, secret, text)
			}
		}
	}
}
