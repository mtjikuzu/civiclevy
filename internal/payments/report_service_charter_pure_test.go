package payments

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	serviceCharterTestDay     = "2026-02-15"
	serviceCharterTestTaxVAT  = "vat"
	serviceCharterTestTaxInc  = "income_tax"
	serviceCharterTestMissing = "levy"
	serviceCharterTestPause   = "information_request"
	serviceCharterTestQuarter = "2026-Q1"
	serviceCharterBadZone     = "Invalid/Zone"
)

func serviceCharterTestPack(limit int) *countrypack.Pack {
	return &countrypack.Pack{
		Timezone:         "UTC",
		Currency:         "example",
		FractionalDigits: 2,
		Payments: countrypack.PaymentsPolicy{
			Reports: countrypack.PaymentsReportsPolicy{Kinds: []string{ReportKindServiceCharter},
				SmallCellLimit: limit},
			Channels: []countrypack.PaymentChannel{
				{Code: countrypack.PaymentChannelBankTransfer,
					Kind: countrypack.PaymentChannelBankTransfer},
				{Code: countrypack.PaymentChannelCash, Kind: countrypack.PaymentChannelCash},
			},
			Refunds: countrypack.RefundsPolicy{TaxTypes: map[string]countrypack.RefundTaxPolicy{
				serviceCharterTestTaxVAT: {
					IntakeMode: countrypack.RefundIntakeClaim, PayoutFloor: "10.00",
					LimitDays: 30, DayKind: countrypack.RefundDayKindCalendar,
				},
				serviceCharterTestTaxInc: {
					IntakeMode: countrypack.RefundIntakeClaim, PayoutFloor: "10.00",
					LimitDays: 45, DayKind: countrypack.RefundDayKindCalendar,
				},
			}},
		},
	}
}

func serviceCharterTime(month time.Month, day int) time.Time {
	return time.Date(2026, month, day, 12, 0, 0, 0, time.UTC)
}

func serviceCharterAt(at time.Time) *time.Time {
	return &at
}

func serviceCharterBool(value bool) *bool {
	return &value
}

func TestServiceCharterQuarterBounds(t *testing.T) {
	t.Parallel()
	pack := serviceCharterTestPack(5)
	for _, tc := range []struct {
		day   string
		label string
		start string
		end   string
	}{
		{"2026-01-01", serviceCharterTestQuarter, "2026-01-01", "2026-01-01"},
		{"2026-02-15", serviceCharterTestQuarter, "2026-01-01", "2026-02-15"},
		{"2026-03-31", serviceCharterTestQuarter, "2026-01-01", "2026-03-31"},
		{"2026-04-01", "2026-Q2", "2026-04-01", "2026-04-01"},
		{"2026-09-30", "2026-Q3", "2026-07-01", "2026-09-30"},
		{"2026-12-31", "2026-Q4", "2026-10-01", "2026-12-31"},
		{"2027-01-01", "2027-Q1", "2027-01-01", "2027-01-01"},
	} {
		quarter, err := serviceCharterQuarterBounds(pack, tc.day)
		if err != nil || quarter.Label != tc.label || quarter.StartDay != tc.start ||
			quarter.EndDay != tc.end || !quarter.Start.Equal(mustDate(t, tc.start)) ||
			!quarter.End.After(mustDate(t, tc.end)) {
			t.Fatalf("quarter(%s) = %+v, %v", tc.day, quarter, err)
		}
	}
}

func mustDate(t *testing.T, day string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestServiceCharterQuarterBoundsRejectInvalid(t *testing.T) {
	t.Parallel()
	if _, err := serviceCharterQuarterBounds(nil, serviceCharterTestDay); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack = %v", err)
	}
	if _, err := serviceCharterQuarterBounds(serviceCharterTestPack(5), "bad"); err == nil {
		t.Fatal("bad day was accepted")
	}
	badZone := serviceCharterTestPack(5)
	badZone.Timezone = serviceCharterBadZone
	if _, err := serviceCharterQuarterBounds(badZone, serviceCharterTestDay); err == nil {
		t.Fatal("bad timezone was accepted")
	}
}

func TestBuildServiceCharterRowsReportsMeasuresAndWithholdsSmallCells(t *testing.T) {
	t.Parallel()
	pack := serviceCharterTestPack(3)
	created := serviceCharterTime(time.January, 1)
	claims := []refundTurnaroundClaim{
		{Reference: "vat-a", TaxType: serviceCharterTestTaxVAT, ValueMinor: 1000,
			CreatedAt: created, OutcomeAt: serviceCharterAt(created.AddDate(0, 0, 10))},
		{Reference: "vat-b", TaxType: serviceCharterTestTaxVAT, ValueMinor: 1000,
			CreatedAt: created, OutcomeAt: serviceCharterAt(created.AddDate(0, 0, 11))},
		{Reference: "vat-c", TaxType: serviceCharterTestTaxVAT, ValueMinor: 1000,
			CreatedAt: created, OutcomeAt: serviceCharterAt(created.AddDate(0, 0, 12))},
		{Reference: "vat-late", TaxType: serviceCharterTestTaxVAT, ValueMinor: 5000,
			CreatedAt: created, OutcomeAt: serviceCharterAt(created.AddDate(0, 0, 40)),
			Pauses: []RefundClockPause{{Reason: serviceCharterTestPause,
				OpenedAt: time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC),
				ClosedAt: serviceCharterAt(time.Date(2026, time.January, 7, 0, 0, 0, 0, time.UTC))}}},
		{Reference: "inc-a", TaxType: serviceCharterTestTaxInc, ValueMinor: 2000,
			CreatedAt: created},
		{Reference: "inc-b", TaxType: serviceCharterTestTaxInc, ValueMinor: 2000,
			CreatedAt: created},
		{Reference: "before-quarter", TaxType: serviceCharterTestTaxVAT, ValueMinor: 1000,
			CreatedAt: time.Date(2025, time.December, 31, 12, 0, 0, 0, time.UTC)},
	}
	payments := []electronicSharePayment{
		{Reference: "bank-a", Channel: countrypack.PaymentChannelBankTransfer, AmountMinor: 2500,
			PartReferences: []string{"bank-a-1"}},
		{Reference: "bank-b", Channel: countrypack.PaymentChannelBankTransfer, AmountMinor: 2500},
		{Reference: "bank-c", Channel: countrypack.PaymentChannelBankTransfer, AmountMinor: 2500},
		{Reference: "bank-d", Channel: countrypack.PaymentChannelBankTransfer, AmountMinor: 2500},
		{Reference: "cash-a", Channel: countrypack.PaymentChannelCash, AmountMinor: 1000},
		{Reference: "cash-b", Channel: countrypack.PaymentChannelCash, AmountMinor: 1000},
	}
	rows, err := buildServiceCharterRows(pack, serviceCharterTestDay, serviceCharterData{
		Claims: claims, Payments: payments,
		Reversed: map[string]bool{"bank-a-1": true},
		Interest: []serviceCharterInterest{
			{TaxType: serviceCharterTestTaxVAT, InterestMinor: 100},
			{TaxType: serviceCharterTestTaxVAT, InterestMinor: 100},
			{TaxType: serviceCharterTestTaxVAT, InterestMinor: 100},
			{TaxType: serviceCharterTestTaxVAT, InterestMinor: 100},
			{TaxType: serviceCharterTestTaxInc, InterestMinor: 100},
			{TaxType: serviceCharterTestTaxInc, InterestMinor: 100},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 6 {
		t.Fatalf("service charter rows = %+v, want six", rows)
	}
	assertServiceCharterTurnaroundRows(t, rows[0], rows[1])
	assertServiceCharterChannelRows(t, rows[2], rows[3])
	assertServiceCharterInterestRows(t, rows[4], rows[5])
}

func assertServiceCharterTurnaroundRows(t *testing.T, withheld, visible serviceCharterRow) {
	t.Helper()
	wantWithheld := serviceCharterRow{
		Quarter: serviceCharterTestQuarter, Measure: serviceCharterMeasureTurnaround,
		TaxType: serviceCharterTestTaxInc, Withheld: true,
		WithheldReason: serviceCharterWithheldSmallCell,
	}
	if withheld != wantWithheld {
		t.Fatalf("withheld turnaround = %+v, want %+v", withheld, wantWithheld)
	}
	wantVisible := serviceCharterRow{
		Quarter: serviceCharterTestQuarter, Measure: serviceCharterMeasureTurnaround,
		TaxType: serviceCharterTestTaxVAT, Count: 4, Value: "80.00",
		WithinCount: 3, WithinValue: "30.00",
		OutsideCount: 1, OutsideValue: "50.00",
		WithinShareCount: "0.75", WithinShareValue: "0.375",
		OutsideShareCount: "0.25", OutsideShareValue: "0.625",
		LimitDays: 30, PausedDays: 6,
	}
	if visible != wantVisible {
		t.Fatalf("visible turnaround = %+v, want %+v", visible, wantVisible)
	}
}

func assertServiceCharterChannelRows(t *testing.T, visible, withheld serviceCharterRow) {
	t.Helper()
	wantVisible := serviceCharterRow{
		Quarter: serviceCharterTestQuarter, Measure: serviceCharterMeasureChannelMix,
		ChannelKind: countrypack.PaymentChannelBankTransfer,
		Electronic:  serviceCharterBool(true),
		Count:       3, Value: "75.00", ShareCount: "0.6", ShareValue: "0.789474",
	}
	if visible.Quarter != wantVisible.Quarter || visible.Measure != wantVisible.Measure ||
		visible.ChannelKind != wantVisible.ChannelKind || visible.Electronic == nil ||
		*visible.Electronic != true || visible.Count != wantVisible.Count ||
		visible.Value != wantVisible.Value || visible.ShareCount != wantVisible.ShareCount ||
		visible.ShareValue != wantVisible.ShareValue || visible.Withheld {
		t.Fatalf("visible channel = %+v, want %+v", visible, wantVisible)
	}
	wantWithheld := serviceCharterRow{
		Quarter: serviceCharterTestQuarter, Measure: serviceCharterMeasureChannelMix,
		ChannelKind: countrypack.PaymentChannelCash, Electronic: serviceCharterBool(false),
		Withheld: true, WithheldReason: serviceCharterWithheldSmallCell,
	}
	if withheld.Quarter != wantWithheld.Quarter || withheld.Measure != wantWithheld.Measure ||
		withheld.ChannelKind != wantWithheld.ChannelKind || withheld.Electronic == nil ||
		*withheld.Electronic != false || withheld.Count != 0 || withheld.Value != "" ||
		withheld.Withheld != true || withheld.WithheldReason != wantWithheld.WithheldReason {
		t.Fatalf("withheld channel = %+v, want %+v", withheld, wantWithheld)
	}
}

func assertServiceCharterInterestRows(t *testing.T, withheld, visible serviceCharterRow) {
	t.Helper()
	wantWithheld := serviceCharterRow{
		Quarter: serviceCharterTestQuarter, Measure: serviceCharterMeasureDelayInterest,
		TaxType: serviceCharterTestTaxInc, Withheld: true,
		WithheldReason: serviceCharterWithheldSmallCell,
	}
	if withheld != wantWithheld {
		t.Fatalf("withheld interest = %+v, want %+v", withheld, wantWithheld)
	}
	wantVisible := serviceCharterRow{
		Quarter: serviceCharterTestQuarter, Measure: serviceCharterMeasureDelayInterest,
		TaxType: serviceCharterTestTaxVAT, Count: 4, Value: "4.00",
	}
	if visible != wantVisible {
		t.Fatalf("visible interest = %+v, want %+v", visible, wantVisible)
	}
}

func TestBuildServiceCharterRowsWithholdsTwoClaimsAtLimitFive(t *testing.T) {
	t.Parallel()
	pack := serviceCharterTestPack(5)
	created := serviceCharterTime(time.January, 10)
	rows, err := buildServiceCharterRows(pack, serviceCharterTestDay, serviceCharterData{
		Claims: []refundTurnaroundClaim{
			{Reference: "secret-claim-a", TaxType: serviceCharterTestTaxVAT, ValueMinor: 1000,
				CreatedAt: created},
			{Reference: "secret-claim-b", TaxType: serviceCharterTestTaxVAT, ValueMinor: 1000,
				CreatedAt: created},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !rows[0].Withheld ||
		rows[0].WithheldReason != serviceCharterWithheldSmallCell ||
		rows[0].TaxType != serviceCharterTestTaxVAT || rows[0].Count != 0 || rows[0].Value != "" {
		t.Fatalf("rows = %+v, want one withheld tax type row", rows)
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "secret-claim") {
		t.Fatalf("withheld row leaked claim reference: %s", raw)
	}
}

func TestBuildServiceCharterRowsRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	pack := serviceCharterTestPack(3)
	created := serviceCharterTime(time.January, 1)
	for _, tc := range []struct {
		name string
		pack *countrypack.Pack
		day  string
		data serviceCharterData
	}{
		{"nil pack", nil, serviceCharterTestDay, serviceCharterData{}},
		{"bad day", pack, "2026-1-1", serviceCharterData{}},
		{"missing limit", serviceCharterTestPack(0), serviceCharterTestDay, serviceCharterData{}},
		{"bad timezone", serviceCharterWithZone(serviceCharterBadZone), serviceCharterTestDay,
			serviceCharterData{}},
		{"missing policy", pack, serviceCharterTestDay, serviceCharterData{Claims: []refundTurnaroundClaim{
			{Reference: "x", TaxType: serviceCharterTestMissing, ValueMinor: 100,
				CreatedAt: created}}}},
		{"zero value", pack, serviceCharterTestDay, serviceCharterData{Claims: []refundTurnaroundClaim{
			{Reference: "x", TaxType: serviceCharterTestTaxVAT, CreatedAt: created}}}},
		{"unknown channel", pack, serviceCharterTestDay,
			serviceCharterData{Payments: []electronicSharePayment{
				{Reference: "p", Channel: "coupon", AmountMinor: 100}}}},
		{"zero payment", pack, serviceCharterTestDay,
			serviceCharterData{Payments: []electronicSharePayment{
				{Reference: "p", Channel: countrypack.PaymentChannelCash}}}},
		{"zero interest", pack, serviceCharterTestDay,
			serviceCharterData{Interest: []serviceCharterInterest{
				{TaxType: serviceCharterTestTaxVAT}}}},
		{"empty interest tax type", pack, serviceCharterTestDay,
			serviceCharterData{Interest: []serviceCharterInterest{{InterestMinor: 100}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := buildServiceCharterRows(tc.pack, tc.day, tc.data); err == nil {
				t.Fatal("invalid service charter input was accepted")
			}
		})
	}
}

func serviceCharterWithZone(zone string) *countrypack.Pack {
	pack := serviceCharterTestPack(3)
	pack.Timezone = zone
	return pack
}

func TestBuildServiceCharterRowsRejectsOverflow(t *testing.T) {
	t.Parallel()
	pack := serviceCharterTestPack(1)
	created := serviceCharterTime(time.January, 1)
	january := refundTurnaroundClaim{Reference: "a", TaxType: serviceCharterTestTaxVAT,
		ValueMinor: math.MaxInt64, CreatedAt: created}
	february := january
	february.Reference = "b"
	february.CreatedAt = serviceCharterTime(time.February, 1)
	february.ValueMinor = 1
	if _, err := buildServiceCharterRows(pack, "2026-03-31", serviceCharterData{
		Claims: []refundTurnaroundClaim{january, february}}); err == nil {
		t.Fatal("turnaround value overflow was accepted")
	}
	if _, err := buildServiceCharterRows(pack, serviceCharterTestDay, serviceCharterData{
		Payments: []electronicSharePayment{
			{Reference: "bank", Channel: countrypack.PaymentChannelBankTransfer,
				AmountMinor: math.MaxInt64},
			{Reference: "cash", Channel: countrypack.PaymentChannelCash,
				AmountMinor: math.MaxInt64},
		}}); err == nil {
		t.Fatal("channel value overflow was accepted")
	}
	if _, err := buildServiceCharterRows(pack, serviceCharterTestDay, serviceCharterData{
		Interest: []serviceCharterInterest{
			{TaxType: serviceCharterTestTaxVAT, InterestMinor: math.MaxInt64},
			{TaxType: serviceCharterTestTaxVAT, InterestMinor: 1},
		}}); err == nil {
		t.Fatal("interest value overflow was accepted")
	}
}

func TestServiceCharterRowsRejectInvalidMoney(t *testing.T) {
	t.Parallel()
	pack := serviceCharterTestPack(1)
	pack.Currency = ""
	created := serviceCharterTime(time.January, 1)
	if _, err := buildServiceCharterRows(pack, serviceCharterTestDay, serviceCharterData{
		Payments: []electronicSharePayment{{Reference: "p",
			Channel: countrypack.PaymentChannelCash, AmountMinor: 100}}}); err == nil {
		t.Fatal("invalid channel money was accepted")
	}
	if _, err := buildServiceCharterRows(pack, serviceCharterTestDay, serviceCharterData{
		Interest: []serviceCharterInterest{{TaxType: serviceCharterTestTaxVAT, InterestMinor: 100}}}); err == nil {
		t.Fatal("invalid interest money was accepted")
	}
	badDigits := serviceCharterTestPack(1)
	badDigits.FractionalDigits = -1
	if _, err := buildServiceCharterRows(badDigits, serviceCharterTestDay, serviceCharterData{
		Claims: []refundTurnaroundClaim{{Reference: "c", TaxType: serviceCharterTestTaxVAT,
			ValueMinor: 100, CreatedAt: created}}}); err == nil {
		t.Fatal("invalid turnaround money was accepted")
	}
}

type serviceCharterLedger struct {
	LedgerFacts
	pages  map[string]ReceiptReferencePage
	errors map[string]error
	calls  []ReceiptDayQuery
}

func (l *serviceCharterLedger) ReceiptReferences(_ context.Context,
	query ReceiptDayQuery,
) (ReceiptReferencePage, error) {
	l.calls = append(l.calls, query)
	if err, ok := l.errors[query.BankAccount+"|"+query.Day]; ok {
		return ReceiptReferencePage{}, err
	}
	return l.pages[query.BankAccount+"|"+query.Day+"|"+query.Cursor], nil
}

func TestServiceCharterReversalsGroupsDaysAndAccounts(t *testing.T) {
	t.Parallel()
	ledger := &serviceCharterLedger{
		pages: map[string]ReceiptReferencePage{
			"collections|2026-01-05|": {References: []ReceiptEvidenceReference{
				{Kind: ReceiptEvidenceKindReversal, Reference: "reversed-bank"}}},
			"cash|2026-01-05|": {References: []ReceiptEvidenceReference{
				{Kind: ReceiptEvidenceKindReversal, Reference: "reversed-cash"}}},
			"collections|2026-01-06|": {References: []ReceiptEvidenceReference{
				{Kind: ReceiptEvidenceKindReversal, Reference: "reversed-next"}}},
		},
	}
	entries := []electronicSharePayment{
		{Reference: "a", Day: "2026-01-05", BankAccount: "collections"},
		{Reference: "b", Day: "2026-01-05", BankAccount: "cash"},
		{Reference: "c", Day: "2026-01-06", BankAccount: "collections"},
		{Reference: "missing-day"},
	}
	reversed, err := serviceCharterReversals(t.Context(), ledger, entries)
	if err != nil {
		t.Fatal(err)
	}
	if !reversed["reversed-bank"] || !reversed["reversed-cash"] ||
		!reversed["reversed-next"] || len(reversed) != 3 {
		t.Fatalf("reversed = %v", reversed)
	}
	if len(ledger.calls) != 3 {
		t.Fatalf("ledger calls = %+v, want three account days", ledger.calls)
	}
}

func TestServiceCharterReversalsSkipNilAndIgnoreNotFound(t *testing.T) {
	t.Parallel()
	empty, err := serviceCharterReversals(t.Context(), nil,
		[]electronicSharePayment{{Reference: "a", Day: "2026-01-01", BankAccount: "collections"}})
	if err != nil || len(empty) != 0 {
		t.Fatalf("nil ledger = %v, %v", empty, err)
	}
	none, err := serviceCharterReversals(t.Context(), &serviceCharterLedger{}, nil)
	if err != nil || len(none) != 0 {
		t.Fatalf("no entries = %v, %v", none, err)
	}
	missing := &serviceCharterLedger{errors: map[string]error{
		"gone|2026-01-01": domain.ErrNotFound,
	}}
	if _, err := serviceCharterReversals(t.Context(), missing,
		[]electronicSharePayment{{Reference: "a", Day: "2026-01-01", BankAccount: "gone"}}); err != nil {
		t.Fatalf("not found account = %v", err)
	}
	sentinel := errors.New("ledger failed")
	failed := &serviceCharterLedger{errors: map[string]error{"bad|2026-01-01": sentinel}}
	if _, err := serviceCharterReversals(t.Context(), failed,
		[]electronicSharePayment{{Reference: "a", Day: "2026-01-01", BankAccount: "bad"}}); !errors.Is(err, sentinel) {
		t.Fatalf("ledger error = %v", err)
	}
}

func TestServiceCharterRowsGuards(t *testing.T) {
	t.Parallel()
	if _, err := (ReportBuild{}).serviceCharterRows(t.Context(), nil, serviceCharterTestDay); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack = %v", err)
	}
	if _, err := (ReportBuild{Pack: serviceCharterTestPack(3)}).serviceCharterRows(t.Context(), nil, "bad"); err == nil {
		t.Fatal("bad day was accepted")
	}
	badZone := serviceCharterWithZone(serviceCharterBadZone)
	if _, err := (ReportBuild{Pack: badZone}).serviceCharterRows(t.Context(), nil, serviceCharterTestDay); err == nil {
		t.Fatal("bad timezone was accepted")
	}
}

func TestServiceCharterLoadersPropagateStoreErrors(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("service charter store failed")
	pack := serviceCharterTestPack(3)
	if _, err := loadServiceCharterPayments(t.Context(), riskFailTx{queryErr: sentinel},
		pack, "2026-01-01", "2026-02-15"); !errors.Is(err, sentinel) {
		t.Fatalf("payments loader error = %v", err)
	}
	if _, err := loadServiceCharterInterest(t.Context(), riskFailTx{queryErr: sentinel},
		time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, time.February, 15, 0, 0, 0, 0, time.UTC)); !errors.Is(err, sentinel) {
		t.Fatalf("interest loader error = %v", err)
	}
}
